package doctor_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/hubloo/colony/internal/doctor"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/tool"
)

// mac is a fake of everything Fix installs into, which writes down what it is asked.
type mac struct {
	tools      map[string]tool.State
	toolchains map[string][]string
	user       map[string]string
	sdk        []string
	failing    map[string]error
	calls      []string
}

func newMac() *mac {
	return &mac{tools: map[string]tool.State{}, toolchains: map[string][]string{}, user: map[string]string{}, failing: map[string]error{}}
}

func (m *mac) fixer() doctor.Fixer {
	return doctor.Fixer{Tools: (*tools)(m), Toolchains: (*toolchains)(m), UserHas: m.userHas, AndroidSDK: (*sdk)(m)}
}

func (m *mac) fail(call string) error { return m.failing[call] }

type tools mac

func (t *tools) State(name string) (tool.State, error) {
	if err := (*mac)(t).fail("state " + name); err != nil {
		return "", err
	}
	if state, ok := t.tools[name]; ok {
		return state, nil
	}
	return tool.Absent, nil
}

func (t *tools) Install(_ context.Context, name string) error {
	t.calls = append(t.calls, "tool "+name)
	if err := (*mac)(t).fail("tool " + name); err != nil {
		return err
	}
	t.tools[name] = tool.Current
	return nil
}

func (t *tools) Installed() ([]string, error) {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(t.tools)) {
		if state := t.tools[name]; state == tool.Current || state == tool.Outdated {
			names = append(names, name)
		}
	}
	return names, (*mac)(t).fail("installed")
}

func (t *tools) Path(name string) string { return "/root/tools/bin/" + name }

type toolchains mac

func (c *toolchains) Find(name, version string) (string, bool) {
	if slices.Contains(c.toolchains[name], version) {
		return "/root/tools/mise/installs/" + name + "/" + version, true
	}
	return "", false
}

func (c *toolchains) Install(_ context.Context, name, version string) error {
	c.calls = append(c.calls, "toolchain "+name+" "+version)
	if err := (*mac)(c).fail("toolchain " + name); err != nil {
		return err
	}
	c.toolchains[name] = append(c.toolchains[name], version)
	return nil
}

func (c *toolchains) Installed() map[string][]string { return c.toolchains }

func (m *mac) userHas(_ context.Context, name, version string) bool {
	return m.user[name] == version
}

type sdk mac

func (s *sdk) Install(_ context.Context, javaHome string, packages []string) error {
	s.calls = append(s.calls, "sdk java="+javaHome+" "+strings.Join(packages, " "))
	if err := (*mac)(s).fail("sdk"); err != nil {
		return err
	}
	s.sdk = append(s.sdk, packages...)
	return nil
}

func (s *sdk) Installed() ([]string, error) {
	return s.sdk, (*mac)(s).fail("sdk installed")
}

func fix(t *testing.T, m *mac, install machine.Install, o machine.Observed) ([]string, []string, error) {
	t.Helper()
	var steps []string
	byHand, err := m.fixer().Fix(t.Context(), machine.Wanted{Install: install}, o, func(s string) { steps = append(steps, s) })
	return steps, byHand, err
}

func TestFixInstallsWhatTheMacWants(t *testing.T) {
	t.Parallel()
	m := newMac()
	m.toolchains["go"] = []string{"1.27.1"}
	install := machine.Install{
		Toolchains:  map[string][]string{"node": {"24.11.0"}, "go": {"1.27.1"}, "xcode": {"26.6"}},
		IOSRuntimes: []string{"iOS 26.1"},
		Tools:       []string{"ast-grep"},
	}

	steps, byHand, err := fix(t, m, install, machine.Observed{})

	require.NoError(t, err)
	assert.Equal(t, []string{"installing ast-grep", "installing axe", "installing mise", "installing simslim", "installing node 24.11.0"}, steps,
		"mise for the toolchains, simslim and AXe for the iOS runtimes; what the Mac has is left")
	assert.Equal(t, []string{
		"Xcode 26.6: install it in /Applications (Xcode-26.6.app), then colony doctor",
		"the runtime iOS 26.1: Xcode → Settings → Components, or xcodebuild -downloadPlatform iOS",
	}, byHand)

	steps, byHand, err = fix(t, m, install, machine.Observed{Xcodes: map[string]string{"26.6": "/Applications/Xcode.app"}, IOSRuntimes: []string{"iOS 26.1"}})
	require.NoError(t, err)
	assert.Empty(t, steps, "installed already: nothing again")
	assert.Empty(t, byHand)
}

