package autostart_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/autostart"
	"github.com/hubloo/colony/internal/autostart/launchagent"
	"github.com/hubloo/colony/pkg/kit/cli"
)

func run(t *testing.T, open func() (autostart.Autostart, error), args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	program := cli.Program{Name: "colony", Commands: []*cobra.Command{autostart.Command(open)}}
	code := program.Execute(t.Context(), append([]string{"service"}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

// shortRoot returns a root whose socket stays under the length limit of a Unix socket.
func shortRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "col")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func agentIn(home string) func() (autostart.Autostart, error) {
	return func() (autostart.Autostart, error) { return launchagent.New(home), nil }
}

func TestInstallStartsTheServiceOfTheRootWithTheSession(t *testing.T) {
	home, root := t.TempDir(), filepath.Join(shortRoot(t), "root")
	t.Setenv("COLONY_ROOT", root)
	a := launchagent.New(home)

	code, out, errOut := run(t, agentIn(home), "install")

	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "starts with your session from your next login on ("+a.Where()+")")
	installed, err := a.Installed(t.Context())
	require.NoError(t, err)
	assert.True(t, installed)
	plist, err := os.ReadFile(a.Where())
	require.NoError(t, err)
	program, err := os.Executable()
	require.NoError(t, err)
	assert.Contains(t, string(plist), "<string>"+program+"</string>")
	assert.Contains(t, string(plist), "<string>"+filepath.Join(root, "colony", "colony.log")+"</string>")
	info, err := os.Stat(filepath.Join(root, "colony"))
	require.NoError(t, err, "the folder of the log is there for launchd")
	assert.Equal(t, fs.FileMode(0o700), info.Mode().Perm())
}

func TestUninstallStopsStartingTheService(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COLONY_ROOT", shortRoot(t))
	_, _, _ = run(t, agentIn(home), "install")

	code, out, errOut := run(t, agentIn(home), "uninstall")

	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "no longer starts with your session")
	installed, err := launchagent.New(home).Installed(t.Context())
	require.NoError(t, err)
	assert.False(t, installed)
}

func TestUninstallSaysWhenThereIsNothingToRemove(t *testing.T) {
	code, out, _ := run(t, agentIn(t.TempDir()), "uninstall")

	assert.Equal(t, 0, code)
	assert.Contains(t, out, "nothing to remove")
}

func TestInstallRefusesABadConfiguration(t *testing.T) {
	t.Setenv("COLONY_ROOT", "relative")

	code, _, errOut := run(t, agentIn(t.TempDir()), "install")

	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, errOut, "INVALID_ROOT")
}

func TestInstallFailsWhereTheFolderOfTheServiceCannotBeCreated(t *testing.T) {
	file := filepath.Join(shortRoot(t), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	t.Setenv("COLONY_ROOT", file)

	code, _, errOut := run(t, agentIn(t.TempDir()), "install")

	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, errOut, "create the folder of the service")
}

func TestInstallSaysWhatItCannotWrite(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COLONY_ROOT", shortRoot(t))
	require.NoError(t, os.WriteFile(filepath.Join(home, "Library"), nil, 0o600))

	code, _, errOut := run(t, agentIn(home), "install")

	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, errOut, "create "+filepath.Join(home, "Library", "LaunchAgents"))
}

func TestTheCommandsSayWhenTheUserHasNoAutostart(t *testing.T) {
	t.Setenv("COLONY_ROOT", shortRoot(t))
	none := func() (autostart.Autostart, error) { return nil, errors.New("no home") }

	for _, sub := range []string{"install", "uninstall"} {
		code, _, errOut := run(t, none, sub)

		assert.Equal(t, cli.ExitFailed, code, sub)
		assert.Contains(t, errOut, "no home", sub)
	}
}

func TestUninstallSaysWhatItCannotReach(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COLONY_ROOT", shortRoot(t))
	_, _, _ = run(t, agentIn(home), "install")
	dir := filepath.Join(home, "Library", "LaunchAgents")
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	code, _, errOut := run(t, agentIn(home), "uninstall")
	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, errOut, "remove ")

	require.NoError(t, os.Chmod(dir, 0o000))
	code, _, errOut = run(t, agentIn(home), "uninstall")
	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, errOut, "look for ")
}
