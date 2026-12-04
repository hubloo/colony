package machine_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/machine"
)

func TestDiskOfTheVolumeOfAFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	disk, err := machine.DiskOf(dir)
	require.NoError(t, err)
	assert.Positive(t, disk.Total)
	assert.LessOrEqual(t, disk.Free, disk.Total)
}

func TestDiskOfARootNotMadeYetMeasuresItsNearestFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	parent, err := machine.DiskOf(dir)
	require.NoError(t, err)
	disk, err := machine.DiskOf(filepath.Join(dir, "not", "made", "yet"))
	require.NoError(t, err)
	assert.Equal(t, parent.Total, disk.Total, "the volume of the folder that exists")
}
