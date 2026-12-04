package env_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/machine"
)

func TestAddRepoClonesBareFromOrigin(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	g := pathsOf(t, m.Paths, repo).Git()
	assert.Equal(t, "true", gitIn(t, g, "rev-parse", "--is-bare-repository"))
	assert.Equal(t, "/dev/null", gitIn(t, g, "config", "core.hooksPath"))
	assert.Equal(t, "0", gitIn(t, g, "config", "gc.auto"))
	assert.Equal(t, "false", gitIn(t, g, "config", "maintenance.auto"), "no commit of a worktree packs the refs of the clone")
	assert.Equal(t, "true", gitIn(t, g, "config", "extensions.worktreeConfig"))
	assert.Equal(t, "origin/main", gitIn(t, g, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"))
	assert.Equal(t, gitIn(t, src, "rev-parse", "feat/x"), gitIn(t, g, "rev-parse", "refs/remotes/origin/feat/x"))
	assert.Empty(t, gitIn(t, g, "for-each-ref", "refs/heads"), "made by init and fetch: no local branch frozen on the day it was added")

	err := m.AddRepo(t.Context(), repo, src, "")
	require.ErrorIs(t, err, env.ErrRepoExists)
}

func TestAddRepoTakesBackACloneThatCannotBeFetched(t *testing.T) {
	t.Parallel()
	m := manager(t, gitcli.New())
	paths := pathsOf(t, m.Paths, repo)
	require.Error(t, m.AddRepo(t.Context(), repo, filepath.Join(t.TempDir(), "none"), ""))
	assert.NoDirExists(t, paths.Git(), "taken back, for the add to be tried again")
	assert.NoFileExists(t, filepath.Join(paths.Root, env.ConfigFile))
	repos, err := m.AllRepos()
	require.NoError(t, err)
	assert.Empty(t, repos)

	require.NoError(t, m.AddRepo(t.Context(), repo, origin(t), ""), "tried again")
}

func TestAddRepoRefuses(t *testing.T) {
	t.Parallel()
	m := manager(t, gitcli.New())
	src := origin(t)
	for _, url := range []string{"", "--upload-pack=touch /tmp/x"} {
		require.ErrorIs(t, m.AddRepo(t.Context(), repo, url, ""), env.ErrInvalidURL, url)
	}
	for _, workspace := range []string{"Shop", "../x", "a b"} {
		require.ErrorIs(t, m.AddRepo(t.Context(), repo, src, workspace), env.ErrInvalidWorkspace, workspace)
	}
}

func TestAddRepoFailures(t *testing.T) {
	t.Parallel()
	src := origin(t)
	for _, prefix := range []string{"init", "remote add", "config --local core.hooksPath", "config --local --get", "fetch", "remote set-head"} {
		m := manager(t, failing(prefix))
		require.Error(t, m.AddRepo(t.Context(), repo, src, ""), prefix)
		assert.NoDirExists(t, pathsOf(t, m.Paths, repo).Git(), prefix)
	}
	blocked := filepath.Join(t.TempDir(), "file")
	writeFile(t, blocked, "x")
	m := manager(t, gitcli.New())
	m.Paths.Root = blocked
	require.Error(t, m.AddRepo(t.Context(), repo, src, ""))
}

func TestTwoAddsAtOnceMakeOneClone(t *testing.T) {
	t.Parallel()
	m := manager(t, gitcli.New())
	src := origin(t)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() { errs[i] = m.AddRepo(t.Context(), repo, src, "") })
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
			continue
		}
		require.ErrorIs(t, err, env.ErrRepoExists)
	}
	assert.Equal(t, 1, ok)
	assert.Equal(t, "true", gitIn(t, pathsOf(t, m.Paths, repo).Git(), "rev-parse", "--is-bare-repository"), "the clone of the first stands")
}

func TestSyncFetchesWithTheCredentials(t *testing.T) {
	t.Parallel()
	r := &recorder{}
	m := manager(t, r.git())
	creds := &credentials{environ: []string{"COLONY_TEST_CREDENTIAL=1"}}
	m.Credentials = creds
	src := origin(t)
	require.NoError(t, m.AddRepo(t.Context(), repo, src, ""))
	writeFile(t, filepath.Join(src, "new.txt"), "new\n")
	commit(t, src, "second")

	require.NoError(t, m.Sync(t.Context(), repo))
	g := pathsOf(t, m.Paths, repo).Git()
	assert.Equal(t, gitIn(t, src, "rev-parse", "main"), gitIn(t, g, "rev-parse", "origin/main"), "fetched")
	assert.Equal(t, []string{src, src}, creds.asked, "asked for the origin of the clone")
	for _, c := range append(r.lines("fetch"), r.lines("remote set-head")...) {
		assert.Contains(t, c.environ, "COLONY_TEST_CREDENTIAL=1", c.line)
	}

	creds.err = errors.New("no credentials")
	require.ErrorContains(t, m.Sync(t.Context(), repo), "no credentials")
}

