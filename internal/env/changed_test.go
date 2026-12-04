package env_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/env"
)

func TestChanged(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	ctx := t.Context()
	rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	c := rec.Checkouts[0]
	files, err := m.Changed(ctx, c)
	require.NoError(t, err)
	assert.Empty(t, files)

	writeFile(t, filepath.Join(c.Path, "committed.go"), "package x\n")
	commit(t, c.Path, "x")
	writeFile(t, filepath.Join(c.Path, "pnpm-lock.yaml"), "lock: 2\n")
	writeFile(t, filepath.Join(c.Path, "new", "file.md"), "x")
	require.NoError(t, os.Remove(filepath.Join(c.Path, "patches", "a.patch")))
	files, err = m.Changed(ctx, c)
	require.NoError(t, err)
	assert.Equal(t, []string{"committed.go", "new/file.md", "patches/a.patch", "pnpm-lock.yaml"}, files, "the deleted patch is a change")
	assert.Equal(t, []string{"committed.go", "new/file.md", "pnpm-lock.yaml"}, env.Existing(c.Path, files), "what a command can read")

	// main moved on since: what main changed is not the environment's.
	writeFile(t, filepath.Join(src, "other.go"), "package y\n")
	commit(t, src, "main moved")
	require.NoError(t, m.Sync(ctx, repo))
	files, err = m.Changed(ctx, c)
	require.NoError(t, err)
	assert.NotContains(t, files, "other.go")

	c.Base = "refs/remotes/origin/feat/x"
	files, err = m.Changed(ctx, c)
	require.NoError(t, err)
	assert.Contains(t, files, "committed.go")

	for _, prefix := range []string{"merge-base", "diff", "ls-files"} {
		m.Git = failing(prefix)
		_, err = m.Changed(ctx, c)
		require.Error(t, err, prefix)
	}
}

func TestAChangeThatOnlyDeletesIsAChange(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	c := rec.Checkouts[0]
	gitIn(t, c.Path, "rm", "--quiet", "patches/a.patch")
	commit(t, c.Path, "less")
	files, err := m.Changed(ctx, c)
	require.NoError(t, err)
	assert.Equal(t, []string{"patches/a.patch"}, files, "a step of check whose files a change only deletes still runs")
	assert.Empty(t, env.Existing(c.Path, files))
}

func TestAtBase(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := t.Context()
	rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	c := rec.Checkouts[0]
	writeFile(t, filepath.Join(c.Path, "pnpm-lock.yaml"), "lock: 2\n")
	writeFile(t, filepath.Join(c.Path, "new.yaml"), "x: 1\n")
	commit(t, c.Path, "x")

	data, err := m.AtBase(ctx, c, "pnpm-lock.yaml")
	require.NoError(t, err)
	assert.Equal(t, "lock: 1\n", string(data), "the base's, not the worktree's")
	data, err = m.AtBase(ctx, c, "new.yaml")
	require.NoError(t, err)
	assert.Nil(t, data, "the base has none")

	for _, prefix := range []string{"merge-base", "ls-tree", "cat-file"} {
		m.Git = failing(prefix)
		_, err = m.AtBase(ctx, c, "pnpm-lock.yaml")
		require.Error(t, err, prefix)
	}
}
