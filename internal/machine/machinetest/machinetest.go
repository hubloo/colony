// Package machinetest is the contract every Machine passes: it measures the Mac it runs on.
package machinetest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/machine"
)

// Run checks the Machine newMachine returns for a root, on the Mac the tests run on.
func Run(t *testing.T, newMachine func(t *testing.T, paths machine.Paths) machine.Machine) {
	t.Helper()

	t.Run("it measures the cores, the memory and the disk", func(t *testing.T) {
		t.Parallel()
		paths := machine.Paths{Root: filepath.Join(t.TempDir(), "root")}
		o, err := newMachine(t, paths).Observe(t.Context())

		require.NoError(t, err)
		assert.False(t, o.At.IsZero())
		assert.Positive(t, o.CPU)
		assert.Positive(t, int64(o.Memory))
		assert.Positive(t, int64(o.Disk.Total))
		assert.LessOrEqual(t, o.Disk.Free, o.Disk.Total)
		assert.NotEmpty(t, o.Disk.Filesystem)
		assert.NotNil(t, o.Toolchains)
	})

	t.Run("the disk of a folder not made yet is the one of the nearest folder holding it", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		m := newMachine(t, machine.Paths{Root: dir})

		here, err := m.Disk(dir)
		require.NoError(t, err)
		later, err := m.Disk(filepath.Join(dir, "not", "yet"))
		require.NoError(t, err)

		assert.Equal(t, here.Total, later.Total)
		assert.Equal(t, here.Filesystem, later.Filesystem)
	})

	t.Run("each version of Xcode is an app", func(t *testing.T) {
		t.Parallel()
		m := newMachine(t, machine.Paths{Root: t.TempDir()})

		for version, app := range m.XcodeApps(t.Context()) {
			assert.NotEmpty(t, version)
			assert.True(t, filepath.IsAbs(app), app)
			assert.True(t, strings.HasSuffix(app, ".app"), app)
			_, err := os.Stat(app)
			assert.NoError(t, err, app)
		}
	})
}