func TestSyncWritesTheConfigurationOfTheCloneOnlyWhenItChanges(t *testing.T) {
	t.Parallel()
	r := &recorder{}
	m := manager(t, r.git())
	require.NoError(t, m.AddRepo(t.Context(), repo, origin(t), ""))
	assert.NotEmpty(t, r.lines("config --local core.hooksPath /dev/null"), "written once")

	r.reset()
	require.NoError(t, m.Sync(t.Context(), repo))
	assert.NotEmpty(t, r.lines("fetch"))
	for _, c := range r.lines("config") {
		assert.True(t, strings.HasPrefix(c.line, "config --local --get "), "only read: %s", c.line)
	}

	g := pathsOf(t, m.Paths, repo).Git()
	gitIn(t, g, "config", "gc.auto", "1")
	r.reset()
	require.NoError(t, m.Sync(t.Context(), repo))
	assert.Len(t, r.lines("config --local gc.auto 0"), 1, "what changed is written again")
	assert.Empty(t, r.lines("config --local core.hooksPath /dev/null"), "and nothing else")
}

func TestSyncsAtOnceFetchOnce(t *testing.T) {
	t.Parallel()
	r := &recorder{}
	m := manager(t, r.git())
	require.NoError(t, m.AddRepo(t.Context(), repo, origin(t), ""))
	r.reset()

	// Five syncs asked while the clone is locked (by a fetch running), then the clock moves on.
	base := time.Now()
	var mu sync.Mutex
	now, asked := base, 0
	allAsked := make(chan struct{})
	m.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		asked++
		if asked == 5 {
			close(allAsked)
		}
		return now
	}
	lock, err := os.OpenFile(filepath.Join(pathsOf(t, m.Paths, repo).Root, ".lock"), os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer func() { _ = lock.Close() }()
	require.NoError(t, flock(lock))

	var wg sync.WaitGroup
	errs := make([]error, 5)
	for i := range errs {
		wg.Go(func() { errs[i] = m.Sync(t.Context(), repo) })
	}
	select {
	case <-allAsked:
	case <-time.After(30 * time.Second):
		t.Fatal("the syncs were not asked")
	}
	mu.Lock()
	now = base.Add(time.Second)
	mu.Unlock()
	require.NoError(t, funlock(lock))
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	assert.Len(t, r.lines("fetch"), 1, "the syncs asked before a fetch started are done by it")

	r.reset()
	mu.Lock()
	now = base.Add(2 * time.Second)
	mu.Unlock()
	require.NoError(t, m.Sync(t.Context(), repo))
	assert.Len(t, r.lines("fetch"), 1, "one asked after it fetches again")

	r.reset()
	stamp := filepath.Join(pathsOf(t, m.Paths, repo).Root, ".fetched")
	ahead := base.Add(time.Hour)
	require.NoError(t, os.Chtimes(stamp, ahead, ahead))
	require.NoError(t, m.Sync(t.Context(), repo))
	assert.Len(t, r.lines("fetch"), 1, "a fetch ahead of the clock proves nothing")
}

func TestSyncRemovesTheLocksAKilledGitLeft(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	g := pathsOf(t, m.Paths, repo).Git()
	stale := filepath.Join(g, "refs", "heads", "colony", "x.lock")
	fresh := filepath.Join(g, "refs", "heads", "y.lock")
	writeFile(t, stale, "")
	writeFile(t, fresh, "")
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(stale, old, old))
	require.NoError(t, m.Sync(t.Context(), repo))
	assert.NoFileExists(t, stale, "older than a few minutes: left by a git killed")
	assert.FileExists(t, fresh, "a git may still hold it")
}

func TestSyncFailures(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, manager(t, gitcli.New()).Sync(t.Context(), repo), env.ErrUnknownRepo)
	for _, prefix := range []string{"config --local --get remote.origin.url", "config --local --get gc.auto", "fetch"} {
		m, _ := newManager(t)
		m.Git = failing(prefix)
		require.Error(t, m.Sync(t.Context(), repo), prefix)
	}
	m, _ := newManager(t)
	gitIn(t, pathsOf(t, m.Paths, repo).Git(), "remote", "remove", "origin")
	require.ErrorIs(t, m.Sync(t.Context(), repo), env.ErrUnknownRepo, "a clone without origin")
}

func TestMaintainPacksTheClone(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	for i := range 3 {
		writeFile(t, filepath.Join(src, "f"+strconv.Itoa(i)), strconv.Itoa(i))
		commit(t, src, "more")
	}
	require.NoError(t, m.Sync(t.Context(), repo))
	g := pathsOf(t, m.Paths, repo).Git()
	stale := filepath.Join(g, "packed-refs.lock")
	writeFile(t, stale, "")
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(stale, old, old))

	require.NoError(t, m.Maintain(t.Context(), repo))
	require.NoError(t, m.Maintain(t.Context(), repo))
	assert.NoFileExists(t, stale)
	assert.Contains(t, gitIn(t, g, "count-objects", "-v"), "count: 0\n", "the loose objects packed")

	require.ErrorIs(t, m.Maintain(t.Context(), env.Repo{Owner: "acme", Name: "none"}), env.ErrUnknownRepo)
	m.Git = failing("maintenance")
	require.Error(t, m.Maintain(t.Context(), repo))
}

