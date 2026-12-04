package gc_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	copycloner "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/gc"
	"github.com/hubloo/colony/internal/git"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/gittest"
	"github.com/hubloo/colony/internal/git/user"
	"github.com/hubloo/colony/internal/machine"
)

var shop = env.Repo{Owner: "acme", Name: "shop"}

// write writes a file, making its folder, last modified at.
func write(t *testing.T, path, content string, at time.Time) {
	t.Helper()
	gittest.Write(t, path, content)
	require.NoError(t, os.Chtimes(path, at, at))
}

// origin makes a repository on main whose colony.yaml cleans build/ and vendor/, with a
// .gitignore of build/ and a tracked vendor/kept.txt.
func origin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gittest.Exec(t, dir, "init", "--quiet", "--initial-branch", "main")
	gittest.Write(t, filepath.Join(dir, colonyfile.FileName), cleanupFile)
	gittest.Write(t, filepath.Join(dir, ".gitignore"), "build/\n")
	gittest.Write(t, filepath.Join(dir, "vendor", "kept.txt"), "tracked\n")
	gittest.Exec(t, dir, "add", "-A")
	gittest.Commit(t, dir, "first")
	return dir
}

// manager makes a root holding acme/shop, cloned from origin.
func manager(t *testing.T) *env.Manager {
	t.Helper()
	root := machine.Paths{Root: t.TempDir()}
	m := env.NewManager(root, files.NewRegistry(root.Registry()), gitcli.New(), copycloner.New(), user.NewIdentity(), user.NewCredentials())
	require.NoError(t, m.AddRepo(t.Context(), shop, origin(t), ""))
	return m
}

// collector is the collector of the root of m, its disk free as free says, in percent of 100.
func collector(m *env.Manager, free *int) *gc.Collector {
	return &gc.Collector{
		Paths: m.Paths, Envs: m, Now: time.Now, Log: zerolog.Nop(),
		Disk: func() (machine.Disk, error) {
			return machine.Disk{Total: 100, Free: colonyfile.Memory(*free)}, nil
		},
	}
}

func pathsOf(items []gc.Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Path)
	}
	return out
}

const cleanupFile = "version: 1\ncleanup: { paths: [build, vendor] }\ncommands: { lint: { run: \"true\", cpu: 1, memory: 1g }, check: [lint] }\n"

func TestACollectorKeepsTheRootWithinBounds(t *testing.T) {
	t.Parallel()
	now := time.Now()
	old := now.Add(-20 * 24 * time.Hour)
	m := manager(t)
	root := m.Paths
	idle, err := m.New(t.Context(), env.Request{Name: "task_idle", Repo: shop})
	require.NoError(t, err)
	busy, err := m.New(t.Context(), env.Request{Name: "task_busy", Repo: shop})
	require.NoError(t, err)
	paths := repoPaths(t, root, shop)
	for _, rec := range []env.Record{idle, busy} {
		write(t, filepath.Join(rec.Checkouts[0].Path, "build", "app.bin"), "built", now)
	}
	write(t, filepath.Join(must(paths.Logs("task_gone")), "test.log"), "old", old)
	write(t, filepath.Join(must(paths.Logs("task_recent")), "test.log"), "recent", now)
	write(t, filepath.Join(must(paths.Logs("task_idle")), "lint.log"), "old log of a live one", old)
	write(t, filepath.Join(must(paths.Artifacts("task_gone")), "shot.png"), "png", old)
	write(t, filepath.Join(must(env.ShimsOf(root, shop, "task_gone")), "xcodebuild"), "#!/bin/sh", now)
	write(t, filepath.Join(must(env.ShimsOf(root, shop, "task_idle")), "xcodebuild"), "#!/bin/sh", old)
	metroGone := filepath.Join(paths.Cache(), "metro", "task_gone")
	write(t, filepath.Join(metroGone, "metro-cache", "a"), "transformed", old)
	result := filepath.Join(root.Results(), "acme", "shop", "lint", "k1")
	write(t, filepath.Join(result, "output.log"), "ok", old)
	write(t, filepath.Join(root.Results(), "acme", "shop", "lint", "k2", "output.log"), "ok", now)
	readOnly := filepath.Join(must(paths.Logs("task_gone")), "mod")
	write(t, filepath.Join(readOnly, "go.mod"), "module x", old)
	for _, dir := range []string{readOnly, must(paths.Logs("task_gone")), must(paths.Artifacts("task_gone")), result, metroGone, filepath.Join(metroGone, "metro-cache")} {
		require.NoError(t, os.Chtimes(dir, old, old))
	}
	require.NoError(t, os.Chmod(readOnly, 0o555), "as Go leaves its module cache")

	free := 80
	c := collector(m, &free)
	c.Busy = func(name string) bool { return name == "task_busy" }
	plan, err := c.Plan(t.Context())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		must(paths.Logs("task_gone")), must(paths.Artifacts("task_gone")), must(env.ShimsOf(root, shop, "task_gone")),
		filepath.Join(must(paths.Logs("task_idle")), "lint.log"), result,
	}, pathsOf(plan), "what an environment gone left (its shims at once), old logs and results; the disk has room; the cache of metro is shared")

	free = 20
	plan, err = c.Plan(t.Context())
	require.NoError(t, err)
	assert.Contains(t, pathsOf(plan), filepath.Join(idle.Checkouts[0].Path, "build"), "the disk short: the build folder of an idle environment")
	assert.NotContains(t, pathsOf(plan), filepath.Join(busy.Checkouts[0].Path, "build"), "never one a command runs in")
	assert.NotContains(t, pathsOf(plan), filepath.Join(idle.Checkouts[0].Path, "vendor"), "never a folder git tracks")

	freed, err := c.Apply(plan)
	require.NoError(t, err)
	assert.Positive(t, freed)
	assert.NoDirExists(t, must(paths.Logs("task_gone")), "a read-only folder too")
	assert.NoDirExists(t, filepath.Join(idle.Checkouts[0].Path, "build"))
	assert.FileExists(t, filepath.Join(idle.Checkouts[0].Path, "vendor", "kept.txt"))
	assert.DirExists(t, must(paths.Logs("task_recent")))
	entries, err := os.ReadDir(env.Trash(root))
	require.NoError(t, err)
	assert.Empty(t, entries, "the trash is emptied")
}

