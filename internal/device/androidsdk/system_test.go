package androidsdk_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/device/androidsdk"
)

// The tools of a fake SDK, each noting the java it runs on: the emulator leaves a mark and runs
// while it is there; adb lists the emulator by its mark, says it booted once it is there, and stops
// it by taking its mark away.
const (
	fakeADB = `#!/bin/sh
printf '%s\n' "$JAVA_HOME" >> "$ANDROID_HOME/java.log"
mark="$ANDROID_AVD_HOME/running"
case "$*" in
  devices) echo "List of devices attached"; [ -f "$mark" ] && printf 'emulator-5554\tdevice\n' ;;
  "-s emulator-5554 emu avd name") [ -f "$mark" ] && { cat "$mark"; echo OK; } ;;
  "-s emulator-5554 emu kill") rm -f "$mark" ;;
  "-s emulator-5554 shell getprop sys.boot_completed") [ -f "$mark" ] && echo 1 ;;
esac
exit 0
`
	fakeEmulator = `#!/bin/sh
printf '%s\n' "$JAVA_HOME" >> "$ANDROID_HOME/java.log"
printf '%s\n' "$2" > "$ANDROID_AVD_HOME/running"
while [ -f "$ANDROID_AVD_HOME/running" ]; do sleep 0.05; done
`
)

// fakeSDK writes an SDK whose tools are scripts, and two javas, under root.
func writeSDK(t *testing.T, root string) androidsdk.Paths {
	t.Helper()
	p := androidsdk.Paths{
		SDK: filepath.Join(root, "android-sdk"), AVDManager: filepath.Join(root, "android-sdk", "cmdline-tools", "latest", "bin", "avdmanager"),
		AVDHome: filepath.Join(root, "colony", "avd"),
	}
	for path, script := range map[string]string{
		filepath.Join(p.SDK, "platform-tools", "adb"): fakeADB,
		filepath.Join(p.SDK, "emulator", "emulator"):  fakeEmulator,
		p.AVDManager: "#!/bin/sh\nexit 0\n",
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(script), 0o700)) //nolint:gosec // a script the test runs
	}
	for _, java := range []string{"17.0.13", "21.0.2"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, "toolchains", "java", java), 0o750))
	}
	return p
}

func TestTheSDKRunsOnTheJavaItWasInstalledWith(t *testing.T) {
	t.Parallel()
	installed := map[string]string{"17.0.13": "/root/tools/mise/installs/java/17.0.13", "21.0.2": "/root/tools/mise/installs/java/21.0.2+13"}
	find := func(name, version string) (string, bool) {
		home, ok := installed[version]
		return home, ok && name == "java"
	}

	home, ok := androidsdk.JavaHome(find, []string{"17.0.13", "21.0.2"})
	assert.True(t, ok)
	assert.Equal(t, "/root/tools/mise/installs/java/17.0.13", home, "the first java the Mac wants, never another one installed")
	home, ok = androidsdk.JavaHome(find, []string{"11.0.25", "21.0.2"})
	assert.True(t, ok)
	assert.Empty(t, home, "the first one not in the root: the user's own, as colony doctor --fix installed the SDK with")
	_, ok = androidsdk.JavaHome(find, nil)
	assert.False(t, ok, "no java wanted")

	p := androidsdk.Paths{SDK: "/sdk", AVDHome: "/avd"}
	assert.Equal(t, []string{"JAVA_HOME=/user/java", "ANDROID_HOME=/sdk", "ANDROID_SDK_ROOT=/sdk", "ANDROID_AVD_HOME=/avd", "ANDROID_EMULATOR_HOME=/avd"},
		androidsdk.Environ([]string{"JAVA_HOME=/user/java"}, p, ""), "the java of the environment of the service when the root has none")
}

func TestEveryToolOfTheSDKRunsWithTheSameEnvironment(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p := writeSDK(t, root)
	java := filepath.Join(root, "toolchains", "java", "17.0.13")

	_, ok := androidsdk.Detect(nil, androidsdk.Paths{SDK: filepath.Join(root, "none"), AVDManager: p.AVDManager, AVDHome: p.AVDHome}, java, device.Timeouts{})
	assert.False(t, ok, "no SDK")
	blocked := filepath.Join(root, "file")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	_, ok = androidsdk.Detect(nil, androidsdk.Paths{SDK: p.SDK, AVDManager: p.AVDManager, AVDHome: filepath.Join(blocked, "avd")}, java, device.Timeouts{})
	assert.False(t, ok, "no folder for its AVDs")

	d, ok := androidsdk.Detect([]string{"PATH=/usr/bin:/bin"}, p, java, device.Timeouts{})
	require.True(t, ok)
	// The emulator stops once its mark goes, whatever the test did.
	t.Cleanup(func() { _ = os.Remove(filepath.Join(p.AVDHome, "running")) })
	ctx := t.Context()
	require.NoError(t, d.Ready(ctx, "colony-android-1", device.Profile{Platform: "android"}))
	serial, err := d.Serial(ctx, "colony-android-1")
	require.NoError(t, err)
	assert.Equal(t, "emulator-5554", serial)
	require.NoError(t, d.Rest(ctx, "colony-android-1"))

	log, err := os.ReadFile(filepath.Join(p.SDK, "java.log"))
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(log)), "\n")
	assert.Greater(t, len(lines), 3, "adb and the emulator both ran")
	for _, line := range lines {
		assert.Equal(t, java, line, "adb and the emulator on the same java")
	}
	data, err := os.ReadFile(filepath.Join(p.AVDHome, "colony-android-1.log"))
	require.NoError(t, err)
	assert.Empty(t, data, "the emulator logs in the folder of the AVDs")

	assert.Equal(t, []string{
		"PATH=/usr/bin:/bin", "ANDROID_HOME=" + p.SDK, "ANDROID_SDK_ROOT=" + p.SDK, "ANDROID_AVD_HOME=" + p.AVDHome,
		"ANDROID_EMULATOR_HOME=" + p.AVDHome, "JAVA_HOME=" + java,
	}, androidsdk.Environ([]string{"PATH=/usr/bin:/bin"}, p, java))
}

func TestAnEmulatorThatCannotStartSaysWhy(t *testing.T) {
	t.Parallel()
	start := androidsdk.RunEmulator(nil)
	_, err := start(filepath.Join(t.TempDir(), "avd", "pixel.log"), filepath.Join(t.TempDir(), "no-emulator"))
	require.ErrorContains(t, err, "start the emulator")

	blocked := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	_, err = start(filepath.Join(blocked, "avd", "pixel.log"), "/bin/true")
	require.ErrorContains(t, err, "the log of the emulator")

	proc, err := start(filepath.Join(t.TempDir(), "pixel.log"), "/bin/sleep", "30")
	require.NoError(t, err)
	require.NoError(t, proc.Kill(), "killed by its process")
	<-proc.Done()
	require.Error(t, proc.Kill(), "gone already")
}