func TestNewMakesTheEnvironment(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)

	paths := pathsOf(t, m.Paths, repo)
	assert.Equal(t, env.StateReady, rec.State)
	assert.Equal(t, env.DefaultWorkspace, rec.Workspace)
	assert.Equal(t, env.FirstPort, rec.Block)
	assert.Equal(t, map[string]int{"http": 20000, "metro": 20001}, rec.Ports)
	require.Len(t, rec.Checkouts, 1)
	c := rec.Checkouts[0]
	assert.Equal(t, must(paths.Env("task_1")), c.Path)
	assert.Equal(t, "colony/task_1", c.Branch)
	assert.Equal(t, "colony/task_1", gitIn(t, c.Path, "branch", "--show-current"))
	assert.Equal(t, gitIn(t, paths.Git(), "rev-parse", "origin/main"), c.Start)
	assert.Contains(t, gitIn(t, paths.Git(), "worktree", "list", "--porcelain"), "locked colony env task_1")
	assert.Empty(t, gitIn(t, c.Path, "status", "--porcelain"), "git works in the worktree of a bare clone")
	assert.Equal(t, "false", gitIn(t, c.Path, "rev-parse", "--is-bare-repository"))

	saved, err := m.Registry.Load("task_1")
	require.NoError(t, err)
	assert.Equal(t, rec, saved)

	found, err := m.Find(filepath.Join(c.Path, "src"))
	require.NoError(t, err)
	assert.Equal(t, "task_1", found.Name)

	second, err := m.New(ctx, env.Request{Name: "task_2", Repo: repo})
	require.NoError(t, err)
	assert.Equal(t, env.FirstPort+env.BlockSize, second.Block)
	assert.Equal(t, 1, rec.Redis)
	assert.Equal(t, 2, second.Redis)

	_, err = m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.ErrorIs(t, err, env.ErrEnvExists)
}

func TestNewWritesItsRecordFirstAndHoldsNoLockWhileItWorks(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	base := pathsOf(t, m.Paths, repo).Base()
	writeFile(t, filepath.Join(base, "pnpm-lock.yaml"), "lock: 1\n")
	writeFile(t, filepath.Join(base, "patches", "a.patch"), "patch\n")
	writeFile(t, filepath.Join(base, "node_modules", "x"), "x")
	copies := m.Cloner
	seen := ""
	m.Cloner = cloneFunc(func(ctx context.Context, src, dst string) error {
		rec, err := m.Registry.Load("task_1")
		require.NoError(t, err)
		seen = rec.State
		lockFree(t, m.Registry)
		return copies.Clone(ctx, src, dst)
	})
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	assert.Equal(t, env.StateCreating, seen, "recorded before its slow work, its folder known to the cleanup")
	assert.Equal(t, env.StateReady, rec.State)
}

func TestNewNeverFetchesUnderTheLockOfTheRegistry(t *testing.T) {
	t.Parallel()
	r := &recorder{}
	m := manager(t, r.git())
	src := origin(t)
	require.NoError(t, m.AddRepo(t.Context(), repo, src, ""))
	gitIn(t, src, "branch", "feat/new", "main")
	fetched := false
	r.before = func(line string) {
		if strings.HasPrefix(line, "fetch") {
			fetched = true
			lockFree(t, m.Registry)
		}
	}
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Base: "origin/feat/new"})
	require.NoError(t, err)
	assert.True(t, fetched, "a base pushed since the last fetch is fetched")
}

func TestNewTakesUpABranchOfOrigin(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Branch: "feat/x"})
	require.NoError(t, err)
	assert.Equal(t, "feat/x", gitIn(t, rec.Checkouts[0].Path, "branch", "--show-current"))
	assert.Equal(t, "origin/feat/x", gitIn(t, rec.Checkouts[0].Path, "rev-parse", "--abbrev-ref", "@{upstream}"))
}

func TestNewStartsFromItsBase(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	gitIn(t, src, "checkout", "--quiet", "feat/x")
	writeFile(t, filepath.Join(src, "part.txt"), "of the feature\n")
	commit(t, src, "part")
	gitIn(t, src, "checkout", "--quiet", "main")
	require.NoError(t, m.Sync(t.Context(), repo))
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Base: "origin/feat/x"})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	assert.Equal(t, "colony/task_1", gitIn(t, dir, "branch", "--show-current"))
	assert.FileExists(t, filepath.Join(dir, "part.txt"), "started from the feature")
	assert.Equal(t, "origin/feat/x", rec.Checkouts[0].Base)

	_, err = m.New(t.Context(), env.Request{Name: "task_2", Repo: repo, Base: "origin/nope"})
	require.ErrorIs(t, err, env.ErrInvalidBase)
	assert.NoDirExists(t, must(pathsOf(t, m.Paths, repo).Env("task_2")))
}

