package androidsdk_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/device/androidsdk"
	"github.com/hubloo/colony/internal/device/devicetest"
)

const uiautomatorDump = `<?xml version='1.0' encoding='UTF-8' standalone='yes' ?><hierarchy rotation="0">
<node index="0" text="" resource-id="" class="android.widget.FrameLayout" content-desc="" bounds="[0,0][1080,2400]">
<node index="0" text="Maintenance" resource-id="com.example.app:id/maintenance-tab" class="android.widget.Button" content-desc="" bounds="[100,2200][300,2300]" />
<node index="1" text="" resource-id="" class="android.widget.ImageView" content-desc="Back" bounds="[0,100][120,220]" />
<node index="2" text="" resource-id="android:id/content" class="android.view.View" content-desc="" bounds="[bad]" />
<node index="3" text="" resource-id="" class="android.view.View" content-desc="" bounds="[0,0][10,10]" />
<node index="4" text="Next page" resource-id="" class="android.widget.TextView" content-desc="" bounds="[1100,100][1300,200]" />
<node index="5" text="Hidden" resource-id="" class="android.widget.TextView" content-desc="" bounds="[50,50][50,50]" />
</node></hierarchy>UI hierchary dumped to: /dev/tty`

// fakeProcess is an emulator the fake started.
type fakeProcess struct {
	f      *fakeSDK
	serial string
	once   sync.Once
	done   chan struct{}
}

// end has the emulator end, once.
func (p *fakeProcess) end() { p.once.Do(func() { close(p.done) }) }

func (p *fakeProcess) Kill() error {
	p.f.mu.Lock()
	p.f.calls = append(p.f.calls, "kill "+p.serial)
	delete(p.f.running, p.serial)
	delete(p.f.pending, p.serial)
	p.f.mu.Unlock()
	p.end()
	return nil
}

func (p *fakeProcess) Done() <-chan struct{} { return p.done }

// fakeSDK answers as adb, the emulator and avdmanager do: the emulators it runs, by serial and AVD,
// and every call made.
type fakeSDK struct {
	mu      sync.Mutex
	avdHome string
	running map[string]string
	// pending are emulators started that adb sees once they are asked whether they booted.
	pending map[string]string
	// booting is how many times the next boots answer they are not booted yet.
	booting int
	calls   []string
	hung    bool
	procs   map[string]*fakeProcess
	// killFails has emu kill fail, exitAtStart the emulators exit as they start, createFails
	// avdmanager fail halfway through making an AVD.
	killFails, exitAtStart, createFails bool
	// stuckAfterKill has adb stop answering once an emulator is told to stop, which stuck says.
	stuckAfterKill, stuck bool
	// onStart runs as an emulator starts, the lock of the fake released.
	onStart func(avd string)
}

func (f *fakeSDK) record(name string, args []string) {
	f.calls = append(f.calls, filepath.Base(name)+" "+strings.Join(args, " "))
}

