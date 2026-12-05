package env_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/git/gitcli"
)

func TestRemove(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	paths := pathsOf(t, m.Paths, repo)
	shared := t.TempDir()
	writeFile(t, filepath.Join(shared, "kept"), "shared")
	writeFile(t, filepath.Join(must(paths.Home("task_1")), "expo", "state.json"), "a token")
	require.NoError(t, os.MkdirAll(filepath.Join(must(paths.Home("task_1")), "cargo"), 0o750))
	require.NoError(t, os.Symlink(shared, filepath.Join(must(paths.Home("task_1")), "cargo", "registry")))
	readOnly := filepath.Join(must(paths.Home("task_1")), "go", "mod")
	writeFile(t, filepath.Join(readOnly, "x.go"), "package x")
	require.NoError(t, os.Chmod(readOnly, 0o500))
	writeFile(t, filepath.Join(must(env.ShimsOf(m.Paths, repo, "task_1")), "xcodebuild"), "#!/bin/sh")
	writeFile(t, filepath.Join(must(paths.Logs("task_1")), "check.log"), "ok")

	require.NoError(t, m.Remove(ctx, "task_1", false))
	assert.NoDirExists(t, must(paths.Home("task_1")), "its home, a token in it, goes")
	assert.NoDirExists(t, must(env.ShimsOf(m.Paths, repo, "task_1")))
	assert.FileExists(t, filepath.Join(shared, "kept"), "never what a link points to")
	assert.DirExists(t, must(paths.Logs("task_1")), "its logs stay")
	assert.NoDirExists(t, rec.Checkouts[0].Path)
	assert.NotContains(t, gitIn(t, paths.Git(), "branch", "--list"), "colony/task_1")
	assert.NotContains(t, gitIn(t, paths.Git(), "worktree", "list"), "task_1")
	entries, err := os.ReadDir(env.Trash(m.Paths))
	require.NoError(t, err)
	assert.Empty(t, entries, "gone through the trash, emptied")
	_, err = m.Registry.Load("task_1")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
	require.ErrorIs(t, m.Remove(ctx, "task_1", false), env.ErrEnvNotFound)

	// A worktree already gone by hand: the record still goes.
	rec, err = m.New(ctx, env.Request{Name: "task_2", Repo: repo})
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(rec.Checkouts[0].Path))
	require.NoError(t, m.Remove(ctx, "task_2", false))
	assert.NotContains(t, gitIn(t, paths.Git(), "worktree", "list"), "task_2")
}

func TestRemoveNeverLosesWork(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	ctx := t.Context()
	rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path

	writeFile(t, filepath.Join(dir, "draft.txt"), "work\n")
	require.ErrorIs(t, m.Remove(ctx, "task_1", false), env.ErrUncommitted, "a file not committed")
	assert.DirExists(t, dir)

	commit(t, dir, "work")
	err = m.Remove(ctx, "task_1", false)
	require.ErrorIs(t, err, env.ErrUnpushed, "a commit origin lacks")
	assert.Contains(t, err.Error(), "--discard")
	assert.DirExists(t, dir)
	_, err = m.Registry.Load("task_1")
	require.NoError(t, err, "kept")

	// Pushed to a branch of origin: saved.
	gitIn(t, dir, "push", "--quiet", "origin", "HEAD")
	require.NoError(t, m.Remove(ctx, "task_1", false))
	assert.NoDirExists(t, dir)

	// Merged by rebase into the default branch of origin: the same change under another commit.
	rec, err = m.New(ctx, env.Request{Name: "task_2", Repo: repo})
	require.NoError(t, err)
	dir = rec.Checkouts[0].Path
	writeFile(t, filepath.Join(dir, "feature.txt"), "feature\n")
	commit(t, dir, "feature")
	feature := gitIn(t, dir, "rev-parse", "HEAD")
	writeFile(t, filepath.Join(src, "other.txt"), "other\n")
	commit(t, src, "main moved")
	gitIn(t, src, "fetch", "--quiet", filepath.Join(m.Paths.Root, "repos", "acme", "api", "git"), feature)
	gitIn(t, src, "-c", "user.email=dev@example.com", "-c", "user.name=Dev", "cherry-pick", feature)
	require.NotEqual(t, feature, gitIn(t, src, "rev-parse", "HEAD"), "rebased: another commit")
	require.NoError(t, m.Remove(ctx, "task_2", false), "origin fetched once, the change found in its default branch")
	assert.NoDirExists(t, dir)

	// --discard removes it all the same.
	rec, err = m.New(ctx, env.Request{Name: "task_3", Repo: repo})
	require.NoError(t, err)
	dir = rec.Checkouts[0].Path
	writeFile(t, filepath.Join(dir, "lost.txt"), "lost\n")
	commit(t, dir, "lost")
	writeFile(t, filepath.Join(dir, "draft.txt"), "draft\n")
	require.NoError(t, m.Remove(ctx, "task_3", true))
	assert.NoDirExists(t, dir)
}