func TestNewClonesInstallFoldersFromBase(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	base := pathsOf(t, m.Paths, repo).Base()
	writeFile(t, filepath.Join(base, "pnpm-lock.yaml"), "lock: 1\n")
	writeFile(t, filepath.Join(base, "patches", "a.patch"), "patch\n")
	writeFile(t, filepath.Join(base, "node_modules", "left-pad", "index.js"), "module.exports = 1\n")
	rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(rec.Checkouts[0].Path, "node_modules", "left-pad", "index.js"))
	assert.NotEmpty(t, rec.Installed, "cloned from base/: installed for its key")

	// Another lockfile in base/: the environment installs itself instead.
	writeFile(t, filepath.Join(base, "pnpm-lock.yaml"), "lock: 2\n")
	rec, err = m.New(ctx, env.Request{Name: "task_2", Repo: repo})
	require.NoError(t, err)
	assert.NoDirExists(t, filepath.Join(rec.Checkouts[0].Path, "node_modules"))
	assert.Empty(t, rec.Installed, "installs itself at its first command")
}

func TestNewUndoesWhatItMadeWhenItFails(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	paths := pathsOf(t, m.Paths, repo)
	writeFile(t, filepath.Join(paths.Base(), "pnpm-lock.yaml"), "lock: 1\n")
	writeFile(t, filepath.Join(paths.Base(), "patches", "a.patch"), "patch\n")
	writeFile(t, filepath.Join(paths.Base(), "node_modules", "x"), "x")
	m.Cloner = cloneFunc(func(context.Context, string, string) error { return errors.New("disk full") })

	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.ErrorContains(t, err, "disk full")
	assert.NoDirExists(t, must(paths.Env("task_1")))
	_, err = m.Registry.Load("task_1")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
	assert.Empty(t, gitIn(t, paths.Git(), "for-each-ref", "refs/heads"), "its branch goes too")
	assert.NotContains(t, gitIn(t, paths.Git(), "worktree", "list"), "task_1")
	entries, err := os.ReadDir(env.Trash(m.Paths))
	require.NoError(t, err)
	assert.Empty(t, entries)

	m.Cloner = cloneFunc(func(context.Context, string, string) error { return nil })
	_, err = m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err, "made again under its name")
}

func TestNewRefuses(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	for _, req := range []env.Request{
		{Name: "Bad Name", Repo: repo},
		{Name: "base", Repo: repo},
		{Name: env.BaseName(repo), Repo: repo},
	} {
		_, err := m.New(ctx, req)
		require.ErrorIs(t, err, env.ErrInvalidName, req.Name)
	}
	for _, branch := range []string{"-x", "a..b", "a/", "x.lock", "a//b", "a/.b", "a b"} {
		_, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo, Branch: branch})
		require.ErrorIs(t, err, env.ErrInvalidBranch, branch)
	}
	for _, base := range []string{"feat/x", "origin/", "origin/-x"} {
		_, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo, Base: base})
		require.ErrorIs(t, err, env.ErrInvalidBase, base)
	}
	_, err := m.New(ctx, env.Request{Name: "task_1", Repo: env.Repo{Owner: "acme", Name: "unknown"}})
	require.ErrorIs(t, err, env.ErrUnknownRepo)

	m.Room = func() error { return errors.New("VOLUME_FULL") }
	_, err = m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.ErrorContains(t, err, "VOLUME_FULL")
	m.Room = nil

	writeFile(t, filepath.Join(must(pathsOf(t, m.Paths, repo).Env("task_9")), "left"), "x")
	_, err = m.New(ctx, env.Request{Name: "task_9", Repo: repo})
	require.ErrorIs(t, err, env.ErrEnvExists, "a folder no record holds stands where its worktree goes")
}

func TestNewWithAnInvalidFile(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	writeFile(t, filepath.Join(src, "colony.yaml"), "version: 1\nbogus: 1\n")
	commit(t, src, "broken")
	require.NoError(t, m.Sync(t.Context(), repo))
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.ErrorIs(t, err, colonyfile.ErrInvalidFile)
	assert.NoDirExists(t, must(pathsOf(t, m.Paths, repo).Env("task_1")))
}

func TestARepositoryWithoutAFileHasNoEnvironment(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	gitIn(t, src, "rm", "--quiet", "colony.yaml")
	commit(t, src, "no file")
	require.NoError(t, m.Sync(t.Context(), repo))
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.ErrorIs(t, err, colonyfile.ErrNoFile)
	assert.NoDirExists(t, must(pathsOf(t, m.Paths, repo).Env("task_1")))
	_, err = m.Registry.Load("task_1")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
}

