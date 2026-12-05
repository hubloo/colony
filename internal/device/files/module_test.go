package files_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/device/files"
	"github.com/hubloo/colony/internal/machine"
)

func TestTheDevicesOfTheServiceAreInItsFolder(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	var registry device.Registry
	fxtest.New(t, fx.Supply(paths), files.Module, fx.Populate(&registry)).RequireStart().RequireStop()

	require.NoError(t, registry.Save(t.Context(), []device.Device{{Name: "colony-ios-1", State: device.StateFree}}))

	assert.FileExists(t, paths.Devices())
}