func (f *fakeSDK) exec(ctx context.Context, name string, args ...string) (string, error) {
	f.mu.Lock()
	f.record(name, args)
	if f.hung {
		f.mu.Unlock()
		<-ctx.Done()
		return "", ctx.Err()
	}
	defer f.mu.Unlock()
	switch {
	case filepath.Base(name) == "avdmanager" && args[0] == "create":
		dir := filepath.Join(f.avdHome, args[3]+".avd")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return "", err
		}
		if f.createFails {
			// avdmanager failing halfway: its folder made, no configuration.
			return "", errors.New("avdmanager: no such system image")
		}
		return "", os.WriteFile(filepath.Join(dir, "config.ini"), []byte("hw.lcd.density=420\n"), 0o600)
	case len(args) == 1 && args[0] == "devices" && f.stuck:
		f.mu.Unlock()
		<-ctx.Done()
		f.mu.Lock()
		return "", ctx.Err()
	case len(args) == 1 && args[0] == "devices":
		var out strings.Builder
		out.WriteString("List of devices attached\n")
		for serial := range f.running {
			out.WriteString(serial + "\tdevice\n")
		}
		return out.String(), nil
	case len(args) > 3 && args[0] == "-s" && args[2] == "emu" && args[3] == "avd":
		avd, ok := f.running[args[1]]
		if !ok {
			return "", errors.New("no emulator " + args[1])
		}
		return avd + "\nOK\n", nil
	case len(args) > 3 && args[0] == "-s" && args[2] == "emu" && args[3] == "kill":
		if f.killFails {
			return "", errors.New("KO: console gone")
		}
		if f.stuckAfterKill {
			f.stuck = true
			return "OK\n", nil
		}
		delete(f.running, args[1])
		return "OK\n", nil
	case len(args) > 3 && args[0] == "-s" && args[3] == "getprop":
		if avd, ok := f.pending[args[1]]; ok {
			f.running[args[1]] = avd
			delete(f.pending, args[1])
		}
		if f.booting > 0 {
			f.booting--
			return "\n", nil
		}
		return "1\n", nil
	case len(args) > 3 && args[0] == "-s" && args[3] == "pidof":
		return "4242\n", nil
	case len(args) > 3 && args[0] == "-s" && args[2] == "exec-out":
		return uiautomatorDump, nil
	case len(args) > 3 && args[0] == "-s" && args[3] == "wm":
		return "Physical size: 1080x2400\nOverride size: 720x1600\n", nil
	}
	return "", nil
}

func (f *fakeSDK) start(_, name string, args ...string) (androidsdk.Process, error) {
	f.mu.Lock()
	f.record(name, args)
	serial := "emulator-" + args[3]
	p := &fakeProcess{f: f, serial: serial, done: make(chan struct{})}
	f.procs[args[1]] = p
	exit := f.exitAtStart
	if !exit {
		f.pending[serial] = args[1]
	}
	onStart := f.onStart
	f.mu.Unlock()
	if exit {
		p.end()
	}
	if onStart != nil {
		onStart(args[1])
	}
	return p, nil
}

func (f *fakeSDK) took(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeSDK) runs(serial string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.running[serial]
	return ok
}

func newDriver(t *testing.T, timeouts device.Timeouts) (device.Emulator, *fakeSDK) {
	t.Helper()
	f := &fakeSDK{
		avdHome: t.TempDir(), running: map[string]string{"emulator-5554": "other"}, pending: map[string]string{},
		procs: map[string]*fakeProcess{}, booting: 2,
	}
	d := androidsdk.New(androidsdk.Config{
		Exec: f.exec, Start: f.start, SDK: "/sdk", AVDManager: "/tools/avdmanager", AVDHome: f.avdHome,
		Timeouts: timeouts, Poll: time.Millisecond,
	})
	return d, f
}

var pixel = device.Profile{Platform: "android", Image: "system-images;android-36;google_apis;arm64-v8a", Hardware: "pixel_9", Permissions: []string{"camera"}}

func TestTheEmulatorsKeepTheContractOfADriver(t *testing.T) {
	t.Parallel()
	devicetest.Run(t, func(t *testing.T, timeouts device.Timeouts) devicetest.Rig {
		t.Helper()
		d, f := newDriver(t, timeouts)
		return devicetest.Rig{
			Driver: d, Profile: pixel, App: "/w/app.apk", AppID: "com.example.app",
			Hang: func() { f.mu.Lock(); f.hung = true; f.mu.Unlock() },
		}
	})
}

