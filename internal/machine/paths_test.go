package machine_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/pkg/client"
)

func TestPathsOfTheRoot(t *testing.T) {
	t.Parallel()
	p := machine.Paths{Root: "/Users/you/.colony"}

	assert.Equal(t, client.Paths{Root: "/Users/you/.colony"}, p.Service())
	assert.Equal(t, "/Users/you/.colony/colony", p.Colony())
	assert.Equal(t, "/Users/you/.colony/tools", p.Tools())
	assert.Equal(t, "/Users/you/.colony/tools/android-sdk", p.AndroidSDK())
	assert.Equal(t, "/Users/you/.colony/colony/machine.yaml", p.Wanted())
	assert.Equal(t, "/Users/you/.colony/colony/machine.state.yaml", p.State())
	assert.Equal(t, "/Users/you/.colony/colony/envs", p.Registry())
	assert.Equal(t, "/Users/you/.colony/colony/results", p.Results())
	assert.Equal(t, "/Users/you/.colony/colony/generated", p.Generated())
	assert.Equal(t, "/Users/you/.colony/colony/devices.json", p.Devices())
	assert.Equal(t, "/Users/you/.colony/colony/avd", p.AVD())
	assert.Equal(t, "/Users/you/.colony/colony/tmp", p.Temp())
	assert.Equal(t, "/Users/you/.colony/cache", p.Cache())
	assert.Equal(t, "/Users/you/.colony/cache-trusted", p.TrustedCache())
	assert.Equal(t, "/Users/you/.colony/workspaces", p.Workspaces())
	assert.Equal(t, "/Users/you/.colony/repos", p.Repos())

	shims, err := p.Shims("cli", "cli", "fix-login")
	require.NoError(t, err)
	assert.Equal(t, "/Users/you/.colony/tools/shims/cli/cli/fix-login", shims)
	workspace, err := p.Workspace("shop")
	require.NoError(t, err)
	assert.Equal(t, "/Users/you/.colony/workspaces/shop", workspace)
}

func TestPathsOfARepository(t *testing.T) {
	t.Parallel()
	r, err := machine.Paths{Root: "/Users/you/.colony"}.Repo("cli", "cli")
	require.NoError(t, err)

	assert.Equal(t, "/Users/you/.colony/repos/cli/cli", r.Root)
	assert.Equal(t, "/Users/you/.colony/repos/cli/cli/git", r.Git())
	assert.Equal(t, "/Users/you/.colony/repos/cli/cli/base", r.Base())
	assert.Equal(t, "/Users/you/.colony/repos/cli/cli/envs", r.Envs())
	assert.Equal(t, "/Users/you/.colony/repos/cli/cli/cache", r.Cache())
	assert.Equal(t, "/Users/you/.colony/repos/cli/cli/cache-trusted", r.TrustedCache())
	assert.Equal(t, "/Users/you/.colony/repos/cli/cli/builds", r.Builds())
	for want, of := range map[string]func(string) (string, error){
		"/Users/you/.colony/repos/cli/cli/envs/fix-login":      r.Env,
		"/Users/you/.colony/repos/cli/cli/artifacts/fix-login": r.Artifacts,
		"/Users/you/.colony/repos/cli/cli/homes/fix-login":     r.Home,
		"/Users/you/.colony/repos/cli/cli/logs/fix-login":      r.Logs,
	} {
		got, err := of("fix-login")
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
}

func TestANameNeverTakesAFolderOutOfItsPlace(t *testing.T) {
	t.Parallel()
	p := machine.Paths{Root: "/Users/you/.colony"}
	r, err := p.Repo("cli", "cli")
	require.NoError(t, err)

	for _, name := range []string{"", ".", "..", "../../../etc", "a/b", "/etc", "a\x00b"} {
		_, err := r.Env(name)
		require.ErrorIs(t, err, machine.ErrInvalidName, "env %q", name)
		_, err = r.Artifacts(name)
		require.ErrorIs(t, err, machine.ErrInvalidName, "artifacts %q", name)
		_, err = r.Home(name)
		require.ErrorIs(t, err, machine.ErrInvalidName, "home %q", name)
		_, err = r.Logs(name)
		require.ErrorIs(t, err, machine.ErrInvalidName, "logs %q", name)
		_, err = p.Workspace(name)
		require.ErrorIs(t, err, machine.ErrInvalidName, "workspace %q", name)
		_, err = p.Repo(name, "cli")
		require.ErrorIs(t, err, machine.ErrInvalidName, "owner %q", name)
		_, err = p.Repo("cli", name)
		require.ErrorIs(t, err, machine.ErrInvalidName, "repository %q", name)
		_, err = p.Shims("cli", "cli", name)
		require.ErrorIs(t, err, machine.ErrInvalidName, "shims %q", name)
	}
	_, err = p.Repo("..", "..")
	require.ErrorIs(t, err, machine.ErrInvalidName)
}

func TestLoadPathsTakesTheRootOfTheEnvironment(t *testing.T) {
	// A short root: the path of the socket under it fits a Unix socket.
	dir, err := os.MkdirTemp("/tmp", "colony-paths-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	root := filepath.Join(dir, "root")
	t.Setenv("COLONY_ROOT", root)

	p, err := machine.LoadPaths()

	require.NoError(t, err)
	assert.Equal(t, root, p.Root)
}

func TestLoadPathsDefaultsToTheColonyFolderOfTheHome(t *testing.T) {
	t.Setenv("HOME", "/Users/you")
	t.Setenv("COLONY_ROOT", "")

	p, err := machine.LoadPaths()

	require.NoError(t, err)
	assert.Equal(t, "/Users/you/.colony", p.Root)
}

func TestLoadPathsRefusesARootTheServiceCannotLiveIn(t *testing.T) {
	for name, root := range map[string]string{
		"relative":                  "colony",
		"with space":                "/Users/you/My Colony",
		"too long for a socket":     "/" + strings.Repeat("a", client.MaxSocketPath),
		"empty, without a home set": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("COLONY_ROOT", root)
			t.Setenv("HOME", "")

			_, err := machine.LoadPaths()

			require.Error(t, err)
		})
	}
}

func TestNewPathsRefusesWhatCheckRootRefuses(t *testing.T) {
	t.Parallel()
	_, err := machine.NewPaths("colony")
	require.ErrorIs(t, err, client.ErrInvalidRoot)

	p, err := machine.NewPaths("/Users/you/.colony")
	require.NoError(t, err)
	assert.Equal(t, "/Users/you/.colony", p.Root)
}
