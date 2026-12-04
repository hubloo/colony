// Package androidsdk drives the Android emulators of the Mac with the tools of the Android SDK of
// the root of Colony: an AVD per device, made with avdmanager, booted headless on a console port of
// its own, driven with adb.
package androidsdk

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/device"
)

// Bounds of the emulators.
const (
	// firstPort and lastPort bound the console ports of the emulators (adb names one
	// emulator-<port>); each takes two, the even one its console.
	firstPort, lastPort = 5554, 5682
	// emulatorRAM is the memory of an emulator, in MB.
	emulatorRAM = 2048
)

// ErrNoPort is returned when every console port of the emulators is taken.
var ErrNoPort = errors.New("NO_EMULATOR_PORT")

var (
	// avdName is what avdmanager takes as the name of an AVD.
	avdName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// deepLink is what the shell of the device reads as one quoted URL: a scheme, then the
	// characters of a URL but quotes, spaces and those a shell reads.
	deepLink = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://[A-Za-z0-9._~:/?=&%+@-]*$`)
)

// Process is an emulator running in the background.
type Process interface {
	// Kill ends the emulator and what it started.
	Kill() error
	// Done is closed once it has ended.
	Done() <-chan struct{}
}

// Start runs a program in the background, its output written to log: an emulator outlives the
// call that boots it.
type Start func(log, name string, args ...string) (Process, error)

// Config is what the driver needs.
type Config struct {
	// Exec runs adb and avdmanager, Start the emulator: both with Environ (JAVA_HOME the same).
	Exec  device.Exec
	Start Start
	// SDK is the Android SDK of the root, AVDManager the avdmanager of its command-line tools,
	// AVDHome the folder of the AVDs (under the root, never the home).
	SDK, AVDManager, AVDHome string
	// Timeouts bound every call.
	Timeouts device.Timeouts
	// Poll is how often a boot or a stop is looked at; a second when zero.
	Poll time.Duration
}

type androidsdk struct {
	exec                     device.Exec
	start                    Start
	sdk, avdmanager, avdHome string
	timeouts                 device.Timeouts
	poll                     time.Duration

	mu sync.Mutex
	// ports are the console ports reserved, by AVD: from the choice of its port to the stop of its
	// emulator, no other boot takes it.
	ports map[string]int
	// procs are the emulators this driver started, by AVD.
	procs map[string]Process
}

// New is the driver of the Android emulators.
func New(cfg Config) device.Emulator {
	poll := cfg.Poll
	if poll <= 0 {
		poll = time.Second
	}
	return &androidsdk{
		exec: cfg.Exec, start: cfg.Start, sdk: cfg.SDK, avdmanager: cfg.AVDManager, avdHome: cfg.AVDHome,
		timeouts: cfg.Timeouts.WithDefaults(), poll: poll, ports: map[string]int{}, procs: map[string]Process{},
	}
}

func (d *androidsdk) adbPath() string      { return filepath.Join(d.sdk, "platform-tools", "adb") }
func (d *androidsdk) emulatorPath() string { return filepath.Join(d.sdk, "emulator", "emulator") }

func (d *androidsdk) adb(ctx context.Context, args ...string) (string, error) {
	return device.Bounded(ctx, d.exec, d.timeouts.Call, d.adbPath(), args...)
}

func (d *androidsdk) on(ctx context.Context, serial string, args ...string) (string, error) {
	return d.adb(ctx, append([]string{"-s", serial}, args...)...)
}

// Create makes an AVD of the image and hardware of a profile, named name: its id. A name an AVD
// has already is refused, never replaced: it may be the device of another lease. Its memory,
// keyboard and data partition are set for an app under test.
func (d *androidsdk) Create(ctx context.Context, p device.Profile, name string) (string, error) {
	if !avdName.MatchString(name) {
		return "", fmt.Errorf("%w: %q is no name of an AVD", device.ErrInvalidValue, name)
	}
	for _, path := range []string{filepath.Join(d.avdHome, name+".avd"), filepath.Join(d.avdHome, name+".ini")} {
		if _, err := os.Lstat(path); err == nil {
			return "", fmt.Errorf("%w: the AVD %s exists", device.ErrNameTaken, name)
		}
	}
	hardware := p.Hardware
	if hardware == "" {
		hardware = device.DefaultHardware
	}
	if err := d.create(ctx, p.Image, hardware, name); err != nil {
		// What avdmanager left, failing or cut short, goes: the next lease never finds its name taken.
		_ = d.Forget(context.WithoutCancel(ctx), name)
		return "", err
	}
	return name, nil
}

