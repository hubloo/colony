package androidsdk_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/device/androidsdk"
	"github.com/hubloo/colony/internal/machine"
)

func TestTheEmulatorsAreThoseOfTheSDKOfTheRootOnTheJavaItWants(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(paths.Colony(), 0o700))
	p := androidsdk.PathsOf(paths)
	assert.Equal(t, filepath.Join(paths.Root, "tools", "android-sdk", "cmdline-tools", "latest", "bin", "avdmanager"), p.AVDManager)
	assert.Equal(t, paths.AVD(), p.AVDHome)
	var logs strings.Builder
	log := zerolog.New(&logs)

	assert.Nil(t, androidsdk.ForRoot(paths, nil, log), "machine.yaml wants no java")
	assert.Contains(t, logs.String(), "wants no java")

	require.NoError(t, os.WriteFile(paths.Wanted(), []byte("install: { toolchains: { java: [21.0.2] } }\n"), 0o600))
	assert.Nil(t, androidsdk.ForRoot(paths, nil, log), "no SDK yet")
	assert.Contains(t, logs.String(), "colony doctor --fix")
	assert.NoDirExists(t, p.AVDHome)

	for _, tool := range []string{filepath.Join(p.SDK, "platform-tools", "adb"), filepath.Join(p.SDK, "emulator", "emulator"), p.AVDManager} {
		require.NoError(t, os.MkdirAll(filepath.Dir(tool), 0o750))
		require.NoError(t, os.WriteFile(tool, []byte("#!/bin/sh\nexit 1\n"), 0o700)) //nolint:gosec // a program never run
	}
	var em device.Emulator
	fxtest.New(t, fx.Supply(paths, zerolog.Nop()), androidsdk.Module, fx.Populate(&em)).RequireStart().RequireStop()
	assert.NotNil(t, em, "found by its files alone: nothing runs")
	assert.DirExists(t, p.AVDHome)

	require.NoError(t, os.WriteFile(paths.Wanted(), []byte("install: [\n"), 0o600))
	assert.Nil(t, androidsdk.ForRoot(paths, nil, log), "machine.yaml does not read")
	assert.Contains(t, logs.String(), "does not read")
}
