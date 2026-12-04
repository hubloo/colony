package launchagent_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/autostart"
	"github.com/hubloo/colony/internal/autostart/autostarttest"
	"github.com/hubloo/colony/internal/autostart/launchagent"
)

func TestContract(t *testing.T) {
	autostarttest.Run(t, func(t *testing.T) autostart.Autostart { return launchagent.New(t.TempDir()) })
}

// read returns the property list at path as plutil reads it, which launchd reads the same way.
func read(t *testing.T, path string) map[string]any {
	t.Helper()
	lint, err := exec.CommandContext(t.Context(), "/usr/bin/plutil", "-lint", path).CombinedOutput()
	require.NoError(t, err, string(lint))
	out, err := exec.CommandContext(t.Context(), "/usr/bin/plutil", "-convert", "json", "-o", "-", path).Output()
	require.NoError(t, err)
	var plist map[string]any
	require.NoError(t, json.Unmarshal(out, &plist))
	return plist
}

func TestInstallWritesTheJobOfTheService(t *testing.T) {
	home := t.TempDir()
	a := launchagent.New(home)

	require.NoError(t, a.Install(t.Context(), autostarttest.Service))

	path := filepath.Join(home, "Library", "LaunchAgents", "io.github.hubloo.colony.plist")
	assert.Equal(t, path, a.Where())
	assert.Equal(t, map[string]any{
		"Label":                "io.github.hubloo.colony",
		"ProgramArguments":     []any{"/Users/you/go/bin/colony", "serve"},
		"EnvironmentVariables": map[string]any{"COLONY_ROOT": "/Users/you/.colony"},
		"WorkingDirectory":     "/Users/you/.colony",
		"StandardOutPath":      "/Users/you/.colony/colony/colony.log",
		"StandardErrorPath":    "/Users/you/.colony/colony/colony.log",
		"RunAtLoad":            true,
	}, read(t, path))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o644), info.Mode().Perm(), "launchd refuses a job others may write")
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "nothing is left beside the job")
}

func TestInstallEscapesWhatThePathsHold(t *testing.T) {
	home := t.TempDir()
	a := launchagent.New(home)
	service := autostarttest.Service
	service.Program = "/Users/you/bin/<colony>&co"

	require.NoError(t, a.Install(t.Context(), service))

	assert.Equal(t, []any{"/Users/you/bin/<colony>&co", "serve"}, read(t, a.Where())["ProgramArguments"])
}

func TestInstallReplacesAnEarlierJob(t *testing.T) {
	a := launchagent.New(t.TempDir())
	require.NoError(t, a.Install(t.Context(), autostarttest.Service))
	moved := autostarttest.Service
	moved.Root = "/Volumes/Colony"

	require.NoError(t, a.Install(t.Context(), moved))

	assert.Equal(t, map[string]any{"COLONY_ROOT": "/Volumes/Colony"}, read(t, a.Where())["EnvironmentVariables"])
}

func TestInstallFailsWhereTheFolderCannotBeCreated(t *testing.T) {
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, "Library"), nil, 0o600))

	err := launchagent.New(home).Install(t.Context(), autostarttest.Service)

	require.ErrorContains(t, err, "create "+filepath.Join(home, "Library", "LaunchAgents"))
}

func TestInstallFailsWhereTheFolderCannotBeWritten(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "Library", "LaunchAgents")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	err := launchagent.New(home).Install(t.Context(), autostarttest.Service)

	require.ErrorContains(t, err, "write "+filepath.Join(dir, "io.github.hubloo.colony.plist"))
}

func TestInstallFailsWhereTheJobCannotBeReplaced(t *testing.T) {
	a := launchagent.New(t.TempDir())
	require.NoError(t, os.MkdirAll(filepath.Join(a.Where(), "inside"), 0o700))

	err := a.Install(t.Context(), autostarttest.Service)

	require.ErrorContains(t, err, "write "+a.Where())
}

func TestUninstallAndInstalledFailOnWhatTheyCannotReach(t *testing.T) {
	home := t.TempDir()
	a := launchagent.New(home)
	require.NoError(t, a.Install(t.Context(), autostarttest.Service))
	dir := filepath.Dir(a.Where())
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	require.ErrorContains(t, a.Uninstall(t.Context()), "remove "+a.Where())

	require.NoError(t, os.Chmod(dir, 0o000))
	_, err := a.Installed(t.Context())
	require.ErrorContains(t, err, "look for "+a.Where())
}

func TestForUserIsTheHomeOfTheUser(t *testing.T) {
	t.Setenv("HOME", "/Users/you")

	a, err := launchagent.ForUser()

	require.NoError(t, err)
	assert.Equal(t, "/Users/you/Library/LaunchAgents/io.github.hubloo.colony.plist", a.Where())
}

func TestForUserFailsWithoutAHome(t *testing.T) {
	t.Setenv("HOME", "")

	_, err := launchagent.ForUser()

	require.ErrorContains(t, err, "find the home folder")
}