func (d *androidsdk) create(ctx context.Context, image, hardware, name string) error {
	if _, err := device.Bounded(ctx, d.exec, d.timeouts.Long, d.avdmanager, "create", "avd", "--name", name, "--package", image, "--device", hardware); err != nil {
		return err
	}
	config := filepath.Join(d.avdHome, name+".avd", "config.ini")
	f, err := os.OpenFile(config, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // the AVD just made, under the root
	if err != nil {
		return fmt.Errorf("configure %s: %w", name, err)
	}
	_, err = fmt.Fprintf(f, "hw.ramSize=%d\nhw.keyboard=yes\ndisk.dataPartition.size=6G\n", emulatorRAM)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("configure %s: %w", name, err)
	}
	return nil
}

// Forget removes the AVD of a name, made or half made: through avdmanager, then its files, which
// avdmanager cut short may leave without the AVD it knows.
func (d *androidsdk) Forget(ctx context.Context, name string) error {
	if !avdName.MatchString(name) {
		return fmt.Errorf("%w: %q is no name of an AVD", device.ErrInvalidValue, name)
	}
	_, _ = device.Bounded(ctx, d.exec, d.timeouts.Long, d.avdmanager, "delete", "avd", "--name", name)
	for _, path := range []string{filepath.Join(d.avdHome, name+".avd"), filepath.Join(d.avdHome, name+".ini")} {
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("forget %s: %w", name, err)
		}
	}
	return nil
}

// serials lists the emulators adb sees, by serial, each with its AVD: it answers its name on its
// console.
func (d *androidsdk) serials(ctx context.Context) (map[string]string, error) {
	out, err := d.adb(ctx, "devices")
	if err != nil {
		return nil, err
	}
	serials := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		serial, _, _ := strings.Cut(strings.TrimSpace(line), "\t")
		if !strings.HasPrefix(serial, "emulator-") {
			continue
		}
		name, err := d.on(ctx, serial, "emu", "avd", "name")
		if err != nil {
			// Still booting, or going: taken as its port, under no name.
			serials[serial] = ""
			continue
		}
		first, _, _ := strings.Cut(strings.TrimSpace(name), "\n")
		serials[serial] = strings.TrimSpace(first)
	}
	return serials, nil
}

// serial is the adb serial of the emulator of an AVD; empty when it does not run.
func (d *androidsdk) serial(ctx context.Context, id string) (string, error) {
	serials, err := d.serials(ctx)
	if err != nil {
		return "", err
	}
	for serial, name := range serials {
		if name == id {
			return serial, nil
		}
	}
	return "", nil
}

// Serial is the adb serial of the emulator of an AVD (emulator-5556), which adb and Maestro name it
// by; the emulator must run.
func (d *androidsdk) Serial(ctx context.Context, id string) (string, error) {
	serial, err := d.serial(ctx, id)
	if err == nil && serial == "" {
		err = fmt.Errorf("%w: the emulator %s does not run", device.ErrBroken, id)
	}
	return serial, err
}

