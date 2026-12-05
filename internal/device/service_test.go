package device_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/pkg/kit/cli"
)

const withDevices = `version: 1
ports: [metro, http]
metro: { framework: expo, cpu: 1, memory: 1g }
app:
  id: { ios: com.example.app, android: com.example.app }
  scheme: example
  ios: { build: make ios, key: echo k1, output: build/App.app, cpu: 1, memory: 1g }
  android: { build: make android, key: echo k1, output: build/app.apk, cpu: 1, memory: 1g }
devices:
  iphone: { platform: ios, model: iPhone 17, runtime: iOS 26.1, permissions: [location-always], keep: [store], default: true }
  ipad: { platform: ios, model: iPad Pro 13-inch (M4), runtime: iOS 26.1 }
  pixel: { platform: android, image: 'system-images;android-36;google_apis;arm64-v8a', permissions: [camera] }
commands:
  test: { run: "true", cpu: 1, memory: 1g }
  test:e2e: { run: maestro test "$@", devices: [iphone, ipad], args: required, cpu: 1, memory: 1g }
  check: [test]
`

// fakeApps builds the app of a platform into its output in the worktree, noting each build.
type fakeApps struct {
	mu     sync.Mutex
	builds []string
	err    error
	// during, when set, runs in the middle of a build.
	during func()
	// block, when set, holds each build until it is closed or the build is stopped; building is
	// told each build that starts, stopped counts those stopped.
	block    chan struct{}
	building chan struct{}
	stopped  int
}

func (a *fakeApps) Build(ctx context.Context, env device.Environment, f *colonyfile.File, target string, out io.Writer) error {
	a.mu.Lock()
	a.builds = append(a.builds, target)
	during, err, block, building := a.during, a.err, a.block, a.building
	a.mu.Unlock()
	_, _ = io.WriteString(out, "[colony: building "+target+"]\n")
	if building != nil {
		building <- struct{}{}
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			a.mu.Lock()
			a.stopped++
			a.mu.Unlock()
			return context.Cause(ctx)
		}
	}
	if during != nil {
		during()
	}
	if err != nil {
		return err
	}
	t, _ := f.Target(target)
	dir := filepath.Join(env.Worktree, t.Output)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "App"), []byte("app\n"), 0o600)
}

// fakeProcesses notes what it starts for an app.
type fakeProcesses struct {
	mu      sync.Mutex
	started []string
	err     error
}

func (p *fakeProcesses) StartForApp(_ context.Context, env device.Environment, _ *colonyfile.File) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.started = append(p.started, env.Name)
	return p.err
}

type serviceRig struct {
	rig
	devices   device.Devices
	apps      *fakeApps
	processes *fakeProcesses
	env       device.Environment
	file      *colonyfile.File
	logs      *bytes.Buffer
}

func newServiceRig(t *testing.T) serviceRig {
	t.Helper()
	r := newRig(t, device.Settings{})
	f, err := colonyfile.Parse([]byte(withDevices))
	require.NoError(t, err)
	worktree := t.TempDir()
	apps, processes := &fakeApps{}, &fakeProcesses{}
	logs := &bytes.Buffer{}
	devices := device.NewService(device.ServiceConfig{
		Pool: r.pool, Apps: apps, Processes: processes, Private: filepath.Join(t.TempDir(), "private"),
		Log: zerolog.New(logs), Now: r.clock.Now,
	})
	env := device.Environment{
		Name: "env-1", Repo: "acme/app", Worktree: worktree,
		Ports: map[string]int{"metro": 20001, "http": 20000}, Exclude: filepath.Join(t.TempDir(), "git", "info", "exclude"),
	}
	return serviceRig{rig: r, devices: devices, apps: apps, processes: processes, env: env, file: f, logs: logs}
}

func (s serviceRig) do(t *testing.T, req device.Request) (string, error) {
	t.Helper()
	var out strings.Builder
	answer, err := s.devices.Do(t.Context(), s.env, s.file, req, &out)
	return out.String() + answer, err
}

