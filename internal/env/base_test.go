package env_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
)

func TestBaseIsDoubleBuffered(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	ctx := t.Context()
	paths := pathsOf(t, m.Paths, repo)

	active, err := m.ActiveBase(repo)
	require.NoError(t, err)
	assert.Empty(t, active)

	dir, changed, err := m.PrepareBase(ctx, repo)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, filepath.Join(paths.Envs(), ".base-a"), dir)
	require.NoError(t, m.SwapBase(repo, dir))
	active, err = m.ActiveBase(repo)
	require.NoError(t, err)
	assert.Equal(t, dir, active)
	assert.FileExists(t, filepath.Join(paths.Base(), "colony.yaml"), "base/ reads through the link")
	link, err := os.Readlink(paths.Base())
	require.NoError(t, err)
	assert.Equal(t, "envs/.base-a", link, "relative: the root may move")
	assert.Contains(t, gitIn(t, paths.Git(), "worktree", "list", "--porcelain"), "locked colony base")

	again, changed, err := m.PrepareBase(ctx, repo)
	require.NoError(t, err)
	assert.False(t, changed, "base/ already holds the last commit")
	assert.Equal(t, dir, again)

	writeFile(t, filepath.Join(src, "README.md"), "news\n")
	commit(t, src, "news")
	require.NoError(t, m.Sync(ctx, repo))
	next, changed, err := m.PrepareBase(ctx, repo)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, filepath.Join(paths.Envs(), ".base-b"), next)
	assert.FileExists(t, filepath.Join(next, "README.md"))
	assert.NoFileExists(t, filepath.Join(paths.Base(), "README.md"), "base/ keeps the old commit until the swap")
	require.NoError(t, m.SwapBase(repo, next))
	assert.FileExists(t, filepath.Join(paths.Base(), "README.md"))

	// The next commit reuses the first buffer, cleaned.
	writeFile(t, filepath.Join(dir, "leftover.txt"), "x")
	gitIn(t, src, "rm", "--quiet", "README.md")
	commit(t, src, "less")
	require.NoError(t, m.Sync(ctx, repo))
	third, changed, err := m.PrepareBase(ctx, repo)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, dir, third)
	assert.NoFileExists(t, filepath.Join(third, "README.md"))
	assert.NoFileExists(t, filepath.Join(third, "leftover.txt"))
}