func TestAGitThatFailsReadingTheFileIsNeverNoFile(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	m.Git = failing("ls-tree")
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.Error(t, err)
	require.NotErrorIs(t, err, colonyfile.ErrNoFile)

	m, _ = newManager(t)
	m.Git = failing("cat-file")
	_, err = m.MainFile(t.Context(), repo)
	require.Error(t, err)
	require.NotErrorIs(t, err, colonyfile.ErrNoFile)
	gitIn(t, pathsOf(t, m.Paths, repo).Git(), "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
	m.Git = gitcli.New()
	_, err = m.MainFile(t.Context(), repo)
	require.Error(t, err, "a default branch that cannot be read declares something unknown, not nothing")
}

// perEnv is a container isolated per environment, which a later version of Colony brings.
const perEnv = "services:\n  search: { type: container, image: getmeili/meilisearch:v1.20.0, port: 7700, memory: 1g, isolation: per-env }\n"

func TestNewRefusesWhatALaterVersionBrings(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	writeFile(t, filepath.Join(src, "colony.yaml"), file+perEnv)
	commit(t, src, "a container per environment")
	require.NoError(t, m.Sync(t.Context(), repo))
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.ErrorIs(t, err, env.ErrNotYetSupported)
	assert.Contains(t, err.Error(), "services.search")
	assert.NoDirExists(t, must(pathsOf(t, m.Paths, repo).Env("task_1")))
}

func TestNewNeverResetsABranchHoldingCommitsOriginLacks(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	g := pathsOf(t, m.Paths, repo).Git()
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	writeFile(t, filepath.Join(dir, "work.txt"), "work\n")
	commit(t, dir, "work")
	work := gitIn(t, dir, "rev-parse", "HEAD")
	require.NoError(t, os.RemoveAll(dir))
	require.NoError(t, m.Drop(t.Context(), "task_1"))
	assert.Equal(t, work, gitIn(t, g, "rev-parse", "refs/heads/colony/task_1"), "dropped, its branch kept")

	_, err = m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.ErrorIs(t, err, env.ErrUnpushed)
	assert.Equal(t, work, gitIn(t, g, "rev-parse", "refs/heads/colony/task_1"), "never reset to its start")
	assert.NoDirExists(t, dir)
}

func TestNewSetsWhoCommitsInTheWorktreeAlone(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	m.Identity = identity{"user.name": "Ada", "user.email": "ada@example.com"}
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	assert.Equal(t, "Ada", gitIn(t, dir, "config", "--worktree", "--get", "user.name"))
	assert.Equal(t, "ada@example.com", gitIn(t, dir, "config", "--worktree", "--get", "user.email"))
	_, err = gitErr(t, pathsOf(t, m.Paths, repo).Git(), "config", "--local", "--get", "user.name")
	require.Error(t, err, "never for the clone and the other worktrees")

	m.Identity = failingIdentity{}
	_, err = m.New(t.Context(), env.Request{Name: "task_2", Repo: repo})
	require.ErrorContains(t, err, "no identity")
	assert.NoDirExists(t, must(pathsOf(t, m.Paths, repo).Env("task_2")))
}

func TestTheWorktreeRunsTheHooksTheRepositoryDeclares(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	gitIn(t, src, "init", "--quiet", "--initial-branch", "main")
	writeFile(t, filepath.Join(src, "colony.yaml"), "version: 1\ngit: { hooks: .husky }\ncommands: { lint: { run: \"true\", cpu: 1, memory: 1g }, check: [lint] }\n")
	writeFile(t, filepath.Join(src, ".husky", "pre-commit"), "#!/bin/sh\necho hooked > \"$(git rev-parse --show-toplevel)/../hook-ran\"\n")
	require.NoError(t, os.Chmod(filepath.Join(src, ".husky", "pre-commit"), 0o755)) //nolint:gosec // a hook git runs
	commit(t, src, "first")

	m := manager(t, gitcli.New())
	shop := env.Repo{Owner: "acme", Name: "shop"}
	require.NoError(t, m.AddRepo(t.Context(), shop, src, ""))
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: shop})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	assert.Equal(t, filepath.Join(dir, ".husky"), gitIn(t, dir, "config", "--get", "core.hooksPath"))
	gitIn(t, dir, "-c", "user.email=a@example.com", "-c", "user.name=A", "commit", "--quiet", "--allow-empty", "-m", "work")
	assert.FileExists(t, filepath.Join(filepath.Dir(dir), "hook-ran"), "its hook ran")
}

func TestNewFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, prefix := range []string{"rev-parse --verify --quiet --end-of-options refs/remotes/origin/colony", "symbolic-ref", "worktree add", "rev-parse --verify --quiet --end-of-options HEAD", "config --worktree"} {
		m, _ := newManager(t)
		m.Identity = identity{"user.name": "Ada"}
		m.Git = failing(prefix)
		_, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
		require.Error(t, err, prefix)
		assert.NoDirExists(t, must(pathsOf(t, m.Paths, repo).Env("task_1")), prefix)
		_, err = m.Registry.Load("task_1")
		require.ErrorIs(t, err, env.ErrEnvNotFound, prefix)
	}

	m, _ := newManager(t)
	require.NoError(t, os.MkdirAll(m.Paths.Registry(), 0o700))
	writeFile(t, filepath.Join(m.Paths.Registry(), "broken.json"), "{")
	_, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.Error(t, err, "the registry cannot be listed for a block")

	m, _ = newManager(t)
	require.NoError(t, os.Remove(filepath.Join(pathsOf(t, m.Paths, repo).Root, env.ConfigFile)))
	_, err = m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.ErrorIs(t, err, env.ErrUnknownRepo, "a clone without its configuration")

	m, _ = newManager(t)
	blocked := filepath.Join(t.TempDir(), "file")
	writeFile(t, blocked, "x")
	m.Registry = brokenRegistry{m.Registry}
	_, err = m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.Error(t, err, "the registry cannot be locked")
}