func TestADeviceIsLeasedWithTheAppAndDriven(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	const udid = "UDID-1"

	leased, err := s.do(t, device.Request{Action: device.ActionLease})
	require.NoError(t, err)
	assert.Contains(t, leased, "[colony: leasing iphone: erased, booted]\n[colony: building app-ios]\n")
	assert.Contains(t, leased, "iphone: colony-ios-iphone-17-ios-26-1-store-1 leased in")
	assert.True(t, s.drv.has("ready "+udid+" store"), "the default profile, its services kept")
	assert.True(t, s.drv.has("install "+udid+" app"), "the app built, then installed")
	assert.True(t, s.drv.has("grant "+udid+" com.example.app location-always"))

	opened, err := s.do(t, device.Request{Action: device.ActionOpen})
	require.NoError(t, err)
	assert.Equal(t, "com.example.app opened on iphone\n", opened)
	assert.Equal(t, []string{"env-1"}, s.processes.started, "its metro started first")
	assert.True(t, s.drv.has("open "+udid+" com.example.app http://127.0.0.1:20001"), "the development client launched on its metro")
	assert.False(t, s.drv.has("forward"), "a simulator reaches the Mac without forwarding")

	shot, err := s.do(t, device.Request{Action: device.ActionShot, Name: "iphone"})
	require.NoError(t, err)
	path := strings.TrimSpace(shot)
	assert.True(t, strings.HasPrefix(path, filepath.Join(s.env.Worktree, ".colony", "shots", "iphone-")), path)
	assert.FileExists(t, path)
	exclude, err := os.ReadFile(s.env.Exclude)
	require.NoError(t, err)
	assert.Equal(t, "/.colony/\n", string(exclude), "git ignores what Colony writes in the worktree")

	logs, err := s.do(t, device.Request{Action: device.ActionLogs, Name: "iphone", Args: []string{"2"}})
	require.NoError(t, err)
	assert.Equal(t, "com.example.app log\ncom.example.app log\n", logs)
	located, err := s.do(t, device.Request{Action: device.ActionLocation, Name: "iphone", Args: []string{"45.76", "4.83"}})
	require.NoError(t, err)
	assert.Equal(t, "iphone is at 45.76, 4.83\n", located)
	_, err = s.do(t, device.Request{Action: device.ActionLocation, Name: "iphone", Args: []string{"200", "x"}})
	require.ErrorIs(t, err, device.ErrInvalidRequest)
	assert.Equal(t, cli.ExitRefused, device.ExitCode(err))

	ls, err := s.do(t, device.Request{Action: device.ActionList})
	require.NoError(t, err)
	assert.Contains(t, ls, "iphone: colony-ios-iphone-17-ios-26-1-store-1 (UDID-1, pool ios-iphone-17-ios-26-1-store)")

	reinstalled, err := s.do(t, device.Request{Action: device.ActionReinstall})
	require.NoError(t, err)
	assert.Contains(t, reinstalled, "iphone: app installed again")
	assert.Equal(t, 2, s.drv.count("install "+udid))

	_, err = s.do(t, device.Request{Action: device.ActionShot, Name: "ipad"})
	require.ErrorIs(t, err, device.ErrNotLeased)
	assert.Equal(t, cli.ExitRefused, device.ExitCode(err))
	_, err = s.do(t, device.Request{Action: device.ActionLease, Name: "watch"})
	require.ErrorIs(t, err, device.ErrUnknownProfile)
	assert.Contains(t, err.Error(), "this repository has ipad, iphone, pixel")
	_, err = s.do(t, device.Request{Action: "reboot"})
	require.ErrorIs(t, err, device.ErrInvalidRequest)

	released, err := s.do(t, device.Request{Action: device.ActionRelease})
	require.NoError(t, err)
	assert.Equal(t, "released iphone\n", released)
	assert.True(t, s.drv.has("rest "+udid))
	nothing, err := s.do(t, device.Request{Action: device.ActionRelease})
	require.NoError(t, err)
	assert.Equal(t, "nothing to release\n", nothing)

	// The environment going gives back what it holds.
	_, err = s.do(t, device.Request{Action: device.ActionLease, Name: "ipad"})
	require.NoError(t, err)
	require.NoError(t, s.devices.Release(t.Context(), "env-1"))
	_, err = s.pool.Leased(t.Context(), "env-1", "ipad")
	require.ErrorIs(t, err, device.ErrNotLeased)
	ls, err = s.do(t, device.Request{Action: device.ActionList})
	require.NoError(t, err)
	assert.Contains(t, ls, "free: colony-ios-ipad-pro-13-inch-m4-ios-26-1-1 (pool ios-ipad-pro-13-inch-m4-ios-26-1)")
}