func TestAPassOfBaseWaitsForTheInstallsCloningFromItsBuffer(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	ctx := t.Context()
	paths := pathsOf(t, m.Paths, repo)
	a, _, err := m.PrepareBase(ctx, repo)
	require.NoError(t, err)
	writeFile(t, filepath.Join(a, "node_modules", "left-pad", "index.js"), "1\n")
	require.NoError(t, m.SwapBase(repo, a))
	writeFile(t, filepath.Join(src, "README.md"), "news\n")
	commit(t, src, "news")
	require.NoError(t, m.Sync(ctx, repo))
	b, _, err := m.PrepareBase(ctx, repo)
	require.NoError(t, err)
	writeFile(t, filepath.Join(b, "node_modules", "left-pad", "index.js"), "2\n")

	// An install resolves base/ to a, and holds it while it clones; base/ swaps to b meanwhile, and
	// the next pass prepares a again: it waits for the install.
	cloning, release := make(chan struct{}), make(chan struct{})
	copies := m.Cloner
	m.Cloner = cloneFunc(func(ctx context.Context, src, dst string) error {
		close(cloning)
		<-release
		return copies.Clone(ctx, src, dst)
	})
	f := &colonyfile.File{Install: &colonyfile.Install{When: []string{"pnpm-lock.yaml"}, Clone: []string{"node_modules"}}}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "pnpm-lock.yaml"), "lock: 1\n")
	seeded := make(chan error, 1)
	go func() {
		_, err := m.Seed(ctx, f, paths.Base(), dir)
		seeded <- err
	}()
	<-cloning
	require.NoError(t, m.SwapBase(repo, b))
	writeFile(t, filepath.Join(src, "again.txt"), "again\n")
	commit(t, src, "again")
	require.NoError(t, m.Sync(ctx, repo))
	prepared := make(chan error, 1)
	go func() {
		_, _, err := m.PrepareBase(ctx, repo)
		prepared <- err
	}()
	select {
	case err := <-prepared:
		t.Fatalf("a was prepared while an install cloned from it: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	require.NoError(t, <-seeded)
	require.NoError(t, <-prepared)
	data, err := os.ReadFile(filepath.Join(dir, "node_modules", "left-pad", "index.js"))
	require.NoError(t, err)
	assert.Equal(t, "1\n", string(data), "the install cloned a whole, as it resolved it once")
}

func TestBaseFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, prefix := range []string{"rev-parse --verify --quiet --end-of-options refs/remotes/origin/HEAD", "worktree add"} {
		m, _ := newManager(t)
		m.Git = failing(prefix)
		_, _, err := m.PrepareBase(ctx, repo)
		require.Error(t, err, prefix)
	}
	for _, prefix := range []string{"checkout", "clean"} {
		m, src := newManager(t)
		dir, _, err := m.PrepareBase(ctx, repo)
		require.NoError(t, err)
		require.NoError(t, m.SwapBase(repo, dir))
		writeFile(t, filepath.Join(src, "x"), "x")
		commit(t, src, "x")
		require.NoError(t, m.Sync(ctx, repo))
		_, _, err = m.PrepareBase(ctx, repo)
		require.NoError(t, err, "base-b made")
		require.NoError(t, m.SwapBase(repo, filepath.Join(pathsOf(t, m.Paths, repo).Envs(), ".base-b")))
		writeFile(t, filepath.Join(src, "y"), "y")
		commit(t, src, "y")
		require.NoError(t, m.Sync(ctx, repo))
		m.Git = failing(prefix)
		_, _, err = m.PrepareBase(ctx, repo)
		require.Error(t, err, prefix)
	}

	m, _ := newManager(t)
	paths := pathsOf(t, m.Paths, repo)
	require.NoError(t, os.Mkdir(paths.Base(), 0o750))
	_, err := m.ActiveBase(repo)
	require.Error(t, err, "base/ is a folder, not a link")
	_, _, err = m.PrepareBase(ctx, repo)
	require.Error(t, err)
	require.Error(t, m.SwapBase(repo, filepath.Join(paths.Envs(), ".base-a")), "a folder stands where the link goes")

	blocked := filepath.Join(t.TempDir(), "file")
	writeFile(t, blocked, "x")
	m.Paths.Root = blocked
	require.Error(t, m.SwapBase(repo, "x"))
	_, err = m.LockBase(repo)
	require.Error(t, err)
}

func TestActiveBaseOfAnAbsoluteLink(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	paths := pathsOf(t, m.Paths, repo)
	require.NoError(t, os.Symlink("/elsewhere/.base-a", paths.Base()))
	active, err := m.ActiveBase(repo)
	require.NoError(t, err)
	assert.Equal(t, "/elsewhere/.base-a", active)
	_, err = m.Seed(t.Context(), &colonyfile.File{Install: &colonyfile.Install{Clone: []string{"node_modules"}}}, paths.Base(), t.TempDir())
	require.NoError(t, err, "a base/ leading nowhere: the worktree installs itself")
}