// brokenRegistry cannot be locked.
type brokenRegistry struct{ env.Registry }

func (brokenRegistry) Lock() (func(), error) { return nil, errors.New("registry locked out") }

func TestSeedFailsOnAnUnreadableKey(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	m, _ := newManager(t)
	base := pathsOf(t, m.Paths, repo).Base()
	writeFile(t, filepath.Join(base, "pnpm-lock.yaml"), "lock: 1\n")
	require.NoError(t, os.MkdirAll(filepath.Join(base, "patches", "x.patch"), 0o700))
	require.NoError(t, os.Chmod(filepath.Join(base, "patches"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(base, "patches"), 0o700) }) //nolint:gosec // the folder of a test
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.Error(t, err)
}

func TestMarks(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Data: "heavy"})
	require.NoError(t, err)
	require.NoError(t, m.MarkInstalled("task_1", "k1"))
	require.NoError(t, m.MarkMigrated("task_1", "m1"))
	db := env.Provisioned{Service: "db", Type: "postgres", Name: "t_task_1"}
	cache := env.Provisioned{Service: "cache", Type: "redis", Name: "1"}
	fresh := env.Provisioned{Service: "db", Type: "postgres", Name: "t_task_1_test"}
	held, err := m.Held(t.Context(), "task_1")
	require.NoError(t, err)
	assert.Empty(t, held)
	require.NoError(t, m.Provisioned(t.Context(), "task_1", []env.Provisioned{db, cache}))
	require.NoError(t, m.Provisioned(t.Context(), "task_1", []env.Provisioned{db, fresh}))
	rec, err := m.Registry.Load("task_1")
	require.NoError(t, err)
	assert.Equal(t, "k1", rec.Installed)
	assert.Equal(t, "m1", rec.Migrated)
	assert.Equal(t, "heavy", rec.Scenario())
	assert.Equal(t, []env.Provisioned{db, cache, fresh}, rec.Provisioned,
		"a part kept twice is kept once; two parts of one service, both")
	held, err = m.Held(t.Context(), "task_1")
	require.NoError(t, err)
	assert.Equal(t, rec.Provisioned, held)
	_, err = m.Held(t.Context(), "nope")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
	require.NoError(t, m.SetData("task_1", ""))
	rec, err = m.Registry.Load("task_1")
	require.NoError(t, err)
	assert.Equal(t, env.DefaultData, rec.Scenario())
	assert.Empty(t, rec.Migrated, "migrated again")

	require.ErrorIs(t, m.MarkInstalled("nope", "k"), env.ErrEnvNotFound)
	m.Registry = brokenRegistry{m.Registry}
	require.Error(t, m.MarkInstalled("task_1", "k"))
}

func TestPortsAndRedisRunOut(t *testing.T) {
	t.Parallel()
	var records []env.Record
	for block := env.FirstPort; block+env.BlockSize-1 <= env.LastPort; block += env.BlockSize {
		records = append(records, env.Record{Block: block})
	}
	_, err := env.FreeBlock(records)
	require.ErrorIs(t, err, env.ErrNoPorts)
	block, err := env.FreeBlock(records[1:])
	require.NoError(t, err)
	assert.Equal(t, env.FirstPort, block)

	records = nil
	for db := 1; db < env.RedisDatabases; db++ {
		records = append(records, env.Record{Redis: db})
	}
	_, err = env.FreeRedis(records)
	require.ErrorIs(t, err, env.ErrNoRedis)
	db, err := env.FreeRedis(records[2:])
	require.NoError(t, err)
	assert.Equal(t, 1, db)
}

func TestRecords(t *testing.T) {
	t.Parallel()
	now := time.Now()
	assert.False(t, env.Record{State: env.StateCreating, Since: now}.Unfinished(now))
	assert.True(t, env.Record{State: env.StateCreating, Since: now.Add(-2 * env.Abandoned)}.Unfinished(now))
	assert.True(t, env.Record{State: env.StateRemoving, Since: now.Add(-2 * env.Abandoned)}.Unfinished(now))
	assert.False(t, env.Record{State: env.StateReady, Since: now.Add(-2 * env.Abandoned)}.Unfinished(now))
	require.ErrorIs(t, env.ValidName("../x"), env.ErrInvalidName)
	require.NoError(t, env.ValidName("task_1-b"))
}

func TestParseRepo(t *testing.T) {
	t.Parallel()
	r, err := env.ParseRepo("acme/shop-api-v2")
	require.NoError(t, err)
	assert.Equal(t, "acme/shop-api-v2", r.String())
	for _, bad := range []string{"api", "a/b/c", "../x", "a/..", "/x", "a b/c"} {
		_, err := env.ParseRepo(bad)
		require.ErrorIs(t, err, env.ErrInvalidRepo, bad)
	}
}