// reserve chooses the first console port no emulator adb sees has and no other boot reserved, and
// reserves it for an AVD.
func (d *androidsdk) reserve(ctx context.Context, id string) (int, error) {
	serials, err := d.serials(ctx)
	if err != nil {
		return 0, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for port := firstPort; port <= lastPort; port += 2 {
		if _, taken := serials["emulator-"+strconv.Itoa(port)]; taken {
			continue
		}
		reserved := false
		for _, p := range d.ports {
			reserved = reserved || p == port
		}
		if !reserved {
			d.ports[id] = port
			return port, nil
		}
	}
	return 0, ErrNoPort
}

// Ready boots an AVD wiped, headless, on a console port reserved for it, and waits until Android
// has booted; its animations are turned off, which slow every test. An emulator that fails to boot,
// or whose boot is given up, is killed by its process: adb may never have seen it.
func (d *androidsdk) Ready(ctx context.Context, id string, _ device.Profile) error {
	if err := d.Rest(ctx, id); err != nil {
		return err
	}
	port, err := d.reserve(ctx, id)
	if err != nil {
		return err
	}
	log := filepath.Join(d.avdHome, id+".log")
	proc, err := d.start(log, d.emulatorPath(), "-avd", id, "-port", strconv.Itoa(port), "-no-window", "-no-audio", "-no-boot-anim",
		"-no-snapshot", "-wipe-data", "-gpu", "swiftshader_indirect", "-memory", strconv.Itoa(emulatorRAM))
	if err != nil {
		d.forget(id)
		return fmt.Errorf("boot %s: %w", id, err)
	}
	d.mu.Lock()
	d.procs[id] = proc
	d.mu.Unlock()
	if err := d.boot(ctx, id, "emulator-"+strconv.Itoa(port), proc, log); err != nil {
		d.kill(id)
		return err
	}
	return nil
}

// boot waits until the emulator at serial has booted, then turns its animations off.
func (d *androidsdk) boot(ctx context.Context, id, serial string, proc Process, log string) error {
	booting, cancel := context.WithTimeout(ctx, d.timeouts.Boot)
	defer cancel()
	for {
		out, err := d.on(booting, serial, "shell", "getprop", "sys.boot_completed")
		if err == nil && strings.TrimSpace(out) == "1" {
			break
		}
		select {
		case <-booting.Done():
			if ctx.Err() != nil {
				return fmt.Errorf("boot %s: %w", id, ctx.Err())
			}
			return fmt.Errorf("boot %s: not booted within %s (log: %s): %w", id, d.timeouts.Boot, log, booting.Err())
		case <-proc.Done():
			return fmt.Errorf("%w: the emulator %s exited while it booted (log: %s)", device.ErrBroken, id, log)
		case <-time.After(d.poll):
		}
	}
	for _, scale := range []string{"window_animation_scale", "transition_animation_scale", "animator_duration_scale"} {
		if _, err := d.on(ctx, serial, "shell", "settings", "put", "global", scale, "0"); err != nil {
			return fmt.Errorf("animations of %s: %w", id, err)
		}
	}
	return nil
}

// kill ends the emulator of an AVD by its process, then frees its port.
func (d *androidsdk) kill(id string) {
	d.mu.Lock()
	proc := d.procs[id]
	d.mu.Unlock()
	if proc != nil {
		_ = proc.Kill()
		select {
		case <-proc.Done():
		case <-time.After(d.timeouts.Call):
		}
	}
	d.forget(id)
}

// forget frees the port and the process of an AVD whose emulator stopped.
func (d *androidsdk) forget(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.ports, id)
	delete(d.procs, id)
}

// Rest stops the emulator of an AVD when it runs, through its console, else by its process; its
// next boot wipes it. The whole stop is bounded by one call's bound, however many times it looks.
func (d *androidsdk) Rest(ctx context.Context, id string) error {
	stopping, cancel := context.WithTimeout(ctx, d.timeouts.Call)
	defer cancel()
	serial, err := d.serial(stopping, id)
	if err != nil {
		return err
	}
	if serial == "" {
		d.kill(id)
		return nil
	}
	if _, err := d.on(stopping, serial, "emu", "kill"); err == nil {
		for stopping.Err() == nil {
			if still, err := d.serial(stopping, id); err == nil && still == "" {
				d.forget(id)
				return nil
			}
			select {
			case <-stopping.Done():
			case <-time.After(d.poll):
			}
		}
	}
	if ctx.Err() != nil {
		return fmt.Errorf("stop %s: %w", id, ctx.Err())
	}
	d.mu.Lock()
	_, started := d.procs[id]
	d.mu.Unlock()
	if !started {
		return fmt.Errorf("stop %s: it still runs after %s", id, d.timeouts.Call)
	}
	d.kill(id)
	return nil
}

// Delete removes an AVD.
func (d *androidsdk) Delete(ctx context.Context, id string) error {
	_ = d.Rest(ctx, id)
	_, err := device.Bounded(ctx, d.exec, d.timeouts.Long, d.avdmanager, "delete", "avd", "--name", id)
	return err
}

// Install puts an .apk on an emulator, again over the one installed, every runtime permission it
// declares granted.
func (d *androidsdk) Install(ctx context.Context, id, app string) error {
	serial, err := d.Serial(ctx, id)
	if err != nil {
		return err
	}
	_, err = device.Bounded(ctx, d.exec, d.timeouts.Long, d.adbPath(), "-s", serial, "install", "-r", "-t", "-g", app)
	return err
}

// packageName refuses an id that is not a package name: the shell of the device reads it.
func packageName(app string) error {
	if !colonyfile.AndroidPackage.MatchString(app) {
		return fmt.Errorf("%w: %q is no package name", device.ErrInvalidValue, app)
	}
	return nil
}

