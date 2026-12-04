package sdkmanager_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/doctor"
	"github.com/hubloo/colony/internal/doctor/doctortest"
	"github.com/hubloo/colony/internal/doctor/sdkmanager"
	"github.com/hubloo/colony/internal/machine"
)

// fakeSDKManager writes each call beside the folder of its archive, and makes the folder of each
// package it installs with its package.xml (and its system.img for an image), as the real one
// does; it knows no unknown;package and
// accepts the licenses only when told yes.
const fakeSDKManager = `#!/bin/sh
here="$(cd "$(dirname "$0")/../.." && pwd)"
echo "JAVA_HOME=$JAVA_HOME $*" >> "$here/calls"
pwd -P >> "$here/folders"
root=""
for a in "$@"; do case "$a" in --sdk_root=*) root="${a#--sdk_root=}";; esac; done
installing=""
for a in "$@"; do
  if [ "$installing" = 1 ]; then
    [ "$a" = "unknown;package" ] && { echo "Warning: Failed to find package '$a'"; exit 1; }
    d="$root/$(echo "$a" | tr ';' '/')"; mkdir -p "$d" && touch "$d/package.xml"
    case "$a" in system-images*) touch "$d/system.img";; esac
  fi
  [ "$a" = --install ] && installing=1
done
if [ "$installing" = "" ]; then read answer; [ "$answer" = y ] || exit 3; fi
cat >/dev/null
`

// tools makes the folder of the command-line tools holding the fake sdkmanager, linked from a
// folder of links as the catalog of tools links it, and gives the folder of the SDK and the link.
func tools(t *testing.T) (sdk, link, calls string) {
	t.Helper()
	dir := t.TempDir()
	program := filepath.Join(dir, "android-cmdline-tools", "1", "cmdline-tools", "bin", "sdkmanager")
	require.NoError(t, os.MkdirAll(filepath.Dir(program), 0o750))
	require.NoError(t, os.WriteFile(program, []byte(fakeSDKManager), 0o700)) //nolint:gosec // the program of the test
	link = filepath.Join(dir, "bin", "android-cmdline-tools")
	require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o750))
	require.NoError(t, os.Symlink(program, link))
	return filepath.Join(dir, "android-sdk"), link, filepath.Join(dir, "android-cmdline-tools", "1", "calls")
}

func TestTheContract(t *testing.T) {
	t.Parallel()
	doctortest.RunAndroidSDK(t, func(t *testing.T) doctor.AndroidSDK {
		sdk, link, _ := tools(t)
		return sdkmanager.NewAndroidSDK(sdk, link, []string{"PATH=/usr/bin:/bin"})
	})
}

func TestTheLicensesThenThePackages(t *testing.T) {
	t.Parallel()
	sdk, link, calls := tools(t)

	require.NoError(t, sdkmanager.NewAndroidSDK(sdk, link, []string{"PATH=/usr/bin:/bin"}).
		Install(t.Context(), "/root/tools/mise/installs/java/17.0.2", []string{"platform-tools", doctortest.Image}))

	data, err := os.ReadFile(calls) //nolint:gosec // the file of the test
	require.NoError(t, err)
	assert.Equal(t, "JAVA_HOME=/root/tools/mise/installs/java/17.0.2 --sdk_root="+sdk+" --licenses\n"+
		"JAVA_HOME=/root/tools/mise/installs/java/17.0.2 --sdk_root="+sdk+" --install platform-tools "+doctortest.Image+"\n", string(data),
		"run from where its link leads, on the java given")
}

func TestSDKManagerRunsInTheFolderOfTheSDK(t *testing.T) {
	t.Parallel()
	sdk, link, calls := tools(t)

	require.NoError(t, sdkmanager.NewAndroidSDK(sdk, link, []string{"PATH=/usr/bin:/bin"}).Install(t.Context(), "", []string{"emulator"}))

	data, err := os.ReadFile(filepath.Join(filepath.Dir(calls), "folders")) //nolint:gosec // the file of the test
	require.NoError(t, err)
	resolved, err := filepath.EvalSymlinks(sdk)
	require.NoError(t, err)
	assert.Equal(t, resolved+"\n"+resolved+"\n", string(data), "never in the folder of whoever runs it")
}

func TestOnTheJavaOfThePATH(t *testing.T) {
	t.Parallel()
	sdk, link, calls := tools(t)

	require.NoError(t, sdkmanager.NewAndroidSDK(sdk, link, []string{"PATH=/usr/bin:/bin"}).Install(t.Context(), "", []string{"emulator"}))

	data, err := os.ReadFile(calls) //nolint:gosec // the file of the test
	require.NoError(t, err)
	assert.Contains(t, string(data), "JAVA_HOME= --sdk_root=", "no JAVA_HOME: sdkmanager finds java on the PATH")
}

func TestAnSDKThatCannotBeMade(t *testing.T) {
	t.Parallel()
	_, link, _ := tools(t)
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))

	err := sdkmanager.NewAndroidSDK(filepath.Join(file, "android-sdk"), link, nil).Install(t.Context(), "", []string{"emulator"})

	require.ErrorContains(t, err, "android sdk")
}

func TestWithoutTheCommandLineTools(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	err := sdkmanager.NewAndroidSDK(filepath.Join(dir, "android-sdk"), filepath.Join(dir, "bin", "android-cmdline-tools"), nil).
		Install(t.Context(), "", []string{"emulator"})

	require.ErrorContains(t, err, "colony doctor --fix installs android-cmdline-tools")
}

func TestInstalledReadsOnlyPackages(t *testing.T) {
	t.Parallel()
	sdk := t.TempDir()
	for _, file := range []string{
		"platform-tools/package.xml",
		"build-tools/36.0.0/package.xml",
		"system-images/android-36/google_apis/arm64-v8a/package.xml",
		"system-images/android-36/google_apis/arm64-v8a/system.img",
		"system-images/android-35/default/arm64-v8a/package.xml",
		"system-images/android-36/package.xml",
		"licenses/android-sdk-license",
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(sdk, filepath.Dir(file)), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(sdk, file), nil, 0o600))
	}

	installed, err := sdkmanager.NewAndroidSDK(sdk, "", nil).Installed()

	require.NoError(t, err)
	assert.Equal(t, []string{"build-tools;36.0.0", "platform-tools", doctortest.Image}, installed,
		"an image without its system.img is not installed whole")
	installed, err = sdkmanager.NewAndroidSDK(filepath.Join(sdk, "none"), "", nil).Installed()
	require.NoError(t, err)
	assert.Empty(t, installed)
}

func TestForTheRoot(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	sdk := sdkmanager.ForRoot(paths)
	require.NoError(t, os.MkdirAll(filepath.Join(paths.AndroidSDK(), "platform-tools"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(paths.AndroidSDK(), "platform-tools", "package.xml"), nil, 0o600))

	installed, err := sdk.Installed()
	require.NoError(t, err)
	assert.Equal(t, []string{"platform-tools"}, installed, "the SDK of the root")
	require.ErrorContains(t, sdk.Install(t.Context(), "", []string{"emulator"}), "colony doctor --fix installs android-cmdline-tools")
}
