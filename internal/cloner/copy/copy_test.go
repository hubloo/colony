package copy_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/cloner"
	"github.com/hubloo/colony/internal/cloner/clonertest"
	copycloner "github.com/hubloo/colony/internal/cloner/copy"
)

func TestTheContract(t *testing.T) {
	t.Parallel()
	clonertest.Run(t, func(*testing.T) cloner.Cloner { return copycloner.New() })
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func TestACancelledCopyLeavesNoDestination(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "src")
	writeFile(t, filepath.Join(src, "a.txt"), "a")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dst := filepath.Join(t.TempDir(), "dst")
	err := copycloner.New().Clone(ctx, src, dst)
	require.ErrorIs(t, err, context.Canceled)
	assert.NoDirExists(t, dst)
}

func TestAnUnreadableFileFailsTheCopyAndLeavesNoDestination(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	src := filepath.Join(t.TempDir(), "src")
	writeFile(t, filepath.Join(src, "a.txt"), "a")
	writeFile(t, filepath.Join(src, "secret.txt"), "b")
	require.NoError(t, os.Chmod(filepath.Join(src, "secret.txt"), 0o000))
	dst := filepath.Join(t.TempDir(), "dst")
	err := copycloner.New().Clone(t.Context(), src, dst)
	require.Error(t, err)
	assert.NoDirExists(t, dst, "half a copy is removed")
}

func TestAnUnreadableFolderFailsTheCopy(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	src := filepath.Join(t.TempDir(), "src")
	writeFile(t, filepath.Join(src, "closed", "a.txt"), "a")
	require.NoError(t, os.Chmod(filepath.Join(src, "closed"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(src, "closed"), 0o700) }) //nolint:gosec // the folder of the test
	dst := filepath.Join(t.TempDir(), "dst")
	require.Error(t, copycloner.New().Clone(t.Context(), src, dst))
	assert.NoDirExists(t, dst)
}

func TestTheParentOfTheDestinationCannotBeMade(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "src")
	writeFile(t, filepath.Join(src, "a.txt"), "a")
	file := filepath.Join(t.TempDir(), "file")
	writeFile(t, file, "x")
	require.Error(t, copycloner.New().Clone(t.Context(), src, filepath.Join(file, "under", "dst")))
	require.Error(t, copycloner.New().Clone(t.Context(), src, filepath.Join(file, "dst")), "a destination that cannot be read")
}

func TestOtherKindsOfFilesAreLeftOut(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "copy-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	src := filepath.Join(dir, "src")
	writeFile(t, filepath.Join(src, "a.txt"), "a")
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "unix", filepath.Join(src, "s.sock"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	dst := filepath.Join(dir, "dst")
	require.NoError(t, copycloner.New().Clone(t.Context(), src, dst))
	assert.FileExists(t, filepath.Join(dst, "a.txt"))
	_, err = os.Lstat(filepath.Join(dst, "s.sock"))
	require.ErrorIs(t, err, os.ErrNotExist, "a socket is no part of an install")
}

func TestADestinationInAFolderClosedToWritesFails(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes every folder")
	}
	src := filepath.Join(t.TempDir(), "src")
	writeFile(t, filepath.Join(src, "a.txt"), "a")
	closed := filepath.Join(t.TempDir(), "closed")
	require.NoError(t, os.Mkdir(closed, 0o500))
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) }) //nolint:gosec // the folder of the test
	require.Error(t, copycloner.New().Clone(t.Context(), src, filepath.Join(closed, "dst")), "a folder")
	require.Error(t, copycloner.New().Clone(t.Context(), filepath.Join(src, "a.txt"), filepath.Join(closed, "a.txt")), "a file")
	require.NoError(t, os.Symlink("a.txt", filepath.Join(src, "link")))
	require.Error(t, copycloner.New().Clone(t.Context(), filepath.Join(src, "link"), filepath.Join(closed, "link")), "a link")
}
