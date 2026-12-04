// Package clonertest is the contract suite of cloner.Cloner: every implementation runs it.
package clonertest

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/cloner"
)

// Run checks that the Cloner newCloner returns clones folders and files as the contract says.
func Run(t *testing.T, newCloner func(t *testing.T) cloner.Cloner) {
	t.Helper()

	t.Run("clones a tree whole, links as links", func(t *testing.T) {
		t.Parallel()
		outside := t.TempDir()
		write(t, filepath.Join(outside, "kept.txt"), "outside", 0o600)
		src := filepath.Join(t.TempDir(), "node_modules")
		write(t, filepath.Join(src, "left-pad", "index.js"), "module.exports = 1\n", 0o600)
		write(t, filepath.Join(src, ".bin", "tool"), "#!/bin/sh\n", 0o755)
		require.NoError(t, os.MkdirAll(filepath.Join(src, "empty"), 0o750))
		require.NoError(t, os.Symlink("../left-pad/index.js", filepath.Join(src, ".bin", "pad")))
		require.NoError(t, os.Symlink(outside, filepath.Join(src, "shared")))

		dst := filepath.Join(t.TempDir(), "envs", "task", "node_modules")
		require.NoError(t, newCloner(t).Clone(t.Context(), src, dst))

		assertFile(t, filepath.Join(dst, "left-pad", "index.js"), "module.exports = 1\n", 0o600)
		assertFile(t, filepath.Join(dst, ".bin", "tool"), "#!/bin/sh\n", 0o755)
		assert.DirExists(t, filepath.Join(dst, "empty"))
		link, err := os.Readlink(filepath.Join(dst, ".bin", "pad"))
		require.NoError(t, err)
		assert.Equal(t, "../left-pad/index.js", link, "a link keeps its target as written")
		link, err = os.Readlink(filepath.Join(dst, "shared"))
		require.NoError(t, err)
		assert.Equal(t, outside, link, "a link to a folder is not followed")
		info, err := os.Lstat(filepath.Join(dst, "shared"))
		require.NoError(t, err)
		assert.NotZero(t, info.Mode()&fs.ModeSymlink)
	})

	t.Run("clones a read-only folder with what it holds", func(t *testing.T) {
		t.Parallel()
		src := filepath.Join(t.TempDir(), "mod")
		write(t, filepath.Join(src, "example.com", "pkg@v1.0.0", "go.mod"), "module example.com/pkg\n", 0o444)
		for _, dir := range []string{filepath.Join(src, "example.com", "pkg@v1.0.0"), filepath.Join(src, "example.com")} {
			require.NoError(t, os.Chmod(dir, 0o555)) //nolint:gosec // read only, as Go leaves its module cache
		}
		t.Cleanup(func() { makeWritable(src) })
		dst := filepath.Join(t.TempDir(), "mod")
		t.Cleanup(func() { makeWritable(dst) })
		require.NoError(t, newCloner(t).Clone(t.Context(), src, dst))
		assertFile(t, filepath.Join(dst, "example.com", "pkg@v1.0.0", "go.mod"), "module example.com/pkg\n", 0o444)
		info, err := os.Stat(filepath.Join(dst, "example.com", "pkg@v1.0.0"))
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o555), info.Mode().Perm(), "as Go leaves its module cache")
	})

	t.Run("refuses a destination that exists and leaves it", func(t *testing.T) {
		t.Parallel()
		src := filepath.Join(t.TempDir(), "src")
		write(t, filepath.Join(src, "a.txt"), "new", 0o600)
		dst := filepath.Join(t.TempDir(), "dst")
		write(t, filepath.Join(dst, "a.txt"), "old", 0o600)
		require.Error(t, newCloner(t).Clone(t.Context(), src, dst))
		assertFile(t, filepath.Join(dst, "a.txt"), "old", 0o600)
	})

	t.Run("refuses a source that does not exist", func(t *testing.T) {
		t.Parallel()
		dst := filepath.Join(t.TempDir(), "dst")
		require.Error(t, newCloner(t).Clone(t.Context(), filepath.Join(t.TempDir(), "none"), dst))
		assert.NoFileExists(t, dst)
		assert.NoDirExists(t, dst)
	})

	t.Run("a clone is independent of its source", func(t *testing.T) {
		t.Parallel()
		src := filepath.Join(t.TempDir(), "src")
		write(t, filepath.Join(src, "a.txt"), "source", 0o600)
		dst := filepath.Join(t.TempDir(), "dst")
		require.NoError(t, newCloner(t).Clone(t.Context(), src, dst))
		write(t, filepath.Join(dst, "a.txt"), "changed", 0o600)
		write(t, filepath.Join(dst, "b.txt"), "added", 0o600)
		assertFile(t, filepath.Join(src, "a.txt"), "source", 0o600)
		assert.NoFileExists(t, filepath.Join(src, "b.txt"))
	})

	t.Run("clones a single file", func(t *testing.T) {
		t.Parallel()
		src := filepath.Join(t.TempDir(), "App")
		write(t, src, "binary", 0o755)
		dst := filepath.Join(t.TempDir(), "deep", "App")
		require.NoError(t, newCloner(t).Clone(t.Context(), src, dst))
		assertFile(t, dst, "binary", 0o755)
	})
}

func write(t *testing.T, path, content string, perm fs.FileMode) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), perm))
	require.NoError(t, os.Chmod(path, perm))
}

func assertFile(t *testing.T, path, content string, perm fs.FileMode) {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // a file of the test
	require.NoError(t, err)
	assert.Equal(t, content, string(data))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, perm, info.Mode().Perm(), path)
}

// makeWritable makes the folders under root writable again, for the test to remove them.
func makeWritable(root string) {
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o750) //nolint:gosec // a folder of a test, removed after it
		}
		return nil
	})
}
