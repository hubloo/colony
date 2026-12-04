// Package toolchaintest is the contract every toolchain.Toolchains passes.
package toolchaintest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/toolchain"
)

// Installed is a Toolchains of a Mac on which the toolchains of installed (name and version) are
// found, and the environment the commands start from.
type Installed func(t *testing.T, installed map[string]string) (toolchain.Toolchains, []string)

// Run runs the contract against the Toolchains newToolchains returns.
func Run(t *testing.T, newToolchains Installed) {
	t.Helper()

	t.Run("nothing pinned changes nothing", func(t *testing.T) {
		tc, environ := newToolchains(t, map[string]string{"node": "24.11.0"})
		found, err := tc.Find(t.Context(), t.TempDir(), nil, environ)
		require.NoError(t, err)
		assert.Equal(t, environ, found.Environ)
		assert.Empty(t, found.Versions)
	})

	t.Run("the versions pinned are found", func(t *testing.T) {
		tc, environ := newToolchains(t, map[string]string{"node": "24.11.0", "go": "1.27.1"})
		found, err := tc.Find(t.Context(), t.TempDir(), map[string]string{"node": "24.11.0", "go": "1.27.1"}, environ)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"node": "24.11.0", "go": "1.27.1"}, found.Versions)
		assert.NotEmpty(t, found.Environ)
	})

	t.Run("another version refuses the commands", func(t *testing.T) {
		tc, environ := newToolchains(t, map[string]string{"node": "24.11.0", "go": "1.26.3"})
		_, err := tc.Find(t.Context(), t.TempDir(), map[string]string{"node": "24.11.0", "go": "1.27.1"}, environ)
		require.ErrorIs(t, err, toolchain.ErrMissingToolchain)
		assert.Contains(t, err.Error(), "go 1.27.1")
		assert.NotContains(t, err.Error(), "node", "the toolchain found is not named")
	})

	t.Run("a toolchain the Mac lacks refuses the commands", func(t *testing.T) {
		tc, environ := newToolchains(t, map[string]string{"node": "24.11.0"})
		_, err := tc.Find(t.Context(), t.TempDir(), map[string]string{"pnpm": "10.33.0"}, environ)
		require.ErrorIs(t, err, toolchain.ErrMissingToolchain)
		assert.Contains(t, err.Error(), "pnpm 10.33.0")
	})
}
