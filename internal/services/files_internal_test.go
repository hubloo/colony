package services

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAFileIsWrittenWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "ports.json")
	require.NoError(t, writeFile(path, []byte("first"), 0o600))
	require.NoError(t, writeFile(path, []byte("second"), 0o644))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "second", string(data))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())

	taken := filepath.Join(dir, "taken")
	require.NoError(t, os.MkdirAll(filepath.Join(taken, "inside"), 0o750))
	require.Error(t, writeFile(taken, []byte("x"), 0o600), "a folder stands where it goes")
	require.Error(t, writeFile(filepath.Join(dir, "none", "file"), []byte("x"), 0o600), "no folder to write it in")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.ElementsMatch(t, []string{"ports.json", "taken"}, names, "nothing half written left behind")
}

func TestAPathNeverLeavesItsFolder(t *testing.T) {
	t.Parallel()
	folder := filepath.Join(t.TempDir(), "workspaces", "shop")
	path, err := inside(folder, "data", "db")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(folder, "data", "db"), path)
	for _, parts := range [][]string{{"..", "x"}, {"data", "..", "..", "x"}, {".."}, {"."}, {""}} {
		_, err := inside(folder, parts...)
		require.ErrorIs(t, err, ErrInvalidService, parts)
	}
}