func TestTheScreenOfADeviceIsReadAndDrivenAsAPersonWould(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.drv.screen = alert[1:]
	_, err := s.do(t, device.Request{Action: device.ActionLease})
	require.NoError(t, err)
	const udid = "UDID-1"

	ui, err := s.do(t, device.Request{Action: device.ActionUI})
	require.NoError(t, err)
	assert.Equal(t, `Button "Maintenance" id=maintenance-tab at 140,800
TextField "Email" id=login-email-input value="rider@example.test" at 195,222
Sheet "Allow “Maps” to use your location?" at 195,428
Button "Allow Once" at 195,459
Button "Don’t Allow" at 195,571
`, ui)

	tapped, err := s.do(t, device.Request{Action: device.ActionTap, Args: []string{"Don't", "Allow"}})
	require.NoError(t, err)
	assert.Equal(t, "tapped Button \"Don’t Allow\" at 195,571\n", tapped, "the alert answered by its button, as a person writes it")
	assert.True(t, s.drv.has("tap "+udid+" 195,571"))
	_, err = s.do(t, device.Request{Action: device.ActionTap, Name: "iphone", Args: []string{"maintenance-tab"}})
	require.NoError(t, err)
	assert.True(t, s.drv.has("tap "+udid+" 140,800"), "by its testID")
	_, err = s.do(t, device.Request{Action: device.ActionTap, Args: []string{"20,30"}})
	require.NoError(t, err)
	assert.True(t, s.drv.has("tap "+udid+" 20,30"), "a point")

	_, err = s.do(t, device.Request{Action: device.ActionTap, Args: []string{"allow"}})
	require.ErrorIs(t, err, device.ErrAmbiguous)
	assert.Equal(t, cli.ExitRefused, device.ExitCode(err))
	_, err = s.do(t, device.Request{Action: device.ActionTap, Args: []string{"Settings"}})
	require.ErrorIs(t, err, device.ErrNoElement)

	_, err = s.do(t, device.Request{Action: device.ActionType, Args: []string{"rider@example.test"}})
	require.NoError(t, err)
	assert.True(t, s.drv.has("type "+udid+" rider@example.test"))
	_, err = s.do(t, device.Request{Action: device.ActionSwipe, Args: []string{"up"}})
	require.NoError(t, err)
	assert.True(t, s.drv.has("swipe "+udid+" up"))
	_, err = s.do(t, device.Request{Action: device.ActionPress, Args: []string{"back"}})
	require.NoError(t, err)
	assert.True(t, s.drv.has("press "+udid+" back"))
	for _, bad := range []device.Request{
		{Action: device.ActionSwipe, Args: []string{"sideways"}},
		{Action: device.ActionPress, Args: []string{"power"}},
		{Action: device.ActionType},
	} {
		_, err = s.do(t, bad)
		require.ErrorIs(t, err, device.ErrInvalidRequest, bad.Action)
	}

	s.drv.screen = nil
	ui, err = s.do(t, device.Request{Action: device.ActionUI})
	require.NoError(t, err)
	assert.Contains(t, ui, "nothing on the screen tells what it is yet")

	_, err = s.do(t, device.Request{Action: device.ActionUI, Name: "ipad"})
	require.ErrorIs(t, err, device.ErrNotLeased)
}

