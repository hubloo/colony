package darwin

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestABrokenLinkIsNoTool(t *testing.T) {
	t.Parallel()
	tools := t.TempDir()
	bin := filepath.Join(tools, "bin")
	program := filepath.Join(tools, "maestro", "2.12.0", "maestro")
	require.NoError(t, os.MkdirAll(filepath.Dir(program), 0o750))
	require.NoError(t, os.WriteFile(program, nil, 0o600))
	require.NoError(t, os.MkdirAll(bin, 0o750))
	require.NoError(t, os.Symlink(program, filepath.Join(bin, "maestro")))
	require.NoError(t, os.Symlink(filepath.Join(tools, "ast-grep", "0.51.0", "ast-grep"), filepath.Join(bin, "ast-grep")))
	require.NoError(t, os.Symlink(program, filepath.Join(bin, "maestro.next")))

	assert.Equal(t, []string{"maestro"}, installedTools(os.DirFS(tools)),
		"a link to nothing is not installed, nor one being swapped in")
}

func TestAnUnfinishedInstallOfMiseIsNoToolchain(t *testing.T) {
	t.Parallel()
	tools := t.TempDir()
	for _, dir := range []string{
		"mise/installs/node/24.11.0/bin",
		"mise/installs/node/22.12.0/bin",
		"mise/installs/node/20.19.5",
		"mise/state/incomplete-installs/node/22.12.0",
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(tools, dir), 0o750))
	}
	require.NoError(t, os.WriteFile(filepath.Join(tools, "mise/state/incomplete-installs/node/22.12.0/incomplete"), nil, 0o600))

	assert.Equal(t, map[string][]string{"node": {"24.11.0"}}, miseInstalls(os.DirFS(tools)),
		"one mise marked unfinished, or an empty folder, is not installed")
}
