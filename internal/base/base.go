// Package base keeps the base/ of each repository on the last commit of its default branch
// (docs/environments.md): once a fetch moved the default branch, the buffer base/ does not link
// to is checked out on it, installed (cloned from the current base/ when its install files are the
// same, else installed at the lowest priority of the queue), then swapped in. A failed install
// keeps base/ where it was. After each pass, base/ builds what it gives the environments: the
// targets of its builds, and the templates of its databases. The service fetches every repository
// every few minutes, and after each colony sync.
package base

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/fetcher"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
)

// ErrInstall is returned when the new base/ of a repository fails to install: the old one stays.
var ErrInstall = errors.New("BASE_INSTALL_FAILED")

// Every is how often the service fetches each repository and moves its base/.
const Every = 5 * time.Minute

// Repositories are the repositories whose base/ the keeper keeps (env.Manager).
type Repositories interface {
	// AllRepos lists the repositories of the root.
	AllRepos() ([]env.Repo, error)
	// Sync fetches a repository from its origin.
	Sync(ctx context.Context, repo env.Repo) error
	// LockBase holds the base/ of a repository for one pass, across processes.
	LockBase(repo env.Repo) (unlock func(), err error)
	// PrepareBase checks out the last commit of the default branch in the buffer base/ does not
	// link to, unless base/ holds it; it returns that buffer and whether it changed.
	PrepareBase(ctx context.Context, repo env.Repo) (dir string, changed bool, err error)
	// ActiveBase is the buffer base/ links to, "" when there is none yet.
	ActiveBase(repo env.Repo) (string, error)
	// SwapBase links base/ to a prepared buffer.
	SwapBase(repo env.Repo, dir string) error
	// Seed clones the install folders of from into dir when their install files are the same.
	Seed(ctx context.Context, f *colonyfile.File, from, dir string) (string, error)
	// HoldBase resolves base/ of a repository to its buffer, once, and holds it against the passes
	// of base/ preparing it until release; "" when the repository has no base/ yet.
	HoldBase(repo env.Repo) (dir string, release func(), err error)
	// Config reads the configuration of a repository: its workspace.
	Config(repo env.Repo) (env.RepoConfig, error)
}

// Keeper keeps the base/ of the repositories of the root.
type Keeper struct {
	// Prebuild is told each repository after each pass of its base/, moved or not, for the targets
	// it builds for its environments, again those that failed; nil builds none.
	Prebuild func(repo env.Repo)
	// Databases builds the templates of the databases of each repository on its base/ after each
	// pass, moved or not; nil, a service running no services, builds none.
	Databases database.Database

	repos  Repositories
	runner *run.Runner
	log    zerolog.Logger

	// life is the life of the service, which the passes asked in the background run within.
	life context.Context //nolint:containedctx // the life of the service
	stop context.CancelFunc
	// passes counts the passes running in the background, which Close waits for.
	passes sync.WaitGroup
}

// New returns the keeper of the base/ of the repositories, until Close.
func New(repos Repositories, runner *run.Runner, log zerolog.Logger) *Keeper {
	life, stop := context.WithCancel(context.Background())
	return &Keeper{repos: repos, runner: runner, log: log, life: life, stop: stop}
}

// Update moves the base/ of a repository to the last commit of its default branch as last
// fetched, and says whether it moved. One pass runs at a time for a repository, across processes.
func (k *Keeper) Update(ctx context.Context, repo env.Repo) (bool, error) {
	unlock, err := k.repos.LockBase(repo)
	if err != nil {
		return false, err //nolint:wrapcheck // names the lock
	}
	defer unlock()
	dir, changed, err := k.repos.PrepareBase(ctx, repo)
	if err != nil || !changed {
		return false, err //nolint:wrapcheck // the error of git names what failed
	}
	data, err := os.ReadFile(filepath.Join(dir, colonyfile.FileName)) //nolint:gosec // the colony.yaml of base/
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true, k.repos.SwapBase(repo, dir) //nolint:wrapcheck // names what failed
	case err != nil:
		return false, fmt.Errorf("read the %s of base/ of %s: %w", colonyfile.FileName, repo, err)
	}
	f, err := colonyfile.Parse(data)
	if err != nil {
		return false, fmt.Errorf("base/ of %s stays where it was: %w", repo, err)
	}
	if f.Install != nil {
		if err := k.install(ctx, repo, f, dir); err != nil {
			return false, err
		}
	}
	return true, k.repos.SwapBase(repo, dir) //nolint:wrapcheck // names what failed
}