func TestAShotNeverGoesThroughALinkOfTheWorktree(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	_, err := s.do(t, device.Request{Action: device.ActionLease})
	require.NoError(t, err)
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(s.env.Worktree, ".colony")))
	_, err = s.do(t, device.Request{Action: device.ActionShot, Name: "iphone"})
	require.Error(t, err)
	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing written outside the worktree")
}

func TestAnEmulatorReachesThePortsAndMocksOfItsEnvironment(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.env.Mocks = 19990
	_, err := s.do(t, device.Request{Action: device.ActionLease, Name: "pixel"})
	require.NoError(t, err)
	assert.True(t, s.drv.has("grant UDID-1 com.example.app camera"))
	_, err = s.do(t, device.Request{Action: device.ActionOpen, Name: "pixel"})
	require.NoError(t, err)
	assert.True(t, s.drv.has("forward UDID-1 19990,20000,20001"), "its ports and its mocks")
	assert.True(t, s.drv.has("open UDID-1 com.example.app example://expo-development-client/?url=http%3A%2F%2F127.0.0.1%3A20001"),
		"the development client opens its metro by its deep link")
}

func TestAnAppOpensWithoutMetroWhenItHasNone(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.file.Metro = nil
	devices := device.NewService(device.ServiceConfig{Pool: s.pool, Apps: s.apps, Private: t.TempDir()})
	_, err := devices.Do(t.Context(), s.env, s.file, device.Request{Action: device.ActionLease}, io.Discard)
	require.NoError(t, err)
	_, err = devices.Do(t.Context(), s.env, s.file, device.Request{Action: device.ActionOpen}, io.Discard)
	require.NoError(t, err)
	assert.True(t, s.drv.has("open UDID-1 com.example.app "), "launched alone")

	s.file.Metro = &colonyfile.Metro{Framework: "expo"}
	_, err = devices.Do(t.Context(), s.env, s.file, device.Request{Action: device.ActionOpen}, io.Discard)
	require.ErrorIs(t, err, device.ErrNoProcesses, "an app on its metro needs the processes of the service")
	assert.Equal(t, cli.ExitMachine, device.ExitCode(err))
}

func TestADeviceStaysLeasedThroughTheBuildOfItsApp(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	// The build outlasts the idle bound of a lease, and the idle leases are given back meanwhile.
	s.apps.during = func() {
		s.clock.Add(time.Hour)
		assert.Empty(t, s.pool.ReturnIdle(context.Background(), device.IdleLease), "never given back under its build")
	}
	_, err := s.do(t, device.Request{Action: device.ActionLease})
	require.NoError(t, err)
	assert.True(t, s.drv.has("install UDID-1 app"))
	assert.False(t, s.drv.has("rest"))
}

func TestAnInstallChecksTheDeviceIsStillItsLease(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	other := s.env
	other.Name = "env-2"
	// Meanwhile the device goes back, and another environment leases it.
	s.apps.during = func() {
		s.apps.during = nil
		_, err := s.pool.Release(context.Background(), "env-1", "iphone")
		require.NoError(t, err)
		_, err = s.devices.Do(context.Background(), other, s.file, device.Request{Action: device.ActionLease}, io.Discard)
		require.NoError(t, err)
	}
	_, err := s.do(t, device.Request{Action: device.ActionLease})
	require.ErrorIs(t, err, device.ErrNotLeased)
	assert.Equal(t, 1, s.drv.count("install UDID-1"), "the app installed once, for the lease that holds it")
	d, err := s.pool.Leased(t.Context(), "env-2", "iphone")
	require.NoError(t, err, "the lease of the other untouched")
	assert.Equal(t, "UDID-1", d.ID)
}

func TestALeaseWhoseAppFailsGoesBack(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.apps.err = errors.New("BUILD_FAILED")
	_, err := s.do(t, device.Request{Action: device.ActionLease})
	require.ErrorContains(t, err, "build app-ios: BUILD_FAILED")
	assert.True(t, s.drv.has("rest UDID-1"), "the device given back")
	_, err = s.pool.Leased(t.Context(), "env-1", "iphone")
	require.ErrorIs(t, err, device.ErrNotLeased)
}