func TestApplyRemovesNothingOutsideTheRoot(t *testing.T) {
	t.Parallel()
	m := manager(t)
	free := 80
	c := collector(m, &free)
	outside := t.TempDir()
	_, err := c.Apply([]gc.Item{{Path: outside}})
	require.Error(t, err, "nothing outside the root")
	assert.DirExists(t, outside)
	require.NoError(t, os.MkdirAll(env.Trash(m.Paths), 0o750))
	_, err = c.Apply([]gc.Item{{Path: env.Trash(m.Paths)}, {Path: filepath.Join(env.Trash(m.Paths), "x")}})
	require.Error(t, err, "never the trash itself")
	_, err = c.Apply([]gc.Item{{Path: m.Paths.Root}})
	require.Error(t, err, "never the root itself")
	freed, err := c.Apply([]gc.Item{{Path: filepath.Join(m.Paths.Root, "gone"), Bytes: 3}})
	require.NoError(t, err, "a path already gone is no error")
	assert.Equal(t, int64(3), freed)
}

func TestApplyFailsWhenTheTrashCannotBeMade(t *testing.T) {
	t.Parallel()
	m := manager(t)
	free := 80
	c := collector(m, &free)
	write(t, env.Trash(m.Paths), "a file where the trash goes", time.Now())
	target := filepath.Join(m.Paths.Root, "logs-left")
	write(t, filepath.Join(target, "a.log"), "x", time.Now())
	_, err := c.Apply([]gc.Item{{Path: target}})
	require.Error(t, err)
	assert.DirExists(t, target, "left where it was")
}

func TestBusyNilTakesEveryEnvironmentAsBusy(t *testing.T) {
	t.Parallel()
	m := manager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: shop})
	require.NoError(t, err)
	write(t, filepath.Join(rec.Checkouts[0].Path, "build", "app.bin"), "built", time.Now())
	free := 5
	c := collector(m, &free)
	plan, err := c.Plan(t.Context())
	require.NoError(t, err)
	assert.NotContains(t, pathsOf(plan), filepath.Join(rec.Checkouts[0].Path, "build"), "a command line does not know what runs")

	c.Busy = func(string) bool { return false }
	plan, err = c.Plan(t.Context())
	require.NoError(t, err)
	assert.Contains(t, pathsOf(plan), filepath.Join(rec.Checkouts[0].Path, "build"))
}

