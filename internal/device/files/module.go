package files

import (
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/machine"
)

// Module provides the registry of the devices of the Mac, in the folder of the service
// (colony/devices.json).
var Module = fx.Module("devicefiles", fx.Provide(func(paths machine.Paths) device.Registry {
	return New(paths.Devices())
}))
