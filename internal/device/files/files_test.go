package files_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/device/devicetest"
	"github.com/hubloo/colony/internal/device/files"
)

func TestTheFilesKeepTheDevicesAsARegistryDoes(t *testing.T) {
	t.Parallel()
	devicetest.RunRegistry(t, func(t *testing.T) device.Registry {
		t.Helper()
		return files.New(filepath.Join(t.TempDir(), "colony", "devices.json"))
	})
}

func TestTheFileOfTheDevicesIsTheOwnersAloneAndWrittenAtOnce(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "colony")
	path := filepath.Join(dir, "devices.json")
	r := files.New(path)
	require.NoError(t, r.Save(t.Context(), []device.Device{{ID: "UDID-1", Name: "colony-ios-1", State: device.StateFree}}))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no file left beside it")
}

func TestAFileOfTheDevicesThatDoesNotReadIsAnError(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "devices.json")
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))
	_, err := files.New(path).Load(t.Context())
	require.ErrorContains(t, err, "devices: "+path)

	require.NoError(t, os.Chmod(path, 0o000))
	_, err = files.New(path).Load(t.Context())
	require.Error(t, err, "a file that cannot be opened")

	blocked := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	require.Error(t, files.New(filepath.Join(blocked, "devices.json")).Save(t.Context(), nil), "a folder that cannot be made")
}