// install installs the buffer of base/ being prepared: cloned from the active one when its
// install files are the same, else installed at the lowest priority of the queue.
func (k *Keeper) install(ctx context.Context, repo env.Repo, f *colonyfile.File, dir string) error {
	active, err := k.repos.ActiveBase(repo)
	if err != nil {
		return err //nolint:wrapcheck // names what failed
	}
	if active != "" {
		seeded, err := k.repos.Seed(ctx, f, active, dir)
		if err != nil || seeded != "" {
			return err //nolint:wrapcheck // names what failed
		}
	}
	e := run.Environment{Name: env.BaseName(repo), Repo: repo.String(), Worktree: dir, Trusted: true}
	results, err := k.runner.Run(ctx, run.Job{Env: e, File: f, Name: run.Install, Out: io.Discard, Priority: queue.Low})
	if err != nil {
		return err //nolint:wrapcheck // the engine names what failed
	}
	if i := slices.IndexFunc(results, func(res run.Result) bool { return res.ExitCode != 0 }); i >= 0 {
		return fmt.Errorf("%w: %s, see %s; base/ stays where it was", ErrInstall, repo, results[i].Log)
	}
	return nil
}

// Refresh fetches a repository, then moves its base/, logging what happened. On a shared root, whose
// repositories are fetched for the requests of its accounts alone, base/ moves to what the last of
// them fetched.
func (k *Keeper) Refresh(ctx context.Context, repo env.Repo) {
	if err := k.repos.Sync(ctx, repo); err != nil && !errors.Is(err, fetcher.ErrNoFetcher) {
		k.log.Warn().Err(err).Str("repo", repo.String()).Msg("the fetch of a repository failed: base/ kept")
		return
	}
	k.move(ctx, repo)
}

// move moves the base/ of a repository, logging what happened.
func (k *Keeper) move(ctx context.Context, repo env.Repo) {
	moved, err := k.Update(ctx, repo)
	switch {
	case err != nil:
		k.log.Warn().Err(err).Str("repo", repo.String()).Msg("base/ kept")
		return
	case moved:
		k.log.Info().Str("repo", repo.String()).Msg("base/ moved to the last commit")
	}
	if k.Prebuild != nil {
		k.Prebuild(repo)
	}
	if err := k.templates(ctx, repo); err != nil && ctx.Err() == nil {
		k.log.Warn().Err(err).Str("repo", repo.String()).Msg("the templates of the databases not built on base/: the previous ones kept")
	}
}

// templates builds the templates of the databases of a repository on its base/, after its install
// (docs/services.md): again when the files they come from changed on the default branch, or when
// the workspace of the repository started a new generation; their migrations and seeds run at the
// priority of base/. The pass holds the buffer of base/ it reads, which no pass of base/ prepares
// meanwhile.
func (k *Keeper) templates(ctx context.Context, repo env.Repo) error {
	if k.Databases == nil {
		return nil
	}
	config, err := k.repos.Config(repo)
	if err != nil {
		return err //nolint:wrapcheck // names the repository
	}
	dir, release, err := k.repos.HoldBase(repo)
	if err != nil || dir == "" {
		return err //nolint:wrapcheck // names what failed
	}
	defer release()
	return k.Databases.BuildTemplates(ctx, repo.String(), config.Workspace, dir) //nolint:wrapcheck // names the template
}

// Moved moves the base/ of a repository in the background, its default branch just fetched: a
// sync asks it, and does not wait for the install.
func (k *Keeper) Moved(repo env.Repo) {
	k.passes.Add(1)
	go func() {
		defer k.passes.Done()
		k.move(k.life, repo)
	}()
}

// RefreshesAtOnce bounds the repositories refreshed at once: the install of one waiting for its
// place in the queue, at the lowest priority, never holds back the fetches of the others.
const RefreshesAtOnce = 4

// Keep refreshes every repository at once, then every interval, until ctx ends.
func (k *Keeper) Keep(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		repos, err := k.repos.AllRepos()
		if err != nil {
			k.log.Warn().Err(err).Msg("list the repositories for base/")
		}
		turns := make(chan struct{}, RefreshesAtOnce)
		var refreshes sync.WaitGroup
		for _, repo := range repos {
			turns <- struct{}{}
			refreshes.Go(func() {
				defer func() { <-turns }()
				if ctx.Err() == nil {
					k.Refresh(ctx, repo)
				}
			})
		}
		refreshes.Wait()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Close stops the passes running in the background, and returns once they returned or ctx ended.
func (k *Keeper) Close(ctx context.Context) error {
	k.stop()
	done := make(chan struct{})
	go func() {
		k.passes.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop the passes of base/: %w", ctx.Err())
	}
}