func TestTheIdleBuildFoldersOfAnEnvironmentBeingMadeStay(t *testing.T) {
	t.Parallel()
	m := manager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: shop})
	require.NoError(t, err)
	write(t, filepath.Join(rec.Checkouts[0].Path, "build", "app.bin"), "built", time.Now())
	rec.State = env.StateRemoving
	rec.Since = time.Now()
	require.NoError(t, m.Registry.Save(rec))
	free := 5
	c := collector(m, &free)
	c.Busy = func(string) bool { return false }
	plan, err := c.Plan(t.Context())
	require.NoError(t, err)
	assert.NotContains(t, pathsOf(plan), filepath.Join(rec.Checkouts[0].Path, "build"), "only a ready environment is idle")
}

func TestTheHomeAndTheShimsOfBaseStay(t *testing.T) {
	t.Parallel()
	old := time.Now().Add(-30 * 24 * time.Hour)
	m := manager(t)
	paths := repoPaths(t, m.Paths, shop)
	base := env.BaseName(shop)
	write(t, filepath.Join(must(paths.Home(base)), "gradle", "caches", "modules-2", "a.jar"), "jar", old)
	write(t, filepath.Join(must(env.ShimsOf(m.Paths, shop, base)), "xcodebuild"), "#!/bin/sh", old)
	write(t, filepath.Join(must(paths.Home("task_gone")), "expo", "state.json"), "{}", old)
	write(t, filepath.Join(must(env.ShimsOf(m.Paths, shop, "task_gone")), "xcodebuild"), "#!/bin/sh", old)
	for _, dir := range []string{
		must(paths.Home(base)), filepath.Join(must(paths.Home(base)), "gradle"), filepath.Join(must(paths.Home(base)), "gradle", "caches"),
		filepath.Join(must(paths.Home(base)), "gradle", "caches", "modules-2"),
		must(paths.Home("task_gone")), filepath.Join(must(paths.Home("task_gone")), "expo"),
	} {
		require.NoError(t, os.Chtimes(dir, old, old))
	}
	free := 80
	c := collector(m, &free)
	plan, err := c.Plan(t.Context())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{must(paths.Home("task_gone")), must(env.ShimsOf(m.Paths, shop, "task_gone"))}, pathsOf(plan),
		"the home of base/, which the environments read, and its shims are no environment gone")
}

func TestReconcilingTheEnvironmentsWithTheRegistry(t *testing.T) {
	t.Parallel()
	m := manager(t)
	var envs []env.Record
	for _, name := range []string{"task_clean", "task_dirty", "task_gone"} {
		rec, err := m.New(t.Context(), env.Request{Name: name, Repo: shop})
		require.NoError(t, err)
		envs = append(envs, rec)
	}
	require.NoError(t, m.Registry.Delete("task_clean"))
	require.NoError(t, m.Registry.Delete("task_dirty"))
	write(t, filepath.Join(envs[1].Checkouts[0].Path, "draft.txt"), "work\n", time.Now())
	require.NoError(t, os.RemoveAll(envs[2].Checkouts[0].Path))

	free := 80
	c := collector(m, &free)
	_, err := c.Reconcile(t.Context(), false)
	require.NoError(t, err)
	bare := repoPaths(t, m.Paths, shop).Git()
	assert.NoDirExists(t, envs[0].Checkouts[0].Path, "a worktree no environment records goes")
	assert.NotContains(t, gittest.Exec(t, bare, "worktree", "list"), "task_clean", "and the clone forgets it")
	assert.FileExists(t, filepath.Join(envs[1].Checkouts[0].Path, "draft.txt"), "unless it holds work not committed")
	_, err = m.Registry.Load("task_gone")
	require.ErrorIs(t, err, env.ErrEnvNotFound, "a record whose worktree is gone goes")
	assert.NotContains(t, gittest.Exec(t, bare, "branch", "--list"), "colony/task_gone", "its branch, holding nothing of its own, too")
	entries, err := os.ReadDir(env.Trash(m.Paths))
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestReconcileKeepsTheBranchOfAnEnvironmentGoneHoldingCommitsOriginLacks(t *testing.T) {
	t.Parallel()
	m := manager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: shop})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	gittest.Write(t, filepath.Join(dir, "work.txt"), "work\n")
	gittest.Exec(t, dir, "add", "work.txt")
	gittest.Commit(t, dir, "work")
	commit := gittest.Exec(t, dir, "rev-parse", "HEAD")
	require.NoError(t, os.RemoveAll(dir))

	free := 80
	_, err = collector(m, &free).Reconcile(t.Context(), false)
	require.NoError(t, err)
	_, err = m.Registry.Load("task_1")
	require.ErrorIs(t, err, env.ErrEnvNotFound, "the environment goes")
	assert.Equal(t, commit, gittest.Exec(t, repoPaths(t, m.Paths, shop).Git(), "rev-parse", "refs/heads/colony/task_1"),
		"its branch stays, with the commit origin lacks")
}