func TestAnAVDIsMadeForItsProfileNeverOverAnother(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	ctx := t.Context()
	id, err := d.Create(ctx, device.Profile{Platform: "android", Image: pixel.Image}, "colony-android-1")
	require.NoError(t, err)
	assert.Equal(t, "colony-android-1", id, "an AVD is its name")
	assert.Equal(t, []string{"avdmanager create avd --name colony-android-1 --package system-images;android-36;google_apis;arm64-v8a --device pixel_7"},
		f.took("avdmanager"), "the hardware of a Pixel 7 when the profile names none, and never --force")
	config, err := os.ReadFile(filepath.Join(f.avdHome, "colony-android-1.avd", "config.ini"))
	require.NoError(t, err)
	assert.Equal(t, "hw.lcd.density=420\nhw.ramSize=2048\nhw.keyboard=yes\ndisk.dataPartition.size=6G\n", string(config))

	_, err = d.Create(ctx, pixel, "colony-android-1")
	require.ErrorIs(t, err, device.ErrNameTaken, "the AVD of another device is never replaced")
	require.NoError(t, os.WriteFile(filepath.Join(f.avdHome, "colony-android-2.ini"), nil, 0o600))
	_, err = d.Create(ctx, pixel, "colony-android-2")
	require.ErrorIs(t, err, device.ErrNameTaken, "nor one whose folder went")
	_, err = d.Create(ctx, pixel, "colony android/3")
	require.ErrorIs(t, err, device.ErrInvalidValue)
	assert.Len(t, f.took("avdmanager"), 1, "avdmanager asked once")
}

func TestAnAVDNotMadeOrNotConfiguredFails(t *testing.T) {
	t.Parallel()
	failing := func(context.Context, string, ...string) (string, error) { return "", errors.New("failed") }
	d := androidsdk.New(androidsdk.Config{Exec: failing, AVDHome: t.TempDir()})
	_, err := d.Create(t.Context(), pixel, "colony-android-1")
	require.Error(t, err)

	quiet := func(context.Context, string, ...string) (string, error) { return "", nil }
	d = androidsdk.New(androidsdk.Config{Exec: quiet, AVDHome: t.TempDir()})
	_, err = d.Create(t.Context(), pixel, "colony-android-1")
	require.ErrorContains(t, err, "configure colony-android-1", "avdmanager made no AVD")
}

func TestAnEmulatorBootsOnAFreePortAndIsDrivenThere(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	ctx := t.Context()

	require.NoError(t, d.Ready(ctx, "pixel-1", pixel))
	booted := f.took("emulator ")
	require.Len(t, booted, 1)
	assert.Contains(t, booted[0], "-avd pixel-1 -port 5556 -no-window", "5554 is taken: the next console port")
	assert.Contains(t, booted[0], "-wipe-data", "erased at each lease")
	assert.Len(t, f.took("adb -s emulator-5556 shell getprop"), 3, "waited until booted")
	assert.Len(t, f.took("adb -s emulator-5556 shell settings put global"), 3, "its animations off")
	serial, err := d.Serial(ctx, "pixel-1")
	require.NoError(t, err)
	assert.Equal(t, "emulator-5556", serial, "adb and Maestro name it by its adb serial, never by its AVD")

	before := len(f.took("adb -s emulator-5556 "))
	require.NoError(t, d.Install(ctx, "pixel-1", "/w/app.apk"))
	require.NoError(t, d.Grant(ctx, "pixel-1", "com.example.app", []string{"location", "android.permission.CAMERA"}))
	require.NoError(t, d.Forward(ctx, "pixel-1", []int{20001, 20000, 20001}))
	require.NoError(t, d.Open(ctx, "pixel-1", "com.example.app", "exp+app://expo-development-client/?url=http%3A%2F%2F127.0.0.1%3A20001"))
	require.NoError(t, d.Open(ctx, "pixel-1", "com.example.app", ""))
	require.NoError(t, d.Screenshot(ctx, "pixel-1", "/private/1.png"))
	require.NoError(t, d.Location(ctx, "pixel-1", 48.85, 2.35))
	_, err = d.Logs(ctx, "pixel-1", "com.example.app", 50)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"adb -s emulator-5556 install -r -t -g /w/app.apk",
		"adb -s emulator-5556 shell pm grant com.example.app android.permission.ACCESS_FINE_LOCATION",
		"adb -s emulator-5556 shell pm grant com.example.app android.permission.ACCESS_COARSE_LOCATION",
		"adb -s emulator-5556 shell pm grant com.example.app android.permission.CAMERA",
		"adb -s emulator-5556 reverse tcp:20000 tcp:20000",
		"adb -s emulator-5556 reverse tcp:20001 tcp:20001",
		"adb -s emulator-5556 shell am force-stop com.example.app",
		"adb -s emulator-5556 reverse tcp:20001 tcp:20001",
		"adb -s emulator-5556 shell am start -a android.intent.action.VIEW -d 'exp+app://expo-development-client/?url=http%3A%2F%2F127.0.0.1%3A20001' com.example.app",
		"adb -s emulator-5556 shell am force-stop com.example.app",
		"adb -s emulator-5556 shell monkey -p com.example.app -c android.intent.category.LAUNCHER 1",
		"adb -s emulator-5556 shell screencap -p /sdcard/colony-shot.png",
		"adb -s emulator-5556 pull /sdcard/colony-shot.png /private/1.png",
		"adb -s emulator-5556 emu geo fix 2.35 48.85",
		"adb -s emulator-5556 shell pidof com.example.app",
		"adb -s emulator-5556 logcat -d -t 50 --pid 4242",
	}, driven(f.took("adb -s emulator-5556 ")[before:]), "each on its own emulator, the longitude first")
	assert.Equal(t, int64(5<<30), int64(d.Memory(pixel)))

	require.NoError(t, d.Rest(ctx, "pixel-1"))
	assert.False(t, f.runs("emulator-5556"), "stopped")
	require.ErrorIs(t, d.Install(ctx, "pixel-1", "/w/app.apk"), device.ErrBroken, "no emulator runs it any more")
	require.NoError(t, d.Rest(ctx, "pixel-1"), "resting one stopped is nothing")
	require.NoError(t, d.Delete(ctx, "pixel-1"))
	assert.Contains(t, f.took("avdmanager"), "avdmanager delete avd --name pixel-1")
}