// Grant gives an app the permissions of a profile with pm grant.
func (d *androidsdk) Grant(ctx context.Context, id, app string, permissions []string) error {
	if err := packageName(app); err != nil {
		return err
	}
	var names []string
	for _, p := range permissions {
		granted, ok := colonyfile.AndroidPermissions[p]
		if !ok {
			if !colonyfile.AndroidPermission.MatchString(p) {
				return fmt.Errorf("%w: %q is no permission of Android", device.ErrInvalidValue, p)
			}
			granted = []string{p}
		}
		names = append(names, granted...)
	}
	serial, err := d.Serial(ctx, id)
	if err != nil {
		return err
	}
	for _, name := range names {
		if _, err := d.on(ctx, serial, "shell", "pm", "grant", app, name); err != nil {
			return err
		}
	}
	return nil
}

// Forward has the ports of the Mac reached on the emulator at the same ports of its loopback (adb
// reverse): the server of the JavaScript and the APIs of the environment are at 127.0.0.1 there as
// on the Mac.
func (d *androidsdk) Forward(ctx context.Context, id string, ports []int) error {
	serial, err := d.Serial(ctx, id)
	if err != nil {
		return err
	}
	ports = slices.Clone(ports)
	slices.Sort(ports)
	for _, port := range slices.Compact(ports) {
		tcp := "tcp:" + strconv.Itoa(port)
		if _, err := d.on(ctx, serial, "reverse", tcp, tcp); err != nil {
			return err
		}
	}
	return nil
}

// Open launches an app, stopped first when it runs; a development client of Expo gets the server
// as the URL it opens (server is its deep link, expo-development-client), whose port reaches the
// Mac (Forward).
func (d *androidsdk) Open(ctx context.Context, id, app, server string) error {
	if err := packageName(app); err != nil {
		return err
	}
	if server != "" && !deepLink.MatchString(server) {
		return fmt.Errorf("%w: %q is no URL the shell of the device reads as one", device.ErrInvalidValue, server)
	}
	serial, err := d.Serial(ctx, id)
	if err != nil {
		return err
	}
	if _, err := d.on(ctx, serial, "shell", "am", "force-stop", app); err != nil {
		return err
	}
	if server == "" {
		_, err = d.on(ctx, serial, "shell", "monkey", "-p", app, "-c", "android.intent.category.LAUNCHER", "1")
		return err
	}
	if port := portOf(server); port > 0 {
		if err := d.Forward(ctx, id, []int{port}); err != nil {
			return err
		}
	}
	_, err = d.on(ctx, serial, "shell", "am", "start", "-a", "android.intent.action.VIEW", "-d", "'"+server+"'", app)
	return err
}

// portOf is the port of the server a URL names, or that its url parameter names (the deep link of
// a development client of Expo); 0 without one.
func portOf(link string) int {
	u, err := url.Parse(link)
	if err != nil {
		return 0
	}
	if inner := u.Query().Get("url"); inner != "" {
		if u, err = url.Parse(inner); err != nil {
			return 0
		}
	}
	port, _ := strconv.Atoi(u.Port())
	return port
}

// Screenshot writes a PNG of the screen, taken on the emulator then pulled.
func (d *androidsdk) Screenshot(ctx context.Context, id, path string) error {
	serial, err := d.Serial(ctx, id)
	if err != nil {
		return err
	}
	const shot = "/sdcard/colony-shot.png"
	if _, err := d.on(ctx, serial, "shell", "screencap", "-p", shot); err != nil {
		return err
	}
	_, err = d.on(ctx, serial, "pull", shot, path)
	return err
}

// Logs gives the last lines the process of an app logged; those of the whole emulator when it
// does not run.
func (d *androidsdk) Logs(ctx context.Context, id, app string, lines int) (string, error) {
	if err := packageName(app); err != nil {
		return "", err
	}
	serial, err := d.Serial(ctx, id)
	if err != nil {
		return "", err
	}
	args := []string{"logcat", "-d", "-t", strconv.Itoa(lines)}
	if pid, err := d.on(ctx, serial, "shell", "pidof", app); err == nil && strings.TrimSpace(pid) != "" {
		args = append(args, "--pid", strings.Fields(pid)[0])
	}
	return d.on(ctx, serial, args...)
}

// Location sets where the emulator is (its console takes the longitude first).
func (d *androidsdk) Location(ctx context.Context, id string, lat, lon float64) error {
	serial, err := d.Serial(ctx, id)
	if err != nil {
		return err
	}
	_, err = d.on(ctx, serial, "emu", "geo", "fix", strconv.FormatFloat(lon, 'f', -1, 64), strconv.FormatFloat(lat, 'f', -1, 64))
	return err
}

// Memory of an emulator as one booted on a Mac takes it, its graphics drawn by the processor: its
// RAM, and 3 GB of its own.
func (d *androidsdk) Memory(device.Profile) colonyfile.Memory {
	return 5 * colonyfile.Memory(1<<30)
}
