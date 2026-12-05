package androidsdk

import (
	"path/filepath"

	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/tool/mise"
	"github.com/hubloo/colony/pkg/kit/config"
)

// Module provides the driver of the Android emulators when the Mac has the Android SDK colony
// doctor --fix installs under the root (adb, the emulator, avdmanager) and machine.yaml wants a
// java to run it on; none otherwise. It only looks for their files: nothing runs until a device is
// leased.
var Module = fx.Module("androidsdk", fx.Provide(func(paths machine.Paths, log zerolog.Logger) device.Emulator {
	return ForRoot(paths, config.Environ(), log)
}))

// PathsOf are where the Android SDK of the root of paths keeps its tools, and the folder of the
// AVDs Colony makes: avdmanager is that of the command-line tools colony doctor --fix installs in
// the SDK (cmdline-tools;latest).
func PathsOf(paths machine.Paths) Paths {
	sdk := paths.AndroidSDK()
	return Paths{SDK: sdk, AVDManager: filepath.Join(sdk, "cmdline-tools", "latest", "bin", "avdmanager"), AVDHome: paths.AVD()}
}

// ForRoot is the driver of the Android emulators of the SDK of the root of paths, run with environ
// on the first java machine.yaml wants (that of the toolchains of the root, else the user's own),
// or nil when the Mac lacks the SDK or machine.yaml wants no java.
func ForRoot(paths machine.Paths, environ []string, log zerolog.Logger) device.Emulator {
	wanted, err := machine.LoadWanted(paths.Wanted(), machine.Observed{})
	if err != nil {
		log.Warn().Err(err).Msg("no Android emulator: machine.yaml does not read")
		return nil
	}
	javaHome, ok := JavaHome(mise.ForRoot(paths).Find, wanted.Install.Toolchains["java"])
	if !ok {
		log.Info().Msg("no Android emulator: machine.yaml wants no java to run the Android SDK on")
		return nil
	}
	em, ok := Detect(environ, PathsOf(paths), javaHome, device.Timeouts{})
	if !ok {
		log.Info().Msg("no Android emulator: the Mac lacks the Android SDK (colony doctor --fix)")
		return nil
	}
	return em
}