func TestFixReusesTheToolchainsOfTheUser(t *testing.T) {
	t.Parallel()
	m := newMac()
	m.user = map[string]string{"node": "24.11.0", "go": "1.26.3"}

	steps, _, err := fix(t, m, machine.Install{Toolchains: map[string][]string{"node": {"24.11.0"}}}, machine.Observed{})
	require.NoError(t, err)
	assert.Empty(t, steps, "the user's node is the one wanted: no mise, nothing installed")

	steps, _, err = fix(t, m, machine.Install{Toolchains: map[string][]string{"node": {"24.11.0"}, "go": {"1.27.1"}}}, machine.Observed{})
	require.NoError(t, err)
	assert.Equal(t, []string{"installing mise", "installing go 1.27.1"}, steps, "mise installs only the version the user lacks")
}

func TestWithoutTheToolchainsOfTheUser(t *testing.T) {
	t.Parallel()
	m := newMac()
	m.user["node"] = "24.11.0"
	fixer := m.fixer()
	fixer.UserHas = nil

	_, err := fixer.Fix(t.Context(), machine.Wanted{Install: machine.Install{Toolchains: map[string][]string{"node": {"24.11.0"}}}}, machine.Observed{}, func(string) {})

	require.NoError(t, err)
	assert.Equal(t, []string{"tool mise", "toolchain node 24.11.0"}, m.calls, "nothing known of the user: the root installs it")
}

func TestFixUpgradesAToolWhosePinChanged(t *testing.T) {
	t.Parallel()
	m := newMac()
	m.tools = map[string]tool.State{"maestro": tool.Outdated, "ast-grep": tool.Broken, "sccache": tool.Current}

	steps, _, err := fix(t, m, machine.Install{Tools: []string{"maestro", "ast-grep", "sccache"}}, machine.Observed{Tools: []string{"maestro", "ast-grep", "sccache"}})

	require.NoError(t, err)
	assert.Equal(t, []string{"repairing ast-grep", "upgrading maestro"}, steps,
		"a tool linked to an older pin or to nothing is not installed, whatever the measure lists")
	assert.Equal(t, []string{"tool ast-grep", "tool maestro"}, m.calls)
}

func TestFixUpgradesTheToolsOfTheRootToTheirPins(t *testing.T) {
	t.Parallel()
	m := newMac()
	m.tools = map[string]tool.State{"mise": tool.Outdated, "sccache": tool.Current}
	m.toolchains["node"] = []string{"24.11.0"}

	steps, _, err := fix(t, m, machine.Install{Toolchains: map[string][]string{"node": {"24.11.0"}}}, machine.Observed{})

	require.NoError(t, err)
	assert.Equal(t, []string{"upgrading mise"}, steps, "the mise of the root follows its pin, even with no toolchain missing")

	m.failing["installed"] = errors.New("tools unreadable")
	_, _, err = fix(t, m, machine.Install{}, machine.Observed{})
	require.ErrorContains(t, err, "tools unreadable")
}

func TestFixWantsSccacheForRust(t *testing.T) {
	t.Parallel()
	m := newMac()
	m.toolchains["rust"] = []string{"1.99.1"}

	steps, _, err := fix(t, m, machine.Install{Toolchains: map[string][]string{"rust": {"1.99.1"}}}, machine.Observed{})

	require.NoError(t, err)
	assert.Equal(t, []string{"installing sccache"}, steps)
}