func TestReconcileNeverTakesAnEnvironmentBeingMade(t *testing.T) {
	t.Parallel()
	m := manager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_made", Repo: shop})
	require.NoError(t, err)
	rec.State, rec.Since = env.StateCreating, time.Now()
	require.NoError(t, m.Registry.Save(rec))
	paths := repoPaths(t, m.Paths, shop)
	early := env.Record{
		Name: "task_early", State: env.StateCreating, Since: time.Now(), Block: env.FirstPort + env.BlockSize,
		Checkouts: []env.Checkout{{Repo: shop.String(), Path: must(paths.Env("task_early")), Branch: "colony/task_early"}},
	}
	require.NoError(t, m.Registry.Save(early))
	abandoned := env.Record{
		Name: "task_left", State: env.StateCreating, Since: time.Now().Add(-2 * env.Abandoned), Block: env.FirstPort + 2*env.BlockSize,
		Checkouts: []env.Checkout{{Repo: shop.String(), Path: must(paths.Env("task_left")), Branch: "colony/task_left"}},
	}
	require.NoError(t, m.Registry.Save(abandoned))

	free := 80
	_, err = collector(m, &free).Reconcile(t.Context(), false)
	require.NoError(t, err)
	assert.DirExists(t, rec.Checkouts[0].Path, "the folder of an environment being made is known by its record")
	loaded, err := m.Registry.Load("task_made")
	require.NoError(t, err)
	assert.Equal(t, env.StateCreating, loaded.State)
	_, err = m.Registry.Load("task_early")
	require.NoError(t, err, "a record made before its worktree, the worktree not there yet, stays")
	_, err = m.Registry.Load("task_left")
	require.ErrorIs(t, err, env.ErrEnvNotFound, "one a stopped Colony left being made an hour ago goes")
}

func TestReconcileKeepsAFolderWhoseStateCannotBeRead(t *testing.T) {
	t.Parallel()
	m := manager(t)
	paths := repoPaths(t, m.Paths, shop)
	plain := must(paths.Env("task_plain"))
	write(t, filepath.Join(plain, "notes.txt"), "no worktree", time.Now())
	rec, err := m.New(t.Context(), env.Request{Name: "task_broken", Repo: shop})
	require.NoError(t, err)
	require.NoError(t, m.Registry.Delete("task_broken"))
	broken := rec.Checkouts[0].Path
	require.NoError(t, os.WriteFile(filepath.Join(broken, ".git"), []byte("gitdir: /nowhere/at/all\n"), 0o600))
	write(t, filepath.Join(paths.Envs(), "a-file"), "not a folder", time.Now())
	write(t, filepath.Join(paths.Envs(), ".hidden", "x"), "a buffer of base/", time.Now())

	free := 80
	_, err = collector(m, &free).Reconcile(t.Context(), false)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(plain, "notes.txt"), "git status fails there: kept, never taken for clean")
	assert.DirExists(t, broken, "its .git broken: kept")
	assert.FileExists(t, filepath.Join(paths.Envs(), "a-file"))
	assert.DirExists(t, filepath.Join(paths.Envs(), ".hidden"))
}

func TestReconcileReportsABrokenRegistry(t *testing.T) {
	t.Parallel()
	m := manager(t)
	require.NoError(t, os.MkdirAll(m.Paths.Registry(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(m.Paths.Registry(), "broken.json"), []byte("{"), 0o600))
	free := 80
	c := collector(m, &free)
	_, err := c.Reconcile(t.Context(), false)
	require.Error(t, err)
	_, err = c.Plan(t.Context())
	require.Error(t, err)
	_, _, err = c.Pass(t.Context())
	require.Error(t, err)
}

func TestReconcileFailsWhenTheTrashCannotBeMade(t *testing.T) {
	t.Parallel()
	m := manager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: shop})
	require.NoError(t, err)
	require.NoError(t, m.Registry.Delete("task_1"))
	write(t, env.Trash(m.Paths), "a file where the trash goes", time.Now())
	free := 80
	_, err = collector(m, &free).Reconcile(t.Context(), false)
	require.Error(t, err)
	assert.DirExists(t, rec.Checkouts[0].Path, "left where it was")
}

