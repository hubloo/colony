package env

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/git"
)

// Errors of the repositories.
var (
	ErrInvalidURL       = errors.New("INVALID_URL")
	ErrInvalidWorkspace = errors.New("INVALID_WORKSPACE")
)

// DefaultWorkspace is the workspace of a repository added without one.
const DefaultWorkspace = "default"

var workspacePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// RepoConfig is what Colony keeps of a repository beside its clone.
type RepoConfig struct {
	// Workspace is the workspace of the repository: its repositories share the services.
	Workspace string `json:"workspace"`
}

// Config reads the configuration of a repository.
func (m *Manager) Config(repo Repo) (RepoConfig, error) {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return RepoConfig{}, err
	}
	data, err := os.ReadFile(filepath.Join(paths.Root, ConfigFile)) //nolint:gosec // a file under the root
	if err != nil {
		return RepoConfig{}, fmt.Errorf("%w: %s: %w", ErrUnknownRepo, repo, err)
	}
	var c RepoConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return RepoConfig{}, fmt.Errorf("config of %s: %w", repo, err)
	}
	return c, nil
}

// AllRepos lists the repositories of the Mac, every workspace.
func (m *Manager) AllRepos() ([]Repo, error) {
	matches, err := filepath.Glob(filepath.Join(m.Paths.Repos(), "*", "*", ConfigFile))
	if err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	repos := make([]Repo, 0, len(matches))
	for _, path := range matches {
		name := filepath.Dir(path)
		repos = append(repos, Repo{Owner: filepath.Base(filepath.Dir(name)), Name: filepath.Base(name)})
	}
	return repos, nil
}

// Repos lists the repositories of a workspace.
func (m *Manager) Repos(workspace string) ([]Repo, error) {
	all, err := m.AllRepos()
	if err != nil {
		return nil, err
	}
	var repos []Repo
	for _, repo := range all {
		c, err := m.Config(repo)
		if err != nil {
			return nil, err
		}
		if c.Workspace == workspace {
			repos = append(repos, repo)
		}
	}
	return repos, nil
}

// MainFile reads the colony.yaml of the default branch of a repository: what only takes effect
// once merged (services, toolchains, generated values) comes from there. A default branch without
// one declares nothing; a git that fails is an error, never taken for no file.
func (m *Manager) MainFile(ctx context.Context, repo Repo) (*colonyfile.File, error) {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return nil, err
	}
	data, err := m.Git.ReadFile(ctx, paths.Git(), "refs/remotes/origin/HEAD", colonyfile.FileName)
	if errors.Is(err, git.ErrNoPath) {
		return &colonyfile.File{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the %s of the default branch of %s: %w", colonyfile.FileName, repo, err)
	}
	return colonyfile.Parse(data) //nolint:wrapcheck // ErrInvalidFile, naming the line
}

// AddRepo clones a repository bare under the root, for Colony alone to fetch: an empty bare
// repository whose origin is url, then fetched, so that no local branch is frozen on the day it
// was added. A clone whose first fetch fails is taken back, for the add to be tried again.
func (m *Manager) AddRepo(ctx context.Context, repo Repo, url, workspace string) (err error) {
	if url == "" || strings.HasPrefix(url, "-") {
		return fmt.Errorf("%w: %q", ErrInvalidURL, url)
	}
	if workspace == "" {
		workspace = DefaultWorkspace
	}
	if !workspacePattern.MatchString(workspace) {
		return fmt.Errorf("%w: %q, lowercase letters, digits, - and _", ErrInvalidWorkspace, workspace)
	}
	if _, err := PathsOf(m.Paths, repo); err != nil {
		return err
	}
	if err := m.init(ctx, repo, url, workspace); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			m.takeBack(repo)
		}
	}()
	return m.Sync(ctx, repo)
}

// init makes the bare clone of a repository and its configuration, under its lock: two adds of
// the same repository make one clone.
func (m *Manager) init(ctx context.Context, repo Repo, url, workspace string) (err error) {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(paths.Root, 0o750); err != nil {
		return fmt.Errorf("add %s: %w", repo, err)
	}
	unlock, err := m.lockRepo(repo)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Stat(paths.Git()); err == nil {
		return fmt.Errorf("%w: %s", ErrRepoExists, repo)
	}
	defer func() {
		if err != nil {
			m.takeBack(repo)
		}
	}()
	config, err := json.Marshal(RepoConfig{Workspace: workspace})
	if err != nil {
		return fmt.Errorf("config of %s: %w", repo, err)
	}
	if err := os.WriteFile(filepath.Join(paths.Root, ConfigFile), config, 0o600); err != nil {
		return fmt.Errorf("config of %s: %w", repo, err)
	}
	if err := m.Git.InitBare(ctx, paths.Git(), url); err != nil {
		return err //nolint:wrapcheck // the error of git names what failed
	}
	return m.configure(ctx, paths.Git())
}

// takeBack removes the clone of a repository and its configuration, which an add that failed
// left.
func (m *Manager) takeBack(repo Repo) {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return
	}
	_ = os.Remove(filepath.Join(paths.Root, ConfigFile))
	if err := m.toTrash(paths.Git()); err != nil {
		m.Log.Warn().Err(err).Str("repo", repo.String()).Msg("the clone of a repository that failed to be added is left")
	}
	m.emptyTrash()
}

// cloneSettings are those of the bare clone of a repository: no hook runs, and no git command
// maintains it on its own (gc, pack-refs, while agents commit): Colony maintains it, under its
// lock (Maintain). Each worktree may hold a configuration of its own (extensions.worktreeConfig):
// the hooks a repository declares, an identity.
var cloneSettings = [][2]string{
	{"core.hooksPath", "/dev/null"},
	{"gc.auto", "0"},
	{"maintenance.auto", "false"},
	{"extensions.worktreeConfig", "true"},
}

