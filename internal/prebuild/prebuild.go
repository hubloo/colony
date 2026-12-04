// Package prebuild builds the targets of each repository on its base/, in the background and at
// low priority, after each move of its default branch, and keeps what it builds in builds/ of the
// repository: an environment asking the same key gets the output cloned into its worktree instead
// of building it (docs/builds.md).
package prebuild

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
)

// Module provides the Prebuilds of the service, stopped with it.
var Module = fx.Module("prebuild", fx.Provide(New))

// Bases holds the base/ of the repositories: env.Manager.
type Bases interface {
	// HoldBase resolves base/ of a repository to its buffer, once, and holds it against the passes
	// of base/ preparing it until release; "" when the repository has no base/ yet.
	HoldBase(repo env.Repo) (dir string, release func(), err error)
}

// Prebuilds are the passes building the targets of base/, one at most per repository.
type Prebuilds struct {
	runner *run.Runner
	bases  Bases
	log    zerolog.Logger
	// built is told when a pass of a repository ended; nil tells nothing.
	built func(repo env.Repo)

	mu     sync.Mutex
	life   context.Context
	stop   context.CancelFunc
	passes map[env.Repo]*pass
	wg     sync.WaitGroup
}

// pass is the builds of a repository on one buffer of its base/.
type pass struct {
	dir    string
	cancel context.CancelFunc
	// done is closed once the pass ended and let go of its buffer.
	done chan struct{}
}

func (p *pass) running() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// Params are what New is given.
type Params struct {
	fx.In
	Runner    *run.Runner
	Bases     Bases
	Log       zerolog.Logger
	Lifecycle fx.Lifecycle
}

// New returns the Prebuilds of the service: their passes stop with it.
func New(p Params) *Prebuilds {
	b := NewPrebuilds(p.Runner, p.Bases, p.Log, nil)
	p.Lifecycle.Append(fx.StopHook(b.Stop))
	return b
}

// NewPrebuilds returns the Prebuilds running the builds of base/ with runner, telling built (nil
// tells nothing) when a pass of a repository ended.
func NewPrebuilds(runner *run.Runner, bases Bases, log zerolog.Logger, built func(repo env.Repo)) *Prebuilds {
	life, stop := context.WithCancel(context.Background())
	return &Prebuilds{
		runner: runner, bases: bases, log: log, built: built,
		life: life, stop: stop, passes: map[env.Repo]*pass{},
	}
}

// Start builds, in the background, every target of the base/ of a repository, keeping each for
// the environments; a key kept already is not built again. The service starts it after each move
// of base/ and at each of its refreshes, which builds again what failed.
//
// A pass holds the buffer of base/ it builds, which no pass of base/ prepares meanwhile; a pass
// running on that same buffer is not started twice. One running on a buffer base/ left is stopped,
// whether or not a new one starts: its builds are those of a commit that is no longer the last, and
// the next pass of base/ prepares that buffer. A new pass starts once the one it replaces ended:
// one pass of a repository at a time.
func (b *Prebuilds) Start(repo env.Repo) error {
	dir, release, err := b.bases.HoldBase(repo)
	if err != nil {
		b.cancel(repo)
		return fmt.Errorf("builds of base/ of %s: %w", repo, err)
	}
	if dir == "" {
		return nil
	}
	f, err := load(dir)
	b.mu.Lock()
	defer b.mu.Unlock()
	old := b.passes[repo]
	if old != nil && old.dir == dir && old.running() {
		release()
		return nil
	}
	if old != nil {
		old.cancel()
	}
	if err != nil {
		release()
		return fmt.Errorf("builds of base/ of %s: %w", repo, err)
	}
	targets := f.Targets()
	if b.life.Err() != nil || len(targets) == 0 {
		release()
		return nil
	}
	ctx, cancel := context.WithCancel(b.life)
	this := &pass{dir: dir, cancel: cancel, done: make(chan struct{})}
	b.passes[repo] = this
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer b.ended(repo, this)
		defer release()
		if old != nil {
			<-old.done
		}
		b.build(ctx, repo, dir, f, targets)
	}()
	return nil
}

// load reads the colony.yaml of base/ in dir, as an environment reads it: one with problems (a key
// of a later version, a reference a build cannot take) builds nothing. None is a file without
// targets.
func load(dir string) (*colonyfile.File, error) {
	data, err := os.ReadFile(filepath.Join(dir, colonyfile.FileName)) //nolint:gosec // the colony.yaml of base/
	if errors.Is(err, fs.ErrNotExist) {
		return &colonyfile.File{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", colonyfile.FileName, err)
	}
	f, problems, err := colonyfile.Check(data)
	if err != nil {
		return nil, err //nolint:wrapcheck // ErrInvalidFile, naming the line
	}
	if len(problems) > 0 {
		texts := make([]string, 0, len(problems))
		for _, p := range problems {
			texts = append(texts, p.String())
		}
		return nil, fmt.Errorf("%w: %s (colony validate lists them)", colonyfile.ErrProblems, strings.Join(texts, "; "))
	}
	return f, nil
}

// cancel stops the pass of a repository, if one runs.
func (b *Prebuilds) cancel(repo env.Repo) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if old := b.passes[repo]; old != nil {
		old.cancel()
	}
}

// build builds the targets of base/ in dir, one after the other, until ctx ends. A failure is
// logged: the environments build their own.
func (b *Prebuilds) build(ctx context.Context, repo env.Repo, dir string, f *colonyfile.File, targets []string) {
	base := run.Environment{Name: env.BaseName(repo), Repo: repo.String(), Worktree: dir, Trusted: true}
	for _, target := range targets {
		if ctx.Err() != nil {
			return
		}
		results, err := b.runner.Run(ctx, run.Job{
			Env: base, File: f, Name: run.BuildPrefix + target, Out: io.Discard, Priority: queue.Low, Publish: true,
		})
		if err != nil || failed(results) {
			event := b.log.Warn().Err(err).Str("repo", repo.String()).Str("target", target)
			if len(results) > 0 {
				event = event.Str("log", results[len(results)-1].Log)
			}
			event.Msg("base/ did not build it")
		}
	}
}

// ended forgets a pass that ended, unless another replaced it, and tells it.
func (b *Prebuilds) ended(repo env.Repo, this *pass) {
	b.mu.Lock()
	if b.passes[repo] == this {
		delete(b.passes, repo)
	}
	b.mu.Unlock()
	this.cancel()
	close(this.done)
	if b.built != nil {
		b.built(repo)
	}
}

// Stop stops every pass and waits for them to end, until ctx ends.
func (b *Prebuilds) Stop(ctx context.Context) error {
	b.mu.Lock()
	b.stop()
	b.mu.Unlock()
	ended := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(ended)
	}()
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop the builds of base/: %w", ctx.Err())
	}
}

// failed says whether one of the results is a build that failed.
func failed(results []run.Result) bool {
	for _, res := range results {
		if res.ExitCode != 0 {
			return true
		}
	}
	return false
}