func TestFixInstallsTheAndroidSDK(t *testing.T) {
	t.Parallel()
	m := newMac()
	m.toolchains["java"] = []string{"17.0.2"}
	image := "system-images;android-36;google_apis;arm64-v8a"
	install := machine.Install{
		Toolchains:      map[string][]string{"java": {"17.0.2"}},
		AndroidImages:   []string{image},
		AndroidPackages: []string{"platforms;android-36", "build-tools;36.0.0"},
	}

	steps, byHand, err := fix(t, m, install, machine.Observed{})

	require.NoError(t, err)
	assert.Empty(t, byHand, "nothing of Android is left to the hand")
	assert.Equal(t, []string{
		"installing android-cmdline-tools",
		"installing the Android SDK, its licenses accepted on your behalf: build-tools;36.0.0, cmdline-tools;latest, emulator, platform-tools, platforms;android-36, " + image,
	}, steps, "adb and the emulator come with the rest")
	assert.Contains(t, m.calls, "sdk java=/root/tools/mise/installs/java/17.0.2 build-tools;36.0.0 cmdline-tools;latest emulator platform-tools platforms;android-36 "+image,
		"on the java of the root")

	steps, _, err = fix(t, m, install, machine.Observed{})
	require.NoError(t, err)
	assert.Empty(t, steps, "the SDK whole: nothing again")
}

func TestTheAndroidSDKOnTheJavaOfTheUser(t *testing.T) {
	t.Parallel()
	m := newMac()
	m.user["java"] = "17.0.2"

	_, _, err := fix(t, m, machine.Install{Toolchains: map[string][]string{"java": {"17.0.2"}}, AndroidPackages: []string{"emulator"}}, machine.Observed{})

	require.NoError(t, err)
	assert.Contains(t, m.calls, "sdk java= cmdline-tools;latest emulator platform-tools", "no JAVA_HOME: the java of the PATH")
}

func TestTheAndroidSDKRunsOnJava(t *testing.T) {
	t.Parallel()
	m := newMac()
	_, _, err := fix(t, m, machine.Install{AndroidImages: []string{"system-images;android-36;google_apis;arm64-v8a"}}, machine.Observed{})
	require.ErrorIs(t, err, doctor.ErrNoJava, "sdkmanager runs on java")

	m = newMac()
	m.failing["toolchain java"] = errors.New("no java for you")
	_, _, err = fix(t, m, machine.Install{Toolchains: map[string][]string{"java": {"17.0.2"}}, AndroidPackages: []string{"emulator"}}, machine.Observed{})
	require.ErrorIs(t, err, doctor.ErrNoJava, "its java failed to install")
	require.ErrorContains(t, err, "no java for you")
	assert.NotContains(t, m.calls, "sdk java= cmdline-tools;latest emulator platform-tools")
}

func TestFixGoesOnAfterAFailure(t *testing.T) {
	t.Parallel()
	m := newMac()
	m.failing["state maestro"] = errors.New("maestro unreadable")
	m.failing["tool ast-grep"] = errors.New("ast-grep unreachable")
	m.failing["toolchain node"] = errors.New("node unreachable")
	m.toolchains["java"] = []string{"17.0.2"}
	m.failing["sdk"] = errors.New("sdk refused")

	_, _, err := fix(t, m, machine.Install{
		Toolchains:      map[string][]string{"node": {"24.11.0"}, "java": {"17.0.2"}},
		Tools:           []string{"ast-grep", "maestro"},
		AndroidPackages: []string{"emulator"},
	}, machine.Observed{})

	for _, want := range []string{"maestro unreadable", "ast-grep unreachable", "node unreachable", "sdk refused"} {
		require.ErrorContains(t, err, want)
	}

	m = newMac()
	m.failing["sdk installed"] = errors.New("sdk unreadable")
	_, _, err = fix(t, m, machine.Install{AndroidPackages: []string{"emulator"}}, machine.Observed{})
	require.ErrorContains(t, err, "sdk unreadable")
}

func TestNewFixInstallsOnTheRootItIsGiven(t *testing.T) {
	t.Parallel()
	m := newMac()
	paths := machine.Paths{Root: t.TempDir()}
	var roots []machine.Paths
	fix := doctor.NewFix(
		func(p machine.Paths) tool.Tools { roots = append(roots, p); return (*tools)(m) },
		func(p machine.Paths) tool.Toolchains { roots = append(roots, p); return (*toolchains)(m) },
		func(p machine.Paths) doctor.AndroidSDK { roots = append(roots, p); return (*sdk)(m) },
	)
	var steps []string

	_, err := fix(t.Context(), paths, machine.Wanted{Install: machine.Install{Toolchains: map[string][]string{"node": {"24.11.0"}, "go": {"1.27.1"}}}},
		machine.Observed{}, user(map[string]string{"node": "24.11.0"}), func(s string) { steps = append(steps, s) })

	require.NoError(t, err)
	assert.Equal(t, []machine.Paths{paths, paths, paths}, roots)
	assert.Equal(t, []string{"installing mise", "installing go 1.27.1"}, steps, "the user's node left as it is")
}