// driven leaves out of calls those asking an emulator its AVD, which each call makes to find it.
func driven(calls []string) []string {
	var out []string
	for _, c := range calls {
		if !strings.HasSuffix(c, " emu avd name") {
			out = append(out, c)
		}
	}
	return out
}

func TestAnEmulatorNotBootedInTimeIsKilledByItsProcess(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{Boot: 20 * time.Millisecond})
	f.booting = 1 << 30
	err := d.Ready(t.Context(), "pixel-1", pixel)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, err.Error(), "not booted within 20ms")
	assert.Equal(t, []string{"kill emulator-5556"}, f.took("kill"), "killed by its process, adb or not")
	assert.False(t, f.runs("emulator-5556"))

	f.booting = 0
	require.NoError(t, d.Ready(t.Context(), "pixel-2", pixel))
	assert.Contains(t, f.took("emulator ")[1], "-port 5556", "its port free again")
}

func TestAnEmulatorWhoseBootIsCancelledIsKilledByItsProcess(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	f.booting = 1 << 30
	ctx, cancel := context.WithCancel(t.Context())
	f.onStart = func(string) { cancel() }
	err := d.Ready(ctx, "pixel-1", pixel)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []string{"kill emulator-5556"}, f.took("kill"))
}

func TestAnEmulatorExitingAsItBootsIsBroken(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	f.exitAtStart = true
	require.ErrorIs(t, d.Ready(t.Context(), "pixel-1", pixel), device.ErrBroken)
}

func TestTwoBootsAtOnceNeverTakeTheSamePort(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	f.booting = 0
	var second error
	// The second boot starts while the first emulator is started but not yet seen by adb.
	f.onStart = func(avd string) {
		if avd == "pixel-1" {
			f.onStart = nil
			second = d.Ready(t.Context(), "pixel-2", pixel)
		}
	}
	require.NoError(t, d.Ready(t.Context(), "pixel-1", pixel))
	require.NoError(t, second)
	booted := f.took("emulator ")
	require.Len(t, booted, 2)
	assert.Contains(t, booted[0], "-avd pixel-1 -port 5556")
	assert.Contains(t, booted[1], "-avd pixel-2 -port 5558", "the port of the first reserved from its choice")
}

