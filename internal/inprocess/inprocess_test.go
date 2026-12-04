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
	return originWith(t, "version: 1\nports: [http]\ncommands: { lint: { run: \"true\", cpu: 1, memory: 1g }, check: [lint] }\n")
}

// originWith makes a repository on main with a colony.yaml of content, none when empty.
func originWith(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	gittest.Exec(t, dir, "init", "--quiet", "--initial-branch", "main")
	if content != "" {
		gittest.Write(t, filepath.Join(dir, colonyfile.FileName), content)
	} else {
		gittest.Write(t, filepath.Join(dir, "README"), "no colony.yaml")
	}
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

	require.NotNil(t, c.Envs.Services, "removing an environment gives back its part of the services")
	require.NoError(t, c.Envs.Remove(t.Context(), "task_1", false), "nothing provisioned: nothing to give back")
}

func TestTheServicesOfAWorkspaceAreThoseOfTheDefaultBranches(t *testing.T) {
	t.Parallel()
	root := machine.Paths{Root: filepath.Join(t.TempDir(), "colony-root")}
	c, err := inprocess.Open(root, zerolog.Nop())
	require.NoError(t, err)
	repo := env.Repo{Owner: "acme", Name: "shop"}
	require.NoError(t, c.Envs.AddRepo(t.Context(), repo, origin(t), "core"))

	files, err := inprocess.MainFiles{Envs: c.Envs}.Files(t.Context(), "core")
	require.NoError(t, err)
	require.Contains(t, files, "acme/shop")
	assert.Equal(t, []string{"http"}, files["acme/shop"].Ports)
	files, err = inprocess.MainFiles{Envs: c.Envs}.Files(t.Context(), "other")
	require.NoError(t, err)
	assert.Empty(t, files, "no repository of another workspace")

	paths, err := env.PathsOf(root, repo)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(paths.Git()))
	_, err = inprocess.MainFiles{Envs: c.Envs}.Files(t.Context(), "core")
	require.Error(t, err, "a git that fails is no file")
}

func TestTheServicesOfADefaultBranchWithProblemsAreRefused(t *testing.T) {
	t.Parallel()
	const gate = "commands: { lint: { run: \"true\", cpu: 1, memory: 1g }, check: [lint] }\n"
	for content, problem := range map[string]string{
		"version: 1\nservices:\n  ../x: { type: nats, image: nats:2.12.1-alpine, memory: 256m }\n" + gate:                                                "services.../x: name must be",
		"version: 1\nservices:\n  search: { type: container, image: getmeili/meilisearch:v1.20.0, port: 7700, memory: 1g, isolation: per-env }\n" + gate: "NOT_YET_SUPPORTED",
		"version: [": "INVALID_COLONY_FILE",
	} {
		root := machine.Paths{Root: filepath.Join(t.TempDir(), "colony-root")}
		c, err := inprocess.Open(root, zerolog.Nop())
		require.NoError(t, err)
		require.NoError(t, c.Envs.AddRepo(t.Context(), env.Repo{Owner: "acme", Name: "shop"}, originWith(t, content), "core"))
		_, err = inprocess.MainFiles{Envs: c.Envs}.Files(t.Context(), "core")
		require.ErrorContains(t, err, problem)
		require.ErrorContains(t, err, "acme/shop", "it says which repository")
	}

	root := machine.Paths{Root: filepath.Join(t.TempDir(), "colony-root")}
	c, err := inprocess.Open(root, zerolog.Nop())
	require.NoError(t, err)
	require.NoError(t, c.Envs.AddRepo(t.Context(), env.Repo{Owner: "acme", Name: "shop"}, originWith(t, ""), "core"))
	files, err := inprocess.MainFiles{Envs: c.Envs}.Files(t.Context(), "core")
	require.NoError(t, err)
	assert.Empty(t, files["acme/shop"].Services, "no colony.yaml on the default branch: no service")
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
