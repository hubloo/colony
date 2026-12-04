package inprocess_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/gc"
	"github.com/hubloo/colony/internal/git/gittest"
	"github.com/hubloo/colony/internal/inprocess"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/pkg/client"
)

// origin makes a repository on main with a colony.yaml naming the port http.
func origin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gittest.Exec(t, dir, "init", "--quiet", "--initial-branch", "main")
	gittest.Write(t, filepath.Join(dir, colonyfile.FileName), "version: 1\nports: [http]\ncommands: { lint: { run: \"true\", cpu: 1, memory: 1g }, check: [lint] }\n")
	gittest.Exec(t, dir, "add", "-A")
	gittest.Commit(t, dir, "first")
	return dir
}

func TestOpenWiresTheEnvironmentsAndTheCleanup(t *testing.T) {
	t.Parallel()
	root := machine.Paths{Root: filepath.Join(t.TempDir(), "colony-root")}
	c, err := inprocess.Open(root, zerolog.Nop())
	require.NoError(t, err)
	assert.DirExists(t, root.Root, "the root is made")
	assert.Equal(t, root, c.Paths)
	assert.Equal(t, root, c.Envs.Paths)
	require.NotNil(t, c.Envs.Room, "a new environment asks the cleanup for room")
	require.NotNil(t, c.Disk)
	disk, err := c.Disk()
	require.NoError(t, err)
	assert.Positive(t, disk.Total, "the volume of the root is measured")

	c.Disk = func() (machine.Disk, error) { return machine.Disk{Total: 100 << 30, Free: 50 << 30}, nil }
	repo := env.Repo{Owner: "acme", Name: "shop"}
	require.NoError(t, c.Envs.AddRepo(t.Context(), repo, origin(t), ""))
	rec, err := c.Envs.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"http": env.FirstPort}, rec.Ports)
	loaded, err := c.Envs.Registry.Load("task_1")
	require.NoError(t, err, "recorded in the registry of the root")
	assert.Equal(t, env.StateReady, loaded.State)

	c.Disk = func() (machine.Disk, error) { return machine.Disk{Total: 100 << 30, Free: 1 << 30}, nil }
	_, err = c.Envs.New(t.Context(), env.Request{Name: "task_2", Repo: repo})
	require.ErrorIs(t, err, gc.ErrVolumeFull, "the room is the cleanup's")
}

func TestOpenARootThatCannotBeMade(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	_, err := inprocess.Open(machine.Paths{Root: filepath.Join(file, "root")}, zerolog.Nop())
	require.Error(t, err)
}

func TestOpenCopiesOnAVolumeThatDoesNotClone(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes in a folder closed to writes")
	}
	root := t.TempDir()
	require.NoError(t, os.Chmod(root, 0o500))
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	var logs bytes.Buffer
	c, err := inprocess.Open(machine.Paths{Root: root}, zerolog.New(&logs))
	require.NoError(t, err)
	assert.Contains(t, logs.String(), "they are copied, slower", "and says so")
	assert.NotNil(t, c.Envs.Cloner)
}

// The environment is the process's own: these tests set COLONY_ROOT, and run alone.

func TestTheRootOfTheEnvironment(t *testing.T) {
	// Short: the socket of the service lives under the root, whose path a Unix socket bounds.
	root, err := os.MkdirTemp("/tmp", "colony-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("COLONY_ROOT", root)
	c, err := inprocess.Collector(t.Context(), io.Discard)
	require.NoError(t, err)
	assert.Equal(t, root, c.Paths.Root)
	m, err := inprocess.Environments(t.Context(), io.Discard)
	require.NoError(t, err)
	assert.Equal(t, root, m.Paths.Root)
}

func TestARelativeRootIsRefused(t *testing.T) {
	t.Setenv("COLONY_ROOT", "relative/root")
	_, err := inprocess.Collector(t.Context(), io.Discard)
	require.ErrorIs(t, err, client.ErrInvalidRoot)
	_, err = inprocess.Environments(t.Context(), io.Discard)
	require.ErrorIs(t, err, client.ErrInvalidRoot)
}