func TestAnE2ERunsOnTheDeviceOfItsProfile(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	e2e := s.file.Commands["test:e2e"]
	run := func(on string, failing bool) (string, []string, error) {
		var out strings.Builder
		var environ []string
		err := device.OnDevice(t.Context(), s.devices, s.env, s.file, &out, "test:e2e", e2e, on, func(env []string) (bool, error) {
			environ = env
			return failing, nil
		})
		return out.String(), environ, err
	}

	_, environ, err := run("", false)
	require.NoError(t, err)
	assert.Equal(t, []string{"COLONY_DEVICE=serial-of-UDID-1", "COLONY_DEVICE_PROFILE=iphone", "COLONY_DEVICE_PLATFORM=ios"}, environ,
		"its first profile, named as its tools name it")
	assert.True(t, s.drv.has("install UDID-1 app"))
	assert.True(t, s.drv.has("open UDID-1 com.example.app http://127.0.0.1:20001"))
	assert.True(t, s.drv.has("rest UDID-1"), "leased for the run alone: back after it")

	// A device the agent holds stays its own after the run.
	_, err = s.do(t, device.Request{Action: device.ActionLease, Name: "ipad"})
	require.NoError(t, err)
	out, _, err := run("ipad", true)
	require.NoError(t, err)
	assert.Contains(t, out, "[colony: the device when it failed: "+filepath.Join(s.env.Worktree, ".colony", "e2e", "ipad"))
	kept, err := os.ReadDir(filepath.Join(s.env.Worktree, ".colony", "e2e", "ipad"))
	require.NoError(t, err)
	assert.Len(t, kept, 2, "a screenshot and the logs")
	_, err = s.pool.Leased(t.Context(), "env-1", "ipad")
	require.NoError(t, err)

	_, _, err = run("pixel", false)
	require.ErrorIs(t, err, device.ErrInvalidRequest)
	assert.Contains(t, err.Error(), "runs on iphone, ipad, not pixel")
	err = device.OnDevice(t.Context(), nil, s.env, s.file, io.Discard, "test:e2e", e2e, "", nil)
	require.ErrorIs(t, err, device.ErrNoDevices)
	err = device.OnDevice(t.Context(), s.devices, s.env, s.file, io.Discard, "test", s.file.Commands["test"], "", nil)
	require.ErrorIs(t, err, device.ErrInvalidRequest)

	s.apps.err = errors.New("BUILD_FAILED")
	_, _, err = run("iphone", false)
	require.ErrorContains(t, err, "test:e2e on iphone: build app-ios: BUILD_FAILED")
	_, err = s.pool.Leased(t.Context(), "env-1", "iphone")
	require.ErrorIs(t, err, device.ErrNotLeased, "the device leased for the run went back")
}

func TestTheServiceStartsWithItsDevicesAtRestAndGivesBackTheIdleOnes(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	_, err := s.do(t, device.Request{Action: device.ActionLease})
	require.NoError(t, err)
	require.NoError(t, s.devices.Reconcile(t.Context()))
	assert.Contains(t, s.logs.String(), `"device":"colony-ios-iphone-17-ios-26-1-store-1"`)
	assert.Contains(t, s.logs.String(), "put at rest")

	_, err = s.do(t, device.Request{Action: device.ActionLease})
	require.NoError(t, err)
	s.clock.Add(time.Hour)
	logs := &syncWriter{lines: make(chan string, 4)}
	devices := device.NewService(device.ServiceConfig{Pool: s.pool, Apps: s.apps, Log: zerolog.New(logs)})
	ctx, cancel := context.WithCancel(t.Context())
	watching := make(chan struct{})
	go func() {
		devices.Watch(ctx, time.Millisecond)
		close(watching)
	}()
	select {
	case line := <-logs.lines:
		assert.Contains(t, line, `"device":"env-1/iphone"`)
		assert.Contains(t, line, "given back, unused")
	case <-time.After(10 * time.Second):
		t.Fatal("the idle device was never given back")
	}
	cancel()
	within(t, watching, "the end of the watch")
}