func TestPassMaintainsTheClones(t *testing.T) {
	t.Parallel()
	m := manager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: shop})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	for _, name := range []string{"a.txt", "b.txt"} {
		gittest.Write(t, filepath.Join(dir, name), name+"\n")
		gittest.Exec(t, dir, "add", name)
		gittest.Commit(t, dir, name)
	}
	bare := repoPaths(t, m.Paths, shop).Git()
	require.NotEqual(t, "0", loose(t, bare), "the commits of a worktree write loose objects into the clone")
	stale := filepath.Join(bare, "refs", "heads", "x.lock")
	fresh := filepath.Join(bare, "refs", "heads", "y.lock")
	long := time.Now().Add(-2 * git.StaleLock)
	write(t, stale, "", long)
	write(t, fresh, "", time.Now())

	free := 80
	c := collector(m, &free)
	_, _, err = c.Pass(t.Context())
	require.NoError(t, err)
	assert.NoFileExists(t, stale, "a lock file a killed git left goes")
	assert.FileExists(t, fresh, "one git may still hold stays")
	_, _, err = c.Pass(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "0", loose(t, bare), "the loose objects packed")
	assert.Contains(t, gittest.Exec(t, bare, "count-objects", "-v"), "packs: ")
}

func TestPassReportsAClonesThatCannotBeMaintained(t *testing.T) {
	t.Parallel()
	m := manager(t)
	bare := repoPaths(t, m.Paths, shop).Git()
	require.NoError(t, os.RemoveAll(bare))
	require.NoError(t, os.MkdirAll(bare, 0o750))
	free := 80
	_, _, err := collector(m, &free).Pass(t.Context())
	require.ErrorContains(t, err, "maintain acme/shop")
}

// loose is how many loose objects a repository holds.
func loose(t *testing.T, dir string) string {
	t.Helper()
	for line := range strings.SplitSeq(gittest.Exec(t, dir, "count-objects", "-v"), "\n") {
		if count, ok := strings.CutPrefix(line, "count: "); ok {
			return count
		}
	}
	t.Fatalf("count-objects of %s gives no count", dir)
	return ""
}

func TestTheThresholdsOfTheDisk(t *testing.T) {
	t.Parallel()
	root := machine.Paths{Root: t.TempDir()}
	m := env.NewManager(root, files.NewRegistry(root.Registry()), gitcli.New(), copycloner.New(), user.NewIdentity(), user.NewCredentials())
	fresh := filepath.Join(root.Results(), "acme", "shop", "lint", "k1")
	write(t, filepath.Join(fresh, "output.log"), "ok", time.Now())
	free := 50
	c := collector(m, &free)

	plan, err := c.Plan(t.Context())
	require.NoError(t, err)
	assert.Empty(t, plan, "a fresh result stays while the disk has room")

	free = 15
	plan, err = c.Plan(t.Context())
	require.NoError(t, err)
	require.Len(t, plan, 1, "under 20 %: every result goes")
	assert.Equal(t, fresh, plan[0].Path)
}

func TestRoom(t *testing.T) {
	t.Parallel()
	const gib = colonyfile.Memory(1 << 30)
	for _, tc := range []struct {
		name string
		disk func() (machine.Disk, error)
		full bool
	}{
		{"a large disk under a tenth free, with room in bytes", func() (machine.Disk, error) { return machine.Disk{Total: 1024 * gib, Free: 50 * gib}, nil }, false},
		{"under a tenth and under the floor", func() (machine.Disk, error) { return machine.Disk{Total: 100 * gib, Free: 5 * gib}, nil }, true},
		{"a small disk with a fifth free", func() (machine.Disk, error) { return machine.Disk{Total: 50 * gib, Free: 10 * gib}, nil }, false},
		{"a disk that cannot be measured", func() (machine.Disk, error) { return machine.Disk{}, errors.New("statfs failed") }, false},
		{"a disk of no size", func() (machine.Disk, error) { return machine.Disk{}, nil }, false},
		{"no measure", nil, false},
	} {
		c := &gc.Collector{Disk: tc.disk}
		err := c.Room()
		if tc.full {
			require.ErrorIs(t, err, gc.ErrVolumeFull, tc.name)
			assert.Contains(t, err.Error(), "5g", tc.name)
			continue
		}
		require.NoError(t, err, tc.name)
	}
}