// configure gives the bare clone of a repository its settings, writing its configuration only for
// what differs: git rewrites the whole file at each change, which a worktree reading it meanwhile
// sees half. Called under the lock of the repository.
func (m *Manager) configure(ctx context.Context, bare string) error {
	for _, kv := range cloneSettings {
		value, ok, err := m.Git.Config(ctx, bare, kv[0])
		if err != nil {
			return err //nolint:wrapcheck // the error of git names what failed
		}
		if ok && value == kv[1] {
			continue
		}
		if err := m.Git.SetConfig(ctx, bare, kv[0], kv[1]); err != nil {
			return err //nolint:wrapcheck // the error of git names what failed
		}
	}
	// With worktrees configured each on its own, core.bare goes into the configuration of the bare
	// clone alone: every worktree would read it, and be bare, otherwise.
	if _, ok, err := m.Git.Config(ctx, bare, "core.bare"); err != nil || !ok {
		return err //nolint:wrapcheck // the error of git names what failed
	}
	if err := m.Git.SetWorktreeConfig(ctx, bare, "core.bare", "true"); err != nil {
		return err //nolint:wrapcheck // the error of git names what failed
	}
	return m.Git.UnsetConfig(ctx, bare, "core.bare") //nolint:wrapcheck // the error of git names what failed
}

// fetchedFile is the file whose time is when the last fetch of a repository that ended well
// started.
const fetchedFile = ".fetched"

// Sync fetches a repository from its origin, with its credentials, and records its default branch.
// It runs under the lock of the repository, never under the lock of the registry. A sync asked
// while another runs waits for it, and is done by it when that one started after it was asked:
// syncs at once fetch once. The lock files a killed git left are removed first.
func (m *Manager) Sync(ctx context.Context, repo Repo) error {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return err
	}
	if _, err := os.Stat(paths.Git()); err != nil {
		return fmt.Errorf("%w: %s, colony repo add it first", ErrUnknownRepo, repo)
	}
	asked := m.Now()
	unlock, err := m.lockRepo(repo)
	if err != nil {
		return err
	}
	defer unlock()
	stamp := filepath.Join(paths.Root, fetchedFile)
	started := m.Now()
	if info, err := os.Stat(stamp); err == nil {
		// A time ahead of the clock (the clock set back) proves nothing.
		if at := info.ModTime(); !at.Before(asked) && !at.After(started) {
			return nil
		}
	}
	if err := m.removeStaleLocks(ctx, repo); err != nil {
		return err
	}
	if err := m.configure(ctx, paths.Git()); err != nil {
		return err
	}
	if err := m.fetch(ctx, repo, paths.Git()); err != nil {
		return err
	}
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		return fmt.Errorf("sync of %s: %w", repo, err)
	}
	if err := os.Chtimes(stamp, started, started); err != nil {
		return fmt.Errorf("sync of %s: %w", repo, err)
	}
	return nil
}

// fetch fetches the clone of a repository, with Credentials or, on a shared root, through Fetch.
func (m *Manager) fetch(ctx context.Context, repo Repo, bare string) error {
	url, ok, err := m.Git.Config(ctx, bare, "remote.origin.url")
	if err != nil {
		return err //nolint:wrapcheck // the error of git names what failed
	}
	if !ok {
		return fmt.Errorf("%w: the clone of %s has no origin", ErrUnknownRepo, repo)
	}
	if m.Fetch != nil {
		return m.Fetch(ctx, bare)
	}
	environ, err := m.Credentials.Environ(ctx, url)
	if err != nil {
		return fmt.Errorf("the credentials of %s: %w", repo, err)
	}
	return m.Git.Fetch(ctx, bare, environ) //nolint:wrapcheck // the error of git names what failed
}

// fresh fetches a repository an environment is about to start from, on a shared root alone:
// elsewhere, the service fetches every repository on its own.
func (m *Manager) fresh(ctx context.Context, repo Repo) error {
	if m.Fetch == nil {
		return nil
	}
	return m.Sync(ctx, repo)
}

// MaintainEvery is how often the service maintains the clone of each repository.
const MaintainEvery = time.Hour

// Maintain packs the loose objects of the clone of a repository and repacks it incrementally,
// under its lock, the lock files a killed git left removed first: no git maintains the clone on
// its own (cloneSettings).
func (m *Manager) Maintain(ctx context.Context, repo Repo) error {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return err
	}
	if _, err := os.Stat(paths.Git()); err != nil {
		return fmt.Errorf("%w: %s", ErrUnknownRepo, repo)
	}
	unlock, err := m.lockRepo(repo)
	if err != nil {
		return err
	}
	defer unlock()
	if err := m.removeStaleLocks(ctx, repo); err != nil {
		return err
	}
	return m.Git.Maintain(ctx, paths.Git()) //nolint:wrapcheck // the error of git names what failed
}

// removeStaleLocks removes the lock files of the clone of a repository unchanged for
// git.StaleLock, logging each; called under the lock of the repository, so that none is Colony's
// own.
func (m *Manager) removeStaleLocks(ctx context.Context, repo Repo) error {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return err
	}
	removed, err := m.Git.RemoveStaleLocks(ctx, paths.Git(), time.Now().Add(-git.StaleLock))
	for _, path := range removed {
		m.Log.Warn().Str("repo", repo.String()).Str("lock", path).Msg("a lock file a killed git left: removed")
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the stale locks of %s: %w", repo, err)
	}
	return nil
}
