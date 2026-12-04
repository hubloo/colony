package tooltest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/tool"
)

// UnknownToolchain is a toolchain no implementation can install: the backend an implementation
// is tested with fails on it, as a real one fails on a toolchain it does not know.
const UnknownToolchain = "unknown-toolchain"

// RunToolchains runs the contract against the Toolchains open returns, each new and empty.
func RunToolchains(t *testing.T, open func(t *testing.T) tool.Toolchains) {
	t.Helper()

	t.Run("has nothing before it installs", func(t *testing.T) {
		toolchains := open(t)

		_, ok := toolchains.Find("node", "24.11.0")
		assert.False(t, ok)
		assert.Empty(t, toolchains.Installed())
	})

	t.Run("installs a version and finds it", func(t *testing.T) {
		toolchains := open(t)

		require.NoError(t, toolchains.Install(t.Context(), "node", "24.11.0"))

		dir, ok := toolchains.Find("node", "24.11.0")
		assert.True(t, ok)
		assert.DirExists(t, dir)
		assert.Equal(t, map[string][]string{"node": {"24.11.0"}}, toolchains.Installed())
		_, ok = toolchains.Find("node", "24.12.0")
		assert.False(t, ok, "another version is not this one")
	})

	t.Run("installs a version once", func(t *testing.T) {
		toolchains := open(t)
		require.NoError(t, toolchains.Install(t.Context(), "go", "1.27.1"))
		first, _ := toolchains.Find("go", "1.27.1")

		require.NoError(t, toolchains.Install(t.Context(), "go", "1.27.1"))

		again, ok := toolchains.Find("go", "1.27.1")
		assert.True(t, ok)
		assert.Equal(t, first, again)
	})

	t.Run("keeps the versions of every toolchain", func(t *testing.T) {
		toolchains := open(t)

		require.NoError(t, toolchains.Install(t.Context(), "node", "24.11.0"))
		require.NoError(t, toolchains.Install(t.Context(), "node", "20.19.5"))
		require.NoError(t, toolchains.Install(t.Context(), "pnpm", "10.33.0"))

		assert.Equal(t, map[string][]string{"node": {"20.19.5", "24.11.0"}, "pnpm": {"10.33.0"}}, toolchains.Installed())
	})

	t.Run("fails on a toolchain it cannot install", func(t *testing.T) {
		toolchains := open(t)

		err := toolchains.Install(t.Context(), UnknownToolchain, "1.0.0")

		require.ErrorIs(t, err, tool.ErrToolchain)
		_, ok := toolchains.Find(UnknownToolchain, "1.0.0")
		assert.False(t, ok)
	})
}