func TestRemoveKeepsAnEnvironmentItCannotRead(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	writeFile(t, filepath.Join(dir, ".git"), "gitdir: /nowhere\n")
	require.ErrorIs(t, m.Remove(ctx, "task_1", false), env.ErrUncommitted, "its state cannot be read")
	assert.DirExists(t, dir)

	rec2, err := m.New(ctx, env.Request{Name: "task_2", Repo: repo})
	require.NoError(t, err)
	m.Git = failing("rev-parse --verify --quiet --end-of-options HEAD")
	require.ErrorIs(t, m.Remove(ctx, "task_2", false), env.ErrUncommitted, "where it is cannot be read")
	m.Git = failing("rev-parse --verify --quiet --end-of-options refs/heads/colony/task_2")
	require.ErrorIs(t, m.Remove(ctx, "task_2", false), env.ErrUncommitted, "its branch cannot be read")
	m.Git = failing("rev-list")
	require.ErrorIs(t, m.Remove(ctx, "task_2", false), env.ErrUnpushed, "what origin lacks cannot be read")
	m.Git = gitcli.New()
	assert.DirExists(t, rec2.Checkouts[0].Path)
}

func TestRemoveKeepsCommitsWhenOriginCannotBeFetched(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	writeFile(t, filepath.Join(dir, "work.txt"), "work\n")
	commit(t, dir, "work")
	gitIn(t, pathsOf(t, m.Paths, repo).Git(), "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone"))
	err = m.Remove(ctx, "task_1", false)
	require.ErrorIs(t, err, env.ErrUnpushed)
	assert.Contains(t, err.Error(), "cannot be fetched")
	assert.DirExists(t, dir)
}

func TestRemoveStopsTheRunsAndReleasesWhatTheRecordSaysWasProvisioned(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	_, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	require.NoError(t, m.Provisioned(ctx, "task_1", []env.Provisioned{{Service: "db", Type: "postgres", Name: "t_task_1"}}))
	r := &runs{}
	s := &services{}
	m.Runs, m.Services = r, s
	s.during = func() {
		rec, err := m.Registry.Load("task_1")
		require.NoError(t, err)
		assert.Equal(t, env.StateRemoving, rec.State)
		lockFree(t, m.Registry)
	}

	require.NoError(t, m.Remove(ctx, "task_1", false))
	assert.Equal(t, []string{"task_1"}, r.stopped, "its runs stopped first")
	assert.Equal(t, []string{"task_1"}, r.removed, "its cleanup.on_remove run")
	require.Len(t, s.released, 1)
	assert.Equal(t, env.DefaultWorkspace, s.released[0].workspace)
	assert.Equal(t, []env.Provisioned{{Service: "db", Type: "postgres", Name: "t_task_1"}}, s.released[0].parts,
		"what was given, though its colony.yaml declares no service")
}

func TestRemoveGivesBackTheDevicesOfTheEnvironmentOnceItsRunsStopped(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	r := &runs{}
	d := &devices{}
	m.Runs, m.Devices = r, d
	d.during = func() {
		assert.Equal(t, []string{"task_1"}, r.stopped, "its runs stopped first: none uses a device")
		assert.DirExists(t, rec.Checkouts[0].Path, "before its worktree goes")
	}

	require.NoError(t, m.Remove(ctx, "task_1", false))
	assert.Equal(t, []string{"task_1"}, d.released)

	_, err = m.New(ctx, env.Request{Name: "task_2", Repo: repo})
	require.NoError(t, err)
	m.Devices = &devices{err: errors.New("the simulator does not shut down")}
	require.NoError(t, m.Remove(ctx, "task_2", false), "a device that cannot rest keeps nothing of the environment")
	_, err = m.Registry.Load("task_2")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
}