func TestTheLayoutOfARepository(t *testing.T) {
	t.Parallel()
	root := machine.Paths{Root: "/Users/dev/.colony"}
	p := pathsOf(t, root, repo)
	assert.Equal(t, "/Users/dev/.colony/repos/acme/api", p.Root)
	assert.Equal(t, "/Users/dev/.colony/colony/envs", env.RegistryDir(root))
	assert.Equal(t, "/Users/dev/.colony/tools/shims/acme/api/task_1", must(env.ShimsOf(root, repo, "task_1")))
	assert.Equal(t, "/Users/dev/.colony/repos/acme/api/homes/base-acme-api/gradle/caches", must(env.GradleReadOnlyCache(p, repo)))
	assert.Equal(t, "/Users/dev/.colony/.removing", env.Trash(root))
}

func TestKey(t *testing.T) {
	t.Parallel()
	a, b := t.TempDir(), t.TempDir()
	for _, dir := range []string{a, b} {
		writeFile(t, filepath.Join(dir, "pnpm-lock.yaml"), "1")
		writeFile(t, filepath.Join(dir, "patches", "x.patch"), "x")
	}
	ka, err := env.Key(a, []string{"pnpm-lock.yaml", "patches/**", "absent/**"})
	require.NoError(t, err)
	kb, err := env.Key(b, []string{"pnpm-lock.yaml", "patches/**", "absent/**"})
	require.NoError(t, err)
	assert.Equal(t, ka, kb)
	writeFile(t, filepath.Join(b, "patches", "y.patch"), "y")
	kb, err = env.Key(b, []string{"pnpm-lock.yaml", "patches/**"})
	require.NoError(t, err)
	assert.NotEqual(t, ka, kb)
	_, err = env.Key(a, []string{"[bad"})
	require.Error(t, err)
}

func TestWorkspacesAndTheFileOfTheDefaultBranch(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	ctx := t.Context()
	c, err := m.Config(repo)
	require.NoError(t, err)
	assert.Equal(t, env.DefaultWorkspace, c.Workspace)

	other := env.Repo{Owner: "acme", Name: "app"}
	require.NoError(t, m.AddRepo(ctx, other, src, "shop"))
	repos, err := m.Repos("shop")
	require.NoError(t, err)
	assert.Equal(t, []env.Repo{other}, repos)
	repos, err = m.Repos(env.DefaultWorkspace)
	require.NoError(t, err)
	assert.Equal(t, []env.Repo{repo}, repos)
	all, err := m.AllRepos()
	require.NoError(t, err)
	assert.ElementsMatch(t, []env.Repo{repo, other}, all)

	f, err := m.MainFile(ctx, repo)
	require.NoError(t, err)
	assert.Equal(t, []string{"http", "metro"}, f.Ports)

	gitIn(t, src, "rm", "--quiet", "colony.yaml")
	commit(t, src, "no file")
	require.NoError(t, m.Sync(ctx, repo))
	f, err = m.MainFile(ctx, repo)
	require.NoError(t, err)
	assert.Empty(t, f.Ports, "a default branch without a file declares nothing")

	_, err = m.Config(env.Repo{Owner: "acme", Name: "none"})
	require.ErrorIs(t, err, env.ErrUnknownRepo)
	writeFile(t, filepath.Join(pathsOf(t, m.Paths, repo).Root, env.ConfigFile), "{")
	_, err = m.Config(repo)
	require.Error(t, err)
	_, err = m.Repos("shop")
	require.Error(t, err)
}

func TestFindOutsideAnyEnvironment(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	_, err := m.Find(t.TempDir())
	require.ErrorIs(t, err, env.ErrEnvNotFound)
	require.NoError(t, os.MkdirAll(m.Paths.Registry(), 0o700))
	writeFile(t, filepath.Join(m.Paths.Registry(), "broken.json"), "{")
	_, err = m.Find(t.TempDir())
	require.Error(t, err)
}

func TestFindByAnotherPathToTheSameFolder(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "root")
	require.NoError(t, os.Symlink(target, link))
	for _, name := range []string{"task_1", "task_10", "task_2"} {
		require.NoError(t, os.MkdirAll(filepath.Join(target, "envs", name, "src"), 0o750))
	}
	m := manager(t, gitcli.New())
	require.NoError(t, m.Registry.Save(env.Record{Name: "task_1", Checkouts: []env.Checkout{{Repo: "acme/api", Path: filepath.Join(link, "envs", "task_1")}}}))
	require.NoError(t, m.Registry.Save(env.Record{Name: "task_2", Checkouts: []env.Checkout{{Repo: "acme/api", Path: filepath.Join(target, "envs", "task_2")}}}))

	for dir, want := range map[string]string{
		filepath.Join(link, "envs", "task_1", "src"):   "task_1",
		filepath.Join(target, "envs", "task_1", "src"): "task_1",
		filepath.Join(target, "envs", "task_1"):        "task_1",
		filepath.Join(link, "envs", "task_2"):          "task_2",
		filepath.Join(target, "envs", "task_2", "src"): "task_2",
	} {
		found, err := m.Find(dir)
		require.NoError(t, err, dir)
		assert.Equal(t, want, found.Name, dir)
	}
	for _, dir := range []string{
		filepath.Join(target, "envs", "task_10"),
		filepath.Join(link, "envs", "task_10", "src"),
		filepath.Join(target, "envs"),
		filepath.Join(target, "envs", "task_3"),
	} {
		_, err := m.Find(dir)
		require.ErrorIs(t, err, env.ErrEnvNotFound, dir)
	}
}