func TestTheBuildsKeptAreBounded(t *testing.T) {
	t.Parallel()
	now := time.Now()
	m := manager(t)
	builds := filepath.Join(repoPaths(t, m.Paths, shop).Builds(), "app-ios")
	keep := func(key string, used time.Time) string {
		dir := filepath.Join(builds, key)
		write(t, filepath.Join(dir, "output", "App"), "binary", used)
		data, err := json.Marshal(map[string]time.Time{"built": used, "used": used})
		require.NoError(t, err)
		write(t, filepath.Join(dir, "meta.json"), string(data), used)
		return dir
	}
	stale := keep("k1", now.Add(-20*24*time.Hour))
	older := keep("k2", now.Add(-3*time.Hour))
	last := keep("k3", now.Add(-2*time.Hour))
	half := filepath.Join(builds, ".put-1")
	write(t, filepath.Join(half, "output", "App"), "half", now.Add(-2*24*time.Hour))
	for _, dir := range []string{filepath.Join(half, "output"), half} {
		require.NoError(t, os.Chtimes(dir, now.Add(-2*24*time.Hour), now.Add(-2*24*time.Hour)))
	}
	writing := filepath.Join(builds, ".put-2")
	write(t, filepath.Join(writing, "output", "App"), "half", now)

	free := 80
	c := collector(m, &free)
	c.Busy = func(string) bool { return false }
	plan, err := c.Plan(t.Context())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{stale, half}, pathsOf(plan), "unused for 14 days, or never kept whole")

	free = 10
	plan, err = c.Plan(t.Context())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{stale, older, half}, pathsOf(plan), "the disk short: all but the last used")
	assert.NotContains(t, pathsOf(plan), last)
	assert.NotContains(t, pathsOf(plan), writing, "one being kept")
}

func TestSize(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a"), "123", time.Now())
	write(t, filepath.Join(dir, "sub", "b"), "45", time.Now())
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir, "link")))
	assert.Equal(t, int64(5)+int64(len(mustReadlink(t, filepath.Join(dir, "link")))), gc.Size(dir), "a link counts as itself, never followed")
	assert.Zero(t, gc.Size(filepath.Join(dir, "none")))
}

func mustReadlink(t *testing.T, path string) string {
	t.Helper()
	target, err := os.Readlink(path)
	require.NoError(t, err)
	return target
}

// repoPaths are the folders of a repository under root.
func repoPaths(t *testing.T, root machine.Paths, r env.Repo) machine.RepoPaths {
	t.Helper()
	paths, err := env.PathsOf(root, r)
	require.NoError(t, err)
	return paths
}

// must is the path of a folder whose name a test writes valid.
func must(path string, err error) string {
	if err != nil {
		panic(err)
	}
	return path
}

func TestReconcileKeepsWhatTheUserConfiguresStatusToHide(t *testing.T) {
	t.Parallel()
	m := manager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: shop})
	require.NoError(t, err)
	require.NoError(t, m.Registry.Delete("task_1"))
	bare := repoPaths(t, m.Paths, shop).Git()
	gittest.Exec(t, bare, "config", "status.showUntrackedFiles", "no")
	write(t, filepath.Join(rec.Checkouts[0].Path, "notes", "draft.txt"), "work\n", time.Now())

	free := 80
	_, err = collector(m, &free).Reconcile(t.Context(), false)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(rec.Checkouts[0].Path, "notes", "draft.txt"), "a new file is work, whatever git status shows by default")
}

func TestReconcileKeepsADetachedWorktreeHoldingCommitsOriginLacks(t *testing.T) {
	t.Parallel()
	m := manager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: shop})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	gittest.Exec(t, dir, "checkout", "--quiet", "--detach")
	write(t, filepath.Join(dir, "work.txt"), "work\n", time.Now())
	gittest.Exec(t, dir, "add", "work.txt")
	gittest.Commit(t, dir, "work")
	require.NoError(t, m.Registry.Delete("task_1"))

	free := 80
	items, err := collector(m, &free).Reconcile(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, items)
	assert.FileExists(t, filepath.Join(dir, "work.txt"), "its commit, on no branch, would be lost")
}