// syncWriter hands each line it is written to a channel.
type syncWriter struct{ lines chan string }

func (w *syncWriter) Write(p []byte) (int, error) {
	w.lines <- string(p)
	return len(p), nil
}

func TestTheExitCodesOfTheDevices(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]int{
		nil:                      0,
		device.ErrWaitedTooLong:  cli.ExitGaveUp,
		device.ErrNoControl:      cli.ExitMachine,
		device.ErrNoPlatform:     cli.ExitMachine,
		device.ErrInvalidValue:   cli.ExitRefused,
		errors.New("exit 1"):     cli.ExitFailed,
		device.ErrUnknownProfile: cli.ExitRefused,
	} {
		assert.Equal(t, want, device.ExitCode(err), "%v", err)
	}
}

func TestTheProfileARequestNames(t *testing.T) {
	t.Parallel()
	f, err := colonyfile.Parse([]byte(withDevices))
	require.NoError(t, err)
	for name, want := range map[string]string{"": "iphone", "ipad": "ipad"} {
		got, err := device.ProfileName(f, name)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	iphone := f.Devices["iphone"]
	iphone.Default = false
	f.Devices["iphone"] = iphone
	_, err = device.ProfileName(f, "")
	require.ErrorIs(t, err, device.ErrUnknownProfile)
	assert.Contains(t, err.Error(), "name one of ipad, iphone, pixel")

	pixel := f.Devices["pixel"]
	pixel.Default = true
	f.Devices["pixel"] = pixel
	got, err := device.ProfileName(f, "")
	require.NoError(t, err)
	assert.Equal(t, "pixel", got, "the default of android when ios has none")

	got, err = device.ProfileName(&colonyfile.File{Devices: map[string]colonyfile.Device{"phone": {}}}, "")
	require.NoError(t, err)
	assert.Equal(t, "phone", got, "the only one")
	_, err = device.ProfileName(&colonyfile.File{}, "")
	require.ErrorIs(t, err, device.ErrUnknownProfile)
	assert.Contains(t, err.Error(), "declares no devices")
}

func TestTheDevicesOfTheMacAsAnEnvironmentSeesThem(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	empty, err := s.do(t, device.Request{Action: device.ActionList})
	require.NoError(t, err)
	assert.Equal(t, "no device on this Mac yet: colony device lease makes one\n", empty)

	other := s.env
	other.Name = "env-2"
	_, err = s.devices.Do(t.Context(), other, s.file, device.Request{Action: device.ActionLease}, io.Discard)
	require.NoError(t, err)
	require.NoError(t, s.registry.Save(t.Context(), append(s.list(t), device.Device{
		ID: "UDID-9", Name: "colony-ios-x-1", Platform: "ios", Pool: "ios-x", State: device.StatePreparing, Env: "env-1", As: "ipad",
	})))
	ls, err := s.do(t, device.Request{Action: device.ActionList})
	require.NoError(t, err)
	assert.Equal(t, "leased by another environment: colony-ios-iphone-17-ios-26-1-store-1 (pool ios-iphone-17-ios-26-1-store)\n"+
		"ipad: colony-ios-x-1 (pool ios-x), preparing\n", ls)
}

func TestWhatADeviceCannotDoIsSaid(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.file.App = nil
	_, err := s.do(t, device.Request{Action: device.ActionLease})
	require.NoError(t, err, "no app to install")
	assert.Empty(t, s.apps.builds)

	s.drv.fail("shot", "location")
	_, err = s.do(t, device.Request{Action: device.ActionShot})
	require.ErrorContains(t, err, "failed: shot")
	_, err = s.do(t, device.Request{Action: device.ActionLocation, Name: "iphone", Args: []string{"1", "2"}})
	require.ErrorContains(t, err, "failed: location")
	_, err = s.do(t, device.Request{Action: device.ActionLocation, Name: "iphone", Args: []string{"1"}})
	require.ErrorIs(t, err, device.ErrInvalidRequest)
	s.drv.fail()

	blocked := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	env := s.env
	env.Exclude = filepath.Join(blocked, "info", "exclude")
	_, err = s.devices.Do(t.Context(), env, s.file, device.Request{Action: device.ActionShot}, io.Discard)
	require.ErrorContains(t, err, "exclude", "the clone cannot be told to ignore the shots")
	env = s.env
	env.Worktree = filepath.Join(t.TempDir(), "gone")
	_, err = s.devices.Do(t.Context(), env, s.file, device.Request{Action: device.ActionShot}, io.Discard)
	require.ErrorContains(t, err, ".colony/shots", "no worktree")

	require.NoError(t, os.WriteFile(s.env.Exclude, []byte("/node_modules/"), 0o600))
	_, err = s.do(t, device.Request{Action: device.ActionShot})
	require.NoError(t, err)
	_, err = s.do(t, device.Request{Action: device.ActionShot})
	require.NoError(t, err)
	exclude, err := os.ReadFile(s.env.Exclude)
	require.NoError(t, err)
	assert.Equal(t, "/node_modules/\n/.colony/\n", string(exclude), "added once, after what was there")

	s.processes.err = errors.New("METRO_NEVER_READY")
	_, err = s.do(t, device.Request{Action: device.ActionOpen})
	require.ErrorContains(t, err, "METRO_NEVER_READY")
}

func TestARunOnADeviceThatCannotOpenItsAppGivesItBack(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.processes.err = errors.New("METRO_NEVER_READY")
	_, _, err := s.devices.LeaseForRun(t.Context(), s.env, s.file, io.Discard, "iphone")
	require.ErrorContains(t, err, "METRO_NEVER_READY")
	assert.True(t, s.drv.has("rest UDID-1"), "leased for the run, back at once")

	pool := device.NewPool(device.PoolConfig{Registry: s.registry, Simulator: simulator{s.drv}, Queue: s.queue})
	devices := device.NewService(device.ServiceConfig{Pool: pool, Apps: s.apps, Processes: s.processes})
	_, _, err = devices.LeaseForRun(t.Context(), s.env, s.file, io.Discard, "pixel")
	require.ErrorIs(t, err, device.ErrNoPlatform, "this Mac runs no emulator")
}

// onDevice runs test:e2e on the iphone of the rig in the background: it tells when the run starts,
// waits for end, and tells when the run is over, its device given back or not.
func (s serviceRig) onDevice(t *testing.T, running chan<- struct{}, end <-chan struct{}) <-chan struct{} {
	t.Helper()
	over := make(chan struct{})
	go func() {
		defer close(over)
		err := device.OnDevice(t.Context(), s.devices, s.env, s.file, io.Discard, "test:e2e", s.file.Commands["test:e2e"], "iphone",
			func([]string) (bool, error) {
				close(running)
				<-end
				return false, nil
			})
		assert.NoError(t, err)
	}()
	return over
}

func TestTwoRunsOnOneDeviceKeepItUntilTheLastEnds(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.drv.ready = make(chan struct{})
	s.drv.booting = make(chan struct{})
	waiting := make(chan struct{}, 1)
	device.OnJoin(s.devices, waiting)

	firstRunning, firstEnd := make(chan struct{}), make(chan struct{})
	secondRunning, secondEnd := make(chan struct{}), make(chan struct{})
	firstOver := s.onDevice(t, firstRunning, firstEnd)
	within(t, s.drv.booting, "the boot for the first run")
	secondOver := s.onDevice(t, secondRunning, secondEnd)
	within(t, waiting, "the second run waiting for the lease of the first")
	close(s.drv.ready)
	within(t, firstRunning, "the first run")
	within(t, secondRunning, "the second run")

	close(firstEnd)
	within(t, firstOver, "the end of the first run")
	assert.Equal(t, 0, s.drv.count("rest UDID-1"), "the second run still uses the device")
	_, err := s.pool.Leased(t.Context(), "env-1", "iphone")
	require.NoError(t, err)

	close(secondEnd)
	within(t, secondOver, "the end of the second run")
	assert.Equal(t, 1, s.drv.count("rest UDID-1"), "back once the last run ended")
	assert.Equal(t, 1, s.drv.made, "one device")
}

func TestALeaseAskedWhileARunLeasesTheDeviceStaysTheEnvironments(t *testing.T) {
	t.Parallel()
	for _, runFirst := range []bool{true, false} {
		s := newServiceRig(t)
		s.drv.ready = make(chan struct{})
		s.drv.booting = make(chan struct{})
		waiting := make(chan struct{}, 1)
		device.OnJoin(s.devices, waiting)
		running, end := make(chan struct{}), make(chan struct{})
		leased := make(chan error, 1)
		lease := func() {
			go func() {
				_, err := s.devices.Do(t.Context(), s.env, s.file, device.Request{Action: device.ActionLease, Name: "iphone"}, io.Discard)
				leased <- err
			}()
		}
		var over <-chan struct{}
		if runFirst {
			over = s.onDevice(t, running, end)
			within(t, s.drv.booting, "the boot for the run")
			lease()
		} else {
			lease()
			within(t, s.drv.booting, "the boot for the lease")
			over = s.onDevice(t, running, end)
		}
		within(t, waiting, "the second request waiting for the first")
		close(s.drv.ready)
		require.NoError(t, <-leased)
		within(t, running, "the run")
		close(end)
		within(t, over, "the end of the run")

		d, err := s.pool.Leased(t.Context(), "env-1", "iphone")
		require.NoError(t, err, "colony device lease succeeded: the environment holds the device after the run (run first: %t)", runFirst)
		assert.True(t, d.Kept)
		assert.Equal(t, 0, s.drv.count("rest"))
	}
}

func TestALeaseWhoseAppFailsKeepsTheDeviceTheEnvironmentHeldBefore(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	_, err := s.do(t, device.Request{Action: device.ActionLease})
	require.NoError(t, err)
	s.apps.err = errors.New("BUILD_FAILED")
	_, err = s.do(t, device.Request{Action: device.ActionLease})
	require.ErrorContains(t, err, "BUILD_FAILED")
	_, err = s.pool.Leased(t.Context(), "env-1", "iphone")
	require.NoError(t, err, "held before the call: still held")
	assert.Equal(t, 0, s.drv.count("rest"))
}

func TestEveryActionOnADeviceKeepsItInUse(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	_, err := s.do(t, device.Request{Action: device.ActionLease})
	require.NoError(t, err)
	// The build of a reinstall outlasts the idle bound of a lease, and the idle leases are given
	// back meanwhile.
	s.apps.during = func() {
		s.clock.Add(time.Hour)
		assert.Empty(t, s.pool.ReturnIdle(context.Background(), device.IdleLease), "never given back under its build")
	}
	_, err = s.do(t, device.Request{Action: device.ActionReinstall})
	require.NoError(t, err)
	assert.Equal(t, 2, s.drv.count("install UDID-1"))
	assert.Equal(t, 0, s.drv.count("rest"))
}

func TestGitIgnoresWhatColonyWritesWithoutLosingALine(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(s.env.Exclude), 0o750))
	require.NoError(t, os.WriteFile(s.env.Exclude, []byte("# git ls-files --others --exclude-from=.git/info/exclude\n*.local"), 0o640))
	_, err := s.do(t, device.Request{Action: device.ActionLease})
	require.NoError(t, err)
	_, err = s.do(t, device.Request{Action: device.ActionShot})
	require.NoError(t, err)

	data, err := os.ReadFile(s.env.Exclude)
	require.NoError(t, err)
	assert.Equal(t, "# git ls-files --others --exclude-from=.git/info/exclude\n*.local\n/.colony/\n", string(data))
	info, err := os.Stat(s.env.Exclude)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o640), info.Mode().Perm(), "its mode kept")
	entries, err := os.ReadDir(filepath.Dir(s.env.Exclude))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "written beside it, then put in its place")
}

func (a *fakeApps) built() ([]string, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.builds), a.stopped
}