func TestEveryConsolePortTakenRefusesABoot(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	for p := 5554; p <= 5682; p += 2 {
		f.running["emulator-"+strconv.Itoa(p)] = "busy"
	}
	require.ErrorIs(t, d.Ready(t.Context(), "pixel-1", pixel), androidsdk.ErrNoPort)
}

func TestARestStopsTheEmulatorThroughItsConsoleElseByItsProcess(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	f.booting = 0
	require.NoError(t, d.Ready(t.Context(), "pixel-1", pixel))
	f.killFails = true
	require.NoError(t, d.Rest(t.Context(), "pixel-1"))
	assert.Equal(t, []string{"kill emulator-5556"}, f.took("kill"), "its console gone: killed by its process")
	assert.False(t, f.runs("emulator-5556"))

	// One this driver did not start, its console gone, cannot be stopped.
	f.running["emulator-5560"] = "pixel-9"
	require.ErrorContains(t, d.Rest(t.Context(), "pixel-9"), "stop pixel-9: it still runs")
}

func TestTheValuesTheShellOfTheDeviceReadsAreHeldToTheirPatterns(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	f.booting = 0
	ctx := t.Context()
	require.NoError(t, d.Ready(ctx, "pixel-1", pixel))
	before := len(f.took("adb"))
	require.ErrorIs(t, d.Grant(ctx, "pixel-1", "com.example.app", []string{"android.permission.CAMERA; reboot"}), device.ErrInvalidValue)
	require.ErrorIs(t, d.Grant(ctx, "pixel-1", "com.example.app", []string{"telepathy"}), device.ErrInvalidValue)
	require.ErrorIs(t, d.Open(ctx, "pixel-1", "com.example.app", "example://x/?url=a' ; reboot ; '"), device.ErrInvalidValue)
	require.ErrorIs(t, d.Open(ctx, "pixel-1", "com.example.app", "example://x/$(reboot)"), device.ErrInvalidValue)
	assert.Len(t, f.took("adb"), before, "nothing reached the device")
}

func TestThePortOfAServer(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	f.booting = 0
	require.NoError(t, d.Ready(t.Context(), "pixel-1", pixel))
	for server, want := range map[string]string{
		"http://127.0.0.1:20001": "tcp:20001",
		"exp+app://expo-development-client/?url=http%3A%2F%2F127.0.0.1%3A20002": "tcp:20002",
	} {
		require.NoError(t, d.Open(t.Context(), "pixel-1", "com.example.app", server))
		assert.Contains(t, f.took("adb -s emulator-5556 reverse"), "adb -s emulator-5556 reverse "+want+" "+want, server)
	}
	before := len(f.took("adb -s emulator-5556 reverse"))
	require.NoError(t, d.Open(t.Context(), "pixel-1", "com.example.app", "exp+app://expo-development-client/"))
	assert.Len(t, f.took("adb -s emulator-5556 reverse"), before, "no port: nothing to forward")
}

func TestTheScreenOfAnEmulatorIsWhatAPersonSees(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	f.booting = 0
	require.NoError(t, d.Ready(t.Context(), "pixel-1", pixel))
	elements, err := d.Elements(t.Context(), "pixel-1")
	require.NoError(t, err)
	var lines []string
	for _, e := range elements {
		lines = append(lines, e.String())
	}
	assert.Equal(t, []string{
		`Button "Maintenance" id=maintenance-tab at 200,2250`,
		`ImageView "Back" at 60,160`,
	}, lines, "the testID without its package, its description without a text; nothing without a name, bounds, a size, or off the screen")
	assert.Equal(t, []string{"adb -s emulator-5556 exec-out uiautomator dump /dev/tty"}, f.took("adb -s emulator-5556 exec-out"))
}

