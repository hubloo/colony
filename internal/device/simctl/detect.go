package simctl

import (
	"os"

	"github.com/hubloo/colony/internal/device"
)

// xcrun is where macOS keeps xcrun, which finds the simctl of the Xcode selected.
const xcrun = "/usr/bin/xcrun"

// Detect is the driver of the simulators when the Mac has Xcode's xcrun and simslim; AXe, which
// drives their screens, is looked for at each call.
func Detect(environ []string, simslim, axe string, timeouts device.Timeouts) (device.Simulator, bool) {
	for _, path := range []string{xcrun, simslim} {
		if _, err := os.Stat(path); err != nil {
			return nil, false
		}
	}
	return New(Config{Exec: device.RunTool(environ), Simslim: simslim, AXe: axe, Timeouts: timeouts}), true
}