func TestAnEnvironmentKeptGaveItsDevicesBackBeforeItsWorkWasLookedAt(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	writeFile(t, filepath.Join(rec.Checkouts[0].Path, "work.txt"), "work\n")
	d := &devices{}
	m.Devices = d

	require.ErrorIs(t, m.Remove(ctx, "task_1", false), env.ErrUncommitted)

	assert.Equal(t, []string{"task_1"}, d.released, "the build of the app of a device never changes the worktree as it is looked at")
}

func TestRemoveKeepsAnEnvironmentWhoseServicesOrRunsCannotBeReleased(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	require.NoError(t, m.Provisioned(ctx, "task_1", []env.Provisioned{{Service: "db", Type: "postgres", Name: "t_task_1"}}))

	m.Runs = &runs{err: errors.New("a run does not stop")}
	require.ErrorContains(t, m.Remove(ctx, "task_1", false), "a run does not stop")
	assert.DirExists(t, rec.Checkouts[0].Path)

	m.Runs = nil
	m.Services = &services{err: errors.New("the database cannot be dropped")}
	require.ErrorContains(t, m.Remove(ctx, "task_1", false), "the database cannot be dropped")
	assert.DirExists(t, rec.Checkouts[0].Path)
	kept, err := m.Registry.Load("task_1")
	require.NoError(t, err)
	assert.Equal(t, env.StateReady, kept.State, "ready again, to try again")

	m.Services = &services{}
	require.NoError(t, m.Remove(ctx, "task_1", false))
}

func TestRemoveRefusesAnEnvironmentBeingMade(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	now := time.Now()
	m.Now = func() time.Time { return now }
	require.NoError(t, m.Registry.Save(env.Record{
		Name: "task_1", State: env.StateCreating, Since: now,
		Checkouts: []env.Checkout{{Repo: repo.String(), Path: must(pathsOf(t, m.Paths, repo).Env("task_1")), Branch: "colony/task_1"}},
	}))
	require.ErrorIs(t, m.Remove(t.Context(), "task_1", false), env.ErrEnvBusy)

	now = now.Add(2 * env.Abandoned)
	require.NoError(t, m.Remove(t.Context(), "task_1", false), "left being made by a Colony that stopped")
}

func TestDropKeepsABranchHoldingCommitsOriginLacks(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	g := pathsOf(t, m.Paths, repo).Git()
	for _, name := range []string{"task_1", "task_2"} {
		rec, err := m.New(ctx, env.Request{Name: name, Repo: repo})
		require.NoError(t, err)
		if name == "task_1" {
			writeFile(t, filepath.Join(rec.Checkouts[0].Path, "work.txt"), "work\n")
			commit(t, rec.Checkouts[0].Path, "work")
		}
		require.NoError(t, os.RemoveAll(rec.Checkouts[0].Path))
		require.NoError(t, m.Drop(ctx, name))
		_, err = m.Registry.Load(name)
		require.ErrorIs(t, err, env.ErrEnvNotFound)
	}
	assert.Contains(t, gitIn(t, g, "branch", "--list"), "colony/task_1", "its commit stays reachable")
	assert.NotContains(t, gitIn(t, g, "branch", "--list"), "colony/task_2", "nothing to keep")
	require.ErrorIs(t, m.Drop(ctx, "task_3"), env.ErrEnvNotFound)
}

func TestRemoveFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, _ := newManager(t)
	_, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	for _, prefix := range []string{"worktree unlock", "worktree prune", "branch -D"} {
		m.Git = failing(prefix)
		require.Error(t, m.Remove(ctx, "task_1", true), prefix)
	}
	m.Git = gitcli.New()
	require.NoError(t, m.Remove(ctx, "task_1", true), "removed once git works again")

	require.NoError(t, m.Registry.Save(env.Record{Name: "odd", Checkouts: []env.Checkout{{Repo: "not a repo"}}}))
	require.ErrorIs(t, m.Remove(ctx, "odd", false), env.ErrInvalidRepo)
	require.ErrorIs(t, m.Remove(ctx, "odd", true), env.ErrInvalidRepo)

	require.NoError(t, m.Registry.Save(env.Record{Name: "dep", Checkouts: []env.Checkout{{Repo: repo.String(), Path: filepath.Join(t.TempDir(), "gone"), ReadOnly: true}}}))
	require.NoError(t, m.Remove(ctx, "dep", false), "a dependency holds no work of its own")

	_, err = m.New(ctx, env.Request{Name: "task_2", Repo: repo})
	require.NoError(t, err)
	m.Registry = brokenRegistry{m.Registry}
	require.Error(t, m.Remove(ctx, "task_2", true))
}

