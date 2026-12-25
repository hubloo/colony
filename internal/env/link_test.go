package env_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/env"
)

func TestAnEnvironmentIsLinkedWhereItIsAskedAndTheLinkGoesWithIt(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(t *testing.T, path string){
		"nothing there": func(*testing.T, string) {},
		"an empty folder": func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.Mkdir(path, 0o750))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, _ := newManager(t)
			path := filepath.Join(t.TempDir(), "thread")
			prepare(t, path)

			rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Link: path})

			require.NoError(t, err)
			dir := rec.Checkouts[0].Path
			target, err := os.Readlink(path)
			require.NoError(t, err)
			assert.Equal(t, dir, target)
			assert.Equal(t, path, rec.Link)
			assert.FileExists(t, filepath.Join(path, "colony.yaml"))
			found, err := m.Find(filepath.Join(path, "patches"))
			require.NoError(t, err)
			assert.Equal(t, "task_1", found.Name, "a folder reached through the link is in the environment")

			writeFile(t, filepath.Join(path, "draft.txt"), "work\n")
			require.ErrorIs(t, m.Remove(t.Context(), "task_1", false), env.ErrUncommitted)
			assert.FileExists(t, filepath.Join(path, "draft.txt"), "kept, its link with it")

			require.NoError(t, m.Remove(t.Context(), "task_1", true))
			_, err = os.Lstat(path)
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}

func TestALinkNeverTakesThePlaceOfSomethingElse(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	home := t.TempDir()
	full, file, link, dangling := filepath.Join(home, "full"), filepath.Join(home, "file"), filepath.Join(home, "link"), filepath.Join(home, "dangling")
	writeFile(t, filepath.Join(full, "kept.txt"), "kept\n")
	writeFile(t, file, "kept\n")
	require.NoError(t, os.Symlink(full, link))
	require.NoError(t, os.Symlink(filepath.Join(home, "gone"), dangling))
	inside := filepath.Join(m.Paths.Root, "thread")

	for path, want := range map[string]error{
		full:                                   env.ErrLinkTaken,
		file:                                   env.ErrLinkTaken,
		link:                                   env.ErrLinkTaken,
		dangling:                               env.ErrLinkTaken,
		"thread":                               env.ErrInvalidLink,
		home + "/a/../thread":                  env.ErrInvalidLink,
		filepath.Join(home, "none", "thread"):  env.ErrInvalidLink,
		filepath.Join(file, "thread"):          env.ErrInvalidLink,
		inside:                                 env.ErrInvalidLink,
		filepath.Join(m.Paths.Root, "repos/x"): env.ErrInvalidLink,
	} {
		_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Link: path})
		require.ErrorIs(t, err, want, path)
	}

	_, err := m.Registry.Load("task_1")
	require.ErrorIs(t, err, env.ErrEnvNotFound, "refused before anything is made")
	assert.FileExists(t, filepath.Join(full, "kept.txt"))
	assert.FileExists(t, file)
	target, err := os.Readlink(dangling)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "gone"), target)
}

func TestAnEnvironmentWhosePathIsTakenMeanwhileIsNotMade(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "thread")
	r := &recorder{}
	m := manager(t, r.git())
	require.NoError(t, m.AddRepo(t.Context(), repo, origin(t), ""))
	r.before = func(line string) {
		if len(line) > 12 && line[:12] == "worktree add" {
			writeFile(t, filepath.Join(path, "theirs.txt"), "theirs\n")
		}
	}

	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Link: path})

	require.ErrorIs(t, err, env.ErrLinkTaken)
	assert.FileExists(t, filepath.Join(path, "theirs.txt"))
	_, err = m.Registry.Load("task_1")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
	assert.NoDirExists(t, must(pathsOf(t, m.Paths, repo).Env("task_1")), "taken back")
}

func TestTheLinkOfAnEnvironmentThatFailsToBeMadeIsTakenBack(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	path := filepath.Join(t.TempDir(), "thread")
	m.Registry = unreadyRegistry{m.Registry}

	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Link: path})

	require.Error(t, err)
	_, err = os.Lstat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestRemoveLeavesWhatTookThePlaceOfTheLink(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	path := filepath.Join(t.TempDir(), "thread")
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Link: path})
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	writeFile(t, filepath.Join(path, "theirs.txt"), "theirs\n")

	require.NoError(t, m.Remove(t.Context(), "task_1", false))
	assert.FileExists(t, filepath.Join(path, "theirs.txt"))
}

func TestDropRemovesTheLinkOfAWorktreeGone(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	path := filepath.Join(t.TempDir(), "thread")
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Link: path})
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(rec.Checkouts[0].Path))

	require.NoError(t, m.Drop(t.Context(), "task_1"))
	_, err = os.Lstat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAnEnvironmentTakesUpTheLinkAnotherOfItsNameLeft(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	path := filepath.Join(t.TempDir(), "thread")
	require.NoError(t, os.Symlink(must(pathsOf(t, m.Paths, repo).Env("task_1")), path))

	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Link: path})

	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(path, "colony.yaml"))
}

// unreadyRegistry saves no record that is ready.
type unreadyRegistry struct{ env.Registry }

func (r unreadyRegistry) Save(rec env.Record) error {
	if rec.State == env.StateReady {
		return os.ErrPermission
	}
	return r.Registry.Save(rec)
}