func TestAnEmulatorIsDrivenThroughADB(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	f.booting = 0
	ctx := t.Context()
	require.NoError(t, d.Ready(ctx, "pixel-1", pixel))
	require.NoError(t, d.TapAt(ctx, "pixel-1", 200.6, 2250))
	require.NoError(t, d.Type(ctx, "pixel-1", "it's ok"))
	require.NoError(t, d.Swipe(ctx, "pixel-1", device.SwipeLeft))
	require.NoError(t, d.Press(ctx, "pixel-1", device.ButtonBack))
	joined := strings.Join(f.took("adb -s emulator-5556 shell input"), "\n")
	assert.Contains(t, joined, "-s emulator-5556 shell input tap 200 2250")
	assert.Contains(t, joined, `-s emulator-5556 shell input text 'it'\''s%sok'`, "spaces and quotes as the shell of the device reads them")
	assert.Contains(t, joined, "-s emulator-5556 shell input swipe 576 800 144 800 300", "on the size the apps get, the override")
	assert.Contains(t, joined, "-s emulator-5556 shell input keyevent KEYCODE_BACK")
	require.ErrorIs(t, d.Type(ctx, "pixel-1", "réglé"), device.ErrNoControl, "adb types ASCII only")
}

func TestAScreenWithoutASizeCannotBeSwiped(t *testing.T) {
	t.Parallel()
	exec := func(_ context.Context, _ string, args ...string) (string, error) {
		switch {
		case args[0] == "devices":
			return "emulator-5554\tdevice\n", nil
		case len(args) > 3 && args[3] == "avd":
			return "pixel-1\nOK\n", nil
		case len(args) > 2 && args[2] == "exec-out":
			return "<hierarchy><node", nil
		}
		return "nothing\n", nil
	}
	d := androidsdk.New(androidsdk.Config{Exec: exec})
	require.ErrorContains(t, d.Swipe(t.Context(), "pixel-1", device.SwipeUp), "the size of the screen")
	_, err := d.Elements(t.Context(), "pixel-1")
	require.ErrorContains(t, err, "read the screen")
}

func TestAnAVDNotMadeLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	f.createFails = true
	_, err := d.Create(t.Context(), pixel, "colony-android-1")
	require.ErrorContains(t, err, "no such system image")
	assert.Contains(t, f.took("avdmanager"), "avdmanager delete avd --name colony-android-1", "deleted by its name")
	assert.NoDirExists(t, filepath.Join(f.avdHome, "colony-android-1.avd"), "and its files with it")

	f.createFails = false
	id, err := d.Create(t.Context(), pixel, "colony-android-1")
	require.NoError(t, err, "its name free for the next attempt")
	assert.Equal(t, "colony-android-1", id)

	require.NoError(t, d.Forget(t.Context(), "colony-android-1"))
	assert.NoDirExists(t, filepath.Join(f.avdHome, "colony-android-1.avd"))
	require.ErrorIs(t, d.Forget(t.Context(), "../colony"), device.ErrInvalidValue)
}

func TestAStopIsBoundWholeWhateverItLooksAt(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{Call: 50 * time.Millisecond})
	f.booting = 0
	require.NoError(t, d.Ready(t.Context(), "pixel-1", pixel))
	f.stuckAfterKill = true
	require.NoError(t, d.Rest(t.Context(), "pixel-1"), "past its bound, killed by its process")
	assert.Equal(t, []string{"kill emulator-5556"}, f.took("kill"))
	calls := f.took("")
	kill := slices.IndexFunc(calls, func(c string) bool { return strings.HasSuffix(c, "emu kill") })
	require.GreaterOrEqual(t, kill, 0)
	looks := 0
	for _, c := range calls[kill+1:] {
		if c == "adb devices" {
			looks++
		}
	}
	assert.Equal(t, 1, looks, "one look cut short by the bound of the whole stop, never one bound per look")
}