func TestOnePassOfBaseAtATime(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	unlock, err := m.LockBase(repo)
	require.NoError(t, err)
	second := make(chan func(), 1)
	go func() {
		unlockSecond, err := m.LockBase(repo)
		if err != nil {
			close(second)
			return
		}
		second <- unlockSecond
	}()
	select {
	case <-second:
		t.Fatal("two passes of base/ at once")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	unlockSecond, ok := <-second
	require.True(t, ok)
	unlockSecond()
}

func TestSeedNeverRemovesNorWritesOutsideTheWorktree(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	base := pathsOf(t, m.Paths, repo).Base()
	writeFile(t, filepath.Join(base, "pnpm-lock.yaml"), "lock: 1\n")
	writeFile(t, filepath.Join(base, "node_modules", "left-pad", "index.js"), "1\n")
	writeFile(t, filepath.Join(base, "packages", "app", "node_modules", "x"), "x")
	install := func(clone ...string) *colonyfile.File {
		return &colonyfile.File{Install: &colonyfile.Install{When: []string{"pnpm-lock.yaml"}, Clone: clone}}
	}
	worktree := func() string {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "pnpm-lock.yaml"), "lock: 1\n")
		return dir
	}

	// A link of the worktree where the folder goes, the last part or one on the way.
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "precious.txt"), "precious\n")
	writeFile(t, filepath.Join(outside, "app", "node_modules", "precious.txt"), "precious\n")
	dir := worktree()
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "node_modules")))
	_, err := m.Seed(ctx, install("node_modules"), base, dir)
	require.ErrorIs(t, err, env.ErrUnsafePath)
	dir = worktree()
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "packages")))
	_, err = m.Seed(ctx, install("packages/app/node_modules"), base, dir)
	require.ErrorIs(t, err, env.ErrUnsafePath)
	assert.FileExists(t, filepath.Join(outside, "precious.txt"), "nothing outside removed")
	assert.FileExists(t, filepath.Join(outside, "app", "node_modules", "precious.txt"))
	assert.NoFileExists(t, filepath.Join(outside, "left-pad", "index.js"), "nothing outside written")

	// A folder written to leave the worktree, or the worktree itself.
	for _, folder := range []string{"../elsewhere", "/tmp/elsewhere", ".", "a/../.."} {
		_, err := m.Seed(ctx, install(folder), base, worktree())
		require.ErrorIs(t, err, env.ErrUnsafePath, folder)
	}

	// A link in base/ where the folder comes from.
	linked := t.TempDir()
	writeFile(t, filepath.Join(linked, "pnpm-lock.yaml"), "lock: 1\n")
	require.NoError(t, os.Symlink(outside, filepath.Join(linked, "node_modules")))
	_, err = m.Seed(ctx, install("node_modules"), linked, worktree())
	require.ErrorIs(t, err, env.ErrUnsafePath)

	// Folders inside, nested ones too, are cloned.
	dir = worktree()
	key, err := m.Seed(ctx, install("node_modules", "packages/app/node_modules"), base, dir)
	require.NoError(t, err)
	assert.NotEmpty(t, key)
	assert.FileExists(t, filepath.Join(dir, "node_modules", "left-pad", "index.js"))
	assert.FileExists(t, filepath.Join(dir, "packages", "app", "node_modules", "x"))
}

func TestAHoldOfBaseKeepsItsBufferFromThePasses(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	ctx := t.Context()
	dir, release, err := m.HoldBase(repo)
	require.NoError(t, err)
	assert.Empty(t, dir, "no base/ yet")
	assert.Nil(t, release)

	a, _, err := m.PrepareBase(ctx, repo)
	require.NoError(t, err)
	require.NoError(t, m.SwapBase(repo, a))
	held, release, err := m.HoldBase(repo)
	require.NoError(t, err)
	real, err := filepath.EvalSymlinks(a)
	require.NoError(t, err)
	assert.Equal(t, real, held, "the buffer base/ links to, resolved")
	writeFile(t, filepath.Join(src, "README.md"), "news\n")
	commit(t, src, "news")
	require.NoError(t, m.Sync(ctx, repo))
	b, _, err := m.PrepareBase(ctx, repo)
	require.NoError(t, err, "the other buffer is free")
	require.NoError(t, m.SwapBase(repo, b))
	writeFile(t, filepath.Join(src, "again.txt"), "again\n")
	commit(t, src, "again")
	require.NoError(t, m.Sync(ctx, repo))
	prepared := make(chan error, 1)
	go func() {
		_, _, err := m.PrepareBase(context.Background(), repo)
		prepared <- err
	}()
	select {
	case err := <-prepared:
		t.Fatalf("a was prepared while it was held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	release()
	require.NoError(t, <-prepared)
}

func TestHoldBaseRefusesAnInvalidRepository(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	_, _, err := m.HoldBase(env.Repo{Owner: "..", Name: "api"})
	require.Error(t, err)
}
