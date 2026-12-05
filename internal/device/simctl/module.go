package simctl

import (
	"path/filepath"

	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/pkg/kit/config"
)

// Module provides the driver of the Apple simulators when the Mac has Xcode's xcrun and the
// simslim colony doctor --fix links in the tools of the root, AXe beside it; none otherwise. It
// only looks for their files: nothing runs until a device is leased.
var Module = fx.Module("simctl", fx.Provide(func(paths machine.Paths, log zerolog.Logger) device.Simulator {
	return ForRoot(paths, config.Environ(), log)
}))

// ForRoot is the driver of the Apple simulators with the simslim and AXe of the tools of the root
// of paths, run with environ, or nil when the Mac lacks xcrun or simslim.
func ForRoot(paths machine.Paths, environ []string, log zerolog.Logger) device.Simulator {
	bin := filepath.Join(paths.Tools(), "bin")
	sim, ok := Detect(environ, filepath.Join(bin, "simslim"), filepath.Join(bin, "axe"), device.Timeouts{})
	if !ok {
		log.Info().Msg("no Apple simulator: the Mac lacks Xcode or simslim (colony doctor --fix)")
		return nil
	}
	return sim
}
