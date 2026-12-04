// Package simctl drives the Apple simulators of the Mac with simctl, slimmed with simslim
// (github.com/MobAI-App/simslim, MIT): the background services a simulator does not need turned
// off, about four times less memory. Their screens are read and driven with AXe
// (github.com/cameroncooke/AXe), through their accessibility.
package simctl

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/device"
)

// Config is what the driver needs.
type Config struct {
	// Exec runs xcrun, simslim and AXe.
	Exec device.Exec
	// Simslim is the path of simslim.
	Simslim string
	// AXe is the path of AXe, looked for at each call: installed while the service runs, it is
	// used at once.
	AXe string
	// Timeouts bound every call.
	Timeouts device.Timeouts
}

type simctl struct {
	exec     device.Exec
	simslim  string
	axe      string
	timeouts device.Timeouts
}

// New is the driver of the Apple simulators.
func New(cfg Config) device.Simulator {
	return &simctl{exec: cfg.Exec, simslim: cfg.Simslim, axe: cfg.AXe, timeouts: cfg.Timeouts.WithDefaults()}
}

// Runtime is the identifier simctl gives a runtime of a profile (iOS 26.1).
func Runtime(runtime string) string {
	return "com.apple.CoreSimulator.SimRuntime." + strings.NewReplacer(" ", "-", ".", "-").Replace(runtime)
}

func (d *simctl) simctl(ctx context.Context, args ...string) (string, error) {
	return device.Bounded(ctx, d.exec, d.timeouts.Call, "xcrun", append([]string{"simctl"}, args...)...)
}

func (d *simctl) simctlLong(ctx context.Context, args ...string) (string, error) {
	return device.Bounded(ctx, d.exec, d.timeouts.Long, "xcrun", append([]string{"simctl"}, args...)...)
}

// appID refuses an id that is not a bundle id: it goes into the predicate of the logs.
func appID(id string) error {
	if !colonyfile.AppleBundleID.MatchString(id) {
		return fmt.Errorf("%w: %q is no bundle id", device.ErrInvalidValue, id)
	}
	return nil
}