func TestReconcileWithTheRootNamedThroughALink(t *testing.T) {
	t.Parallel()
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "root")
	require.NoError(t, os.Symlink(real, link))
	through := machine.Paths{Root: link}
	m := env.NewManager(through, files.NewRegistry(through.Registry()), gitcli.New(), copycloner.New(), user.NewIdentity(), user.NewCredentials())
	require.NoError(t, m.AddRepo(t.Context(), shop, origin(t), ""))
	var live []string
	for _, name := range []string{"task_1", "task_2"} {
		rec, err := m.New(t.Context(), env.Request{Name: name, Repo: shop})
		require.NoError(t, err)
		live = append(live, rec.Checkouts[0].Path)
	}

	// The cleanup names the root by its real path, the records by the link.
	free := 80
	c := collector(m, &free)
	c.Paths = machine.Paths{Root: real}
	items, err := c.Reconcile(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, items)
	for _, dir := range live {
		assert.DirExists(t, dir, "a live environment, whatever the name of the root")
	}
	records, err := m.Registry.List()
	require.NoError(t, err)
	assert.Len(t, records, 2)
}

func TestReconcileForgetsAWorktreeLeftLockedWithoutItsFolder(t *testing.T) {
	t.Parallel()
	m := manager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: shop})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	// A removal killed between moving the folder and having the clone forget it.
	require.NoError(t, m.Registry.Delete("task_1"))
	require.NoError(t, os.Rename(dir, filepath.Join(t.TempDir(), "moved")))
	bare := repoPaths(t, m.Paths, shop).Git()
	require.Contains(t, gittest.Exec(t, bare, "worktree", "list", "--porcelain"), "locked colony env task_1")
	_, err = m.New(t.Context(), env.Request{Name: "task_1", Repo: shop})
	require.ErrorIs(t, err, env.ErrBranchCheckedOut, "the clone keeps the name and its branch")

	free := 80
	c := collector(m, &free)
	items, err := c.Reconcile(t.Context(), true)
	require.NoError(t, err)
	require.Len(t, items, 1, "a dry run lists it")
	assert.True(t, env.SamePath(dir, items[0].Path), items[0].Path)
	assert.Contains(t, gittest.Exec(t, bare, "worktree", "list"), "task_1", "and forgets nothing")

	items, err = c.Reconcile(t.Context(), false)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.True(t, env.SamePath(dir, items[0].Path), items[0].Path)
	assert.NotContains(t, gittest.Exec(t, bare, "worktree", "list"), "task_1")
	_, err = m.New(t.Context(), env.Request{Name: "task_1", Repo: shop})
	require.NoError(t, err, "made again under its name")
}

func TestReconcileReportsWhatItRemoves(t *testing.T) {
	t.Parallel()
	m := manager(t)
	var envs []env.Record
	for _, name := range []string{"task_stray", "task_gone"} {
		rec, err := m.New(t.Context(), env.Request{Name: name, Repo: shop})
		require.NoError(t, err)
		envs = append(envs, rec)
	}
	require.NoError(t, m.Registry.Delete("task_stray"))
	require.NoError(t, os.RemoveAll(envs[1].Checkouts[0].Path))

	free := 80
	c := collector(m, &free)
	planned, err := c.Reconcile(t.Context(), true)
	require.NoError(t, err)
	reasons := map[string]string{}
	for _, it := range planned {
		reasons[it.Path] = it.Reason
	}
	assert.Equal(t, map[string]string{
		envs[0].Checkouts[0].Path: "a worktree no environment records",
		envs[1].Checkouts[0].Path: "the environment task_gone, its worktree gone",
	}, reasons)
	assert.DirExists(t, envs[0].Checkouts[0].Path, "a dry run removes nothing")
	_, err = m.Registry.Load("task_gone")
	require.NoError(t, err)

	items, _, err := c.Pass(t.Context())
	require.NoError(t, err)
	assert.Subset(t, pathsOf(items), []string{envs[0].Checkouts[0].Path, envs[1].Checkouts[0].Path}, "a pass says what it removed")
	assert.NoDirExists(t, envs[0].Checkouts[0].Path)
	_, err = m.Registry.Load("task_gone")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
}