func user(has map[string]string) machine.UserHas {
	return func(_ context.Context, name, version string) bool { return has[name] == version }
}

func TestTwoFixesWaitForEachOther(t *testing.T) {
	t.Parallel()
	m := newMac()
	paths := machine.Paths{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(paths.Tools(), 0o750))
	other, err := os.OpenFile(filepath.Join(paths.Tools(), doctor.LockFile), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	require.NoError(t, unix.Flock(int(other.Fd()), unix.LOCK_EX|unix.LOCK_NB))
	fix := doctor.NewFix(
		func(machine.Paths) tool.Tools { return (*tools)(m) },
		func(machine.Paths) tool.Toolchains { return (*toolchains)(m) },
		func(machine.Paths) doctor.AndroidSDK { return (*sdk)(m) },
	)
	steps := make(chan string, 4)
	done := make(chan error, 1)

	go func() {
		_, err := fix(t.Context(), paths, machine.Wanted{Install: machine.Install{Tools: []string{"ast-grep"}}}, machine.Observed{}, nil,
			func(s string) { steps <- s })
		done <- err
	}()

	assert.Equal(t, "waiting for another colony doctor --fix, which installs into "+paths.Tools(), <-steps,
		"nothing installed while the other holds the tools")
	require.NoError(t, other.Close())
	assert.Equal(t, "installing ast-grep", <-steps)
	require.NoError(t, <-done)
	assert.Equal(t, []string{"tool ast-grep"}, m.calls)
}

func TestAFixThatCannotHoldTheTools(t *testing.T) {
	t.Parallel()
	m := newMac()
	fix := doctor.NewFix(
		func(machine.Paths) tool.Tools { return (*tools)(m) },
		func(machine.Paths) tool.Toolchains { return (*toolchains)(m) },
		func(machine.Paths) doctor.AndroidSDK { return (*sdk)(m) },
	)
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	_, err := fix(t.Context(), machine.Paths{Root: file}, machine.Wanted{}, machine.Observed{}, nil, func(string) {})
	require.ErrorContains(t, err, "lock the tools", "no tools under a file")

	paths := machine.Paths{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(filepath.Join(paths.Tools(), doctor.LockFile), 0o750))
	_, err = fix(t.Context(), paths, machine.Wanted{}, machine.Observed{}, nil, func(string) {})
	require.ErrorContains(t, err, "lock the tools", "a folder in place of the lock")

	paths = machine.Paths{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(paths.Tools(), 0o750))
	other, err := os.OpenFile(filepath.Join(paths.Tools(), doctor.LockFile), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	require.NoError(t, unix.Flock(int(other.Fd()), unix.LOCK_EX|unix.LOCK_NB))
	ctx, cancel := context.WithCancel(t.Context())
	_, err = fix(ctx, paths, machine.Wanted{}, machine.Observed{}, nil, func(string) { cancel() })
	require.ErrorIs(t, err, context.Canceled, "given up while it waits")
}

func TestBehindTheirPins(t *testing.T) {
	t.Parallel()
	m := newMac()
	m.tools = map[string]tool.State{"mise": tool.Outdated, "sccache": tool.Current, "axe": tool.Broken}
	behind := doctor.NewBehind(func(machine.Paths) tool.Tools { return (*tools)(m) })

	names, err := behind(machine.Paths{Root: t.TempDir()})

	require.NoError(t, err)
	assert.Equal(t, []string{"mise"}, names)
	m.failing["state mise"] = errors.New("mise unreadable")
	_, err = behind(machine.Paths{})
	require.ErrorContains(t, err, "mise unreadable")
	m.failing["installed"] = errors.New("tools unreadable")
	_, err = behind(machine.Paths{})
	require.ErrorContains(t, err, "tools unreadable")
}