func TestEmptyTrash(t *testing.T) {
	t.Parallel()
	m := manager(t, gitcli.New())
	require.NoError(t, env.EmptyTrash(m.Paths), "no trash yet")
	left := filepath.Join(env.Trash(m.Paths), "left", "go", "mod")
	writeFile(t, filepath.Join(left, "go.mod"), "module x")
	require.NoError(t, os.Chmod(left, 0o500))
	require.NoError(t, env.EmptyTrash(m.Paths), "what a removal cut short left, read only folders too")
	entries, err := os.ReadDir(env.Trash(m.Paths))
	require.NoError(t, err)
	assert.Empty(t, entries)

	blocked := filepath.Join(t.TempDir(), "file")
	writeFile(t, filepath.Join(blocked, ".removing"), "x")
	m.Paths.Root = blocked
	require.Error(t, env.EmptyTrash(m.Paths), "a trash that is a file")
}

func TestRemoveSeesTheFilesTheUserConfiguresStatusToHide(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	gitIn(t, pathsOf(t, m.Paths, repo).Git(), "config", "status.showUntrackedFiles", "no")
	writeFile(t, filepath.Join(rec.Checkouts[0].Path, "notes", "draft.txt"), "work\n")
	require.ErrorIs(t, m.Remove(t.Context(), "task_1", false), env.ErrUncommitted)
	assert.FileExists(t, filepath.Join(rec.Checkouts[0].Path, "notes", "draft.txt"))
}

func TestRemoveKeepsAMergeOriginLacks(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	gitIn(t, src, "checkout", "--quiet", "feat/x")
	writeFile(t, filepath.Join(src, "feature.txt"), "feature\n")
	commit(t, src, "feature")
	gitIn(t, src, "checkout", "--quiet", "main")
	require.NoError(t, m.Sync(t.Context(), repo))
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	// Both parents are on origin; the merge, and how it resolves them, is not.
	gitIn(t, dir, "-c", "user.email=dev@example.com", "-c", "user.name=Dev", "merge", "--quiet", "--no-ff", "-m", "merge", "origin/feat/x")
	err = m.Remove(t.Context(), "task_1", false)
	require.ErrorIs(t, err, env.ErrUnpushed, "git cherry never names a merge: it is not saved")
	assert.DirExists(t, dir)
}

func TestRemoveStopsTheRunsAndMarksTheEnvironmentBeforeItLooksAtItsWork(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	writeFile(t, filepath.Join(rec.Checkouts[0].Path, "draft.txt"), "work\n")
	r := &runs{}
	m.Runs = r
	seen := ""
	m.Git = gitcli.NewWith(func(ctx context.Context, dir string, environ []string, args ...string) ([]byte, error) {
		if len(args) > 1 && args[1] == "status" && seen == "" {
			loaded, err := m.Registry.Load("task_1")
			require.NoError(t, err)
			seen = loaded.State
			assert.Equal(t, []string{"task_1"}, r.stopped, "its runs stopped first")
		}
		return gitcli.Run(ctx, dir, environ, args...)
	})
	require.ErrorIs(t, m.Remove(t.Context(), "task_1", false), env.ErrUncommitted)
	assert.Equal(t, env.StateRemoving, seen, "nothing starts in it while its work is looked at")
	kept, err := m.Registry.Load("task_1")
	require.NoError(t, err)
	assert.Equal(t, env.StateReady, kept.State, "kept, ready again")
	assert.Empty(t, r.removed, "no cleanup.on_remove for an environment kept")
}

func TestDropLooksAgainAtTheWorkOfARemovalCutShort(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	writeFile(t, filepath.Join(dir, "draft.txt"), "work\n")
	rec.State, rec.Since = env.StateRemoving, time.Now().Add(-2*env.Abandoned)
	require.NoError(t, m.Registry.Save(rec))

	require.ErrorIs(t, m.Drop(t.Context(), "task_1"), env.ErrUncommitted, "never removed blind")
	assert.FileExists(t, filepath.Join(dir, "draft.txt"))
	kept, err := m.Registry.Load("task_1")
	require.NoError(t, err)
	assert.Equal(t, env.StateReady, kept.State)

	require.NoError(t, os.Remove(filepath.Join(dir, "draft.txt")))
	kept.State, kept.Since = env.StateRemoving, time.Now().Add(-2*env.Abandoned)
	require.NoError(t, m.Registry.Save(kept))
	require.NoError(t, m.Drop(t.Context(), "task_1"), "no work: the removal ends")
	assert.NoDirExists(t, dir)
}
