package env_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/env"
)

func TestAnEnvironmentStartsFromTheLastCommitOfAnother(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	src, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo, Base: "origin/feat/x"})
	require.NoError(t, err)
	dir := src.Checkouts[0].Path
	writeFile(t, filepath.Join(dir, "work.txt"), "committed\n")
	commit(t, dir, "work")
	writeFile(t, filepath.Join(dir, "draft.txt"), "not committed\n")
	last := gitIn(t, dir, "rev-parse", "HEAD")

	rec, err := m.New(t.Context(), env.Request{Name: "task_2", Repo: repo, From: "task_1"})

	require.NoError(t, err)
	c := rec.Checkouts[0]
	assert.Equal(t, "colony/task_2", c.Branch)
	assert.Equal(t, last, c.Start, "the last commit of task_1, which nothing pushed")
	assert.Equal(t, "origin/feat/x", c.Base, "the base of task_1")
	assert.FileExists(t, filepath.Join(c.Path, "work.txt"))
	assert.NoFileExists(t, filepath.Join(c.Path, "draft.txt"), "what task_1 did not commit stays there")
}

func TestAnEnvironmentToStartFromIsChecked(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)

	for _, req := range []env.Request{
		{Name: "task_2", Repo: repo, From: "task_1", Base: "origin/feat/x"},
		{Name: "task_1", Repo: repo, From: "task_1"},
		{Name: "task_2", Repo: env.Repo{Owner: "acme", Name: "web"}, From: "task_1"},
	} {
		_, err := m.New(t.Context(), req)
		require.Error(t, err, req)
	}
	_, err = m.New(t.Context(), env.Request{Name: "task_2", Repo: repo, From: "task_1", Base: "origin/feat/x"})
	require.ErrorIs(t, err, env.ErrInvalidSource)
	_, err = m.New(t.Context(), env.Request{Name: "task_2", Repo: repo, From: "Bad Name"})
	require.ErrorIs(t, err, env.ErrInvalidName)
	_, err = m.New(t.Context(), env.Request{Name: "task_2", Repo: repo, From: "nope"})
	require.ErrorIs(t, err, env.ErrEnvNotFound)

	rec, err := m.Registry.Load("task_1")
	require.NoError(t, err)
	rec.State = env.StateRemoving
	require.NoError(t, m.Registry.Save(rec))
	_, err = m.New(t.Context(), env.Request{Name: "task_2", Repo: repo, From: "task_1"})
	require.ErrorIs(t, err, env.ErrInvalidSource, "one being removed")

	rec.State, rec.Checkouts[0].Repo = env.StateReady, "acme/web"
	require.NoError(t, m.Registry.Save(rec))
	_, err = m.New(t.Context(), env.Request{Name: "task_2", Repo: repo, From: "task_1"})
	require.ErrorIs(t, err, env.ErrInvalidSource, "one of another repository")
	_, err = m.Registry.Load("task_2")
	require.ErrorIs(t, err, env.ErrEnvNotFound, "nothing made")
}