func TestDependency(t *testing.T) {
	t.Parallel()
	rec := env.Record{
		Name: "task_1",
		Checkouts: []env.Checkout{
			{Repo: "acme/app", Path: "/r/repos/acme/app/envs/task_1"},
			{Repo: "acme/api", Path: "/r/repos/acme/api/envs/task_1", Start: "abc", ReadOnly: true},
		},
		Ports: map[string]int{"metro": env.FirstPort, env.DependencyPort("api", "http"): env.FirstPort + 1},
	}
	assert.Equal(t, "acme", rec.RepoOwner())
	assert.Empty(t, env.Record{}.RepoOwner())
	seen, err := env.Dependency(rec, rec.RepoOwner(), "api")
	require.NoError(t, err)
	require.Len(t, seen.Checkouts, 1)
	assert.Equal(t, "/r/repos/acme/api/envs/task_1", seen.Checkouts[0].Path)
	assert.False(t, seen.Checkouts[0].ReadOnly, "its processes run in it")
	assert.Equal(t, map[string]int{"http": env.FirstPort + 1}, seen.Ports)
	assert.Equal(t, rec.Name, seen.Name, "the database and Redis of the environment")
	_, err = env.Dependency(rec, rec.RepoOwner(), "nope")
	require.ErrorIs(t, err, env.ErrDependency)
}

// gitErr runs git in dir and returns its error.
func gitErr(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	out, err := gitcli.Run(t.Context(), dir, nil, args...)
	return strings.TrimSpace(string(out)), err
}

// flock takes the lock of f, as Colony takes the lock of a repository.
func flock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) //nolint:gosec // a file descriptor fits an int
}

// funlock releases the lock of f.
func funlock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:gosec // a file descriptor fits an int
}

func TestNewRefusesAFileWithProblems(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	writeFile(t, filepath.Join(src, "colony.yaml"), strings.Replace(file, "ports: [http, metro]", "ports: [a, b, c, d, e, f, g, h, i, j, k]", 1))
	commit(t, src, "too many ports")
	require.NoError(t, m.Sync(t.Context(), repo))
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.ErrorIs(t, err, colonyfile.ErrProblems)
	assert.Contains(t, err.Error(), "ports")
	assert.NoDirExists(t, must(pathsOf(t, m.Paths, repo).Env("task_1")))
}

func TestNewStartsFromTheRefsOfOrigin(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	g := pathsOf(t, m.Paths, repo).Git()
	gitIn(t, src, "checkout", "--quiet", "feat/x")
	writeFile(t, filepath.Join(src, "other.txt"), "other\n")
	commit(t, src, "other")
	gitIn(t, src, "checkout", "--quiet", "main")
	require.NoError(t, m.Sync(t.Context(), repo))
	// A local branch named as a branch of origin, which a name alone would take for it.
	gitIn(t, g, "branch", "origin/main", "refs/remotes/origin/feat/x")
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	assert.Equal(t, gitIn(t, g, "rev-parse", "refs/remotes/origin/main"), rec.Checkouts[0].Start)

	for _, branch := range []string{"origin/feat/x", "refs/heads/x", "HEAD"} {
		_, err := m.New(t.Context(), env.Request{Name: "task_2", Repo: repo, Branch: branch})
		require.ErrorIs(t, err, env.ErrInvalidBranch, branch)
	}
}

func TestNewRefusesABranchCheckedOutElsewhere(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Branch: "feat/x"})
	require.NoError(t, err)
	_, err = m.New(t.Context(), env.Request{Name: "task_2", Repo: repo, Branch: "feat/x"})
	require.ErrorIs(t, err, env.ErrBranchCheckedOut)
	assert.NoDirExists(t, must(pathsOf(t, m.Paths, repo).Env("task_2")))
}

func TestNewAfterARemovalCutShortOnceUnlocked(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	g := pathsOf(t, m.Paths, repo).Git()
	// Unlocked and moved away, then killed before the clone forgot it.
	gitIn(t, g, "worktree", "unlock", rec.Checkouts[0].Path)
	require.NoError(t, os.Rename(rec.Checkouts[0].Path, filepath.Join(t.TempDir(), "moved")))
	require.NoError(t, m.Registry.Delete("task_1"))
	_, err = m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err, "the clone forgets it first")
}