// Create makes a simulator of the model and runtime of a profile. simctl tells simulators by their
// UDID, never by their name: two of the same name are two simulators.
func (d *simctl) Create(ctx context.Context, p device.Profile, name string) (string, error) {
	out, err := d.simctlLong(ctx, "create", name, p.Model, Runtime(p.Runtime))
	if err != nil {
		// A create cut short may have made the simulator without saying its UDID.
		_ = d.Forget(context.WithoutCancel(ctx), name)
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// Forget deletes the simulators of a name: a create cut short never gave their UDID, by which
// simctl tells them.
func (d *simctl) Forget(ctx context.Context, name string) error {
	out, err := d.simctl(ctx, "list", "--json", "devices")
	if err != nil {
		return err
	}
	var list struct {
		Devices map[string][]struct {
			UDID string `json:"udid"`
			Name string `json:"name"`
		} `json:"devices"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return fmt.Errorf("list the simulators: %w", err)
	}
	for _, runtime := range list.Devices {
		for _, sim := range runtime {
			if sim.Name != name {
				continue
			}
			if err := d.Delete(ctx, sim.UDID); err != nil {
				return err
			}
		}
	}
	return nil
}

// Ready erases a simulator, then boots it slim, the services of the profile kept: simslim boots it
// and checks every service is as the profile wants, the erase having left them so or not.
func (d *simctl) Ready(ctx context.Context, id string, p device.Profile) error {
	if err := d.Rest(ctx, id); err != nil {
		return err
	}
	args := []string{"on", id}
	if len(p.Keep) > 0 {
		args = append(args, "--except", strings.Join(p.Keep, ","))
	}
	if _, err := device.Bounded(ctx, d.exec, d.timeouts.Boot, d.simslim, args...); err != nil {
		return fmt.Errorf("slim %s: %w", id, err)
	}
	if _, err := device.Bounded(ctx, d.exec, d.timeouts.Boot, "xcrun", "simctl", "bootstatus", id, "-b"); err != nil {
		return fmt.Errorf("boot %s: %w", id, err)
	}
	return nil
}

// Rest shuts a simulator down, then erases it.
func (d *simctl) Rest(ctx context.Context, id string) error {
	if _, err := d.simctl(ctx, "shutdown", id); err != nil && !strings.Contains(err.Error(), "current state: Shutdown") {
		return fmt.Errorf("shut down %s: %w", id, err)
	}
	if _, err := d.simctlLong(ctx, "erase", id); err != nil {
		return fmt.Errorf("erase %s: %w", id, err)
	}
	return nil
}

// Delete removes a simulator.
func (d *simctl) Delete(ctx context.Context, id string) error {
	_, _ = d.simctl(ctx, "shutdown", id)
	_, err := d.simctlLong(ctx, "delete", id)
	return err
}

// Serial is the UDID of a simulator, which simctl and Maestro name it by.
func (d *simctl) Serial(_ context.Context, id string) (string, error) { return id, nil }

// Install puts an .app on a simulator.
func (d *simctl) Install(ctx context.Context, id, app string) error {
	_, err := d.simctlLong(ctx, "install", id, app)
	return err
}

// Grant gives an app the permissions of simctl privacy.
func (d *simctl) Grant(ctx context.Context, id, app string, permissions []string) error {
	if err := appID(app); err != nil {
		return err
	}
	for _, p := range permissions {
		if _, err := d.simctl(ctx, "privacy", id, "grant", p, app); err != nil {
			return err
		}
	}
	return nil
}

// Open launches an app, again when it runs; a development client of Expo gets the server as its
// initial URL, which it loads at once (its deep link would make iOS ask whether to open it), its
// menu kept out of the screen: no sheet the first time, none at launch, no floating button.
func (d *simctl) Open(ctx context.Context, id, app, server string) error {
	if err := appID(app); err != nil {
		return err
	}
	args := []string{"launch", "--terminate-running-process", id, app}
	if server != "" {
		args = append(args, "--initialUrl", server,
			"-EXDevMenuIsOnboardingFinished", "YES", "-EXDevMenuShowsAtLaunch", "NO", "-EXDevMenuShowFloatingActionButton", "NO")
	}
	_, err := d.simctl(ctx, args...)
	return err
}

// Screenshot writes a PNG of the screen.
func (d *simctl) Screenshot(ctx context.Context, id, path string) error {
	_, err := d.simctl(ctx, "io", id, "screenshot", "--type=png", path)
	return err
}

// Logs gives the last lines the processes of an app logged over the last minutes.
func (d *simctl) Logs(ctx context.Context, id, app string, lines int) (string, error) {
	if err := appID(app); err != nil {
		return "", err
	}
	out, err := d.simctl(ctx, "spawn", id, "log", "show", "--last", "5m", "--style", "compact",
		"--predicate", fmt.Sprintf("subsystem BEGINSWITH %q OR process == %q", app, processOf(app)))
	if err != nil {
		return "", err
	}
	all := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n") + "\n", nil
}

// processOf guesses the process of an app from its id: its last part (com.example.app → app).
func processOf(app string) string {
	return app[strings.LastIndex(app, ".")+1:]
}

// Location sets where the simulator is.
func (d *simctl) Location(ctx context.Context, id string, lat, lon float64) error {
	_, err := d.simctl(ctx, "location", id, "set",
		strconv.FormatFloat(lat, 'f', -1, 64)+","+strconv.FormatFloat(lon, 'f', -1, 64))
	return err
}

// Memory of a slim simulator, as simslim measures one: an iPad takes more.
func (d *simctl) Memory(p device.Profile) colonyfile.Memory {
	const gb = colonyfile.Memory(1 << 30)
	if strings.HasPrefix(p.Model, "iPad") {
		return 2 * gb
	}
	return 3 * gb / 2
}

// installed says whether AXe is there.
func (d *simctl) installed() bool {
	if d.axe == "" {
		return false
	}
	_, err := os.Stat(d.axe)
	return err == nil
}
