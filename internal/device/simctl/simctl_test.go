package simctl_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/device/devicetest"
	"github.com/hubloo/colony/internal/device/simctl"
)

// An alert of iOS asking for the location, as AXe describes it: the app behind, the alert, its
// buttons and its scroll bars, an icon of another page of the home screen, and a row below the
// screen.
const axeAlert = `[{"type":"Application","AXLabel":" ","AXUniqueId":null,"AXValue":null,"frame":{"x":0,"y":0,"width":390,"height":844},"children":[
 {"type":"Group","AXLabel":null,"AXUniqueId":null,"AXValue":null,"frame":{"x":0,"y":0,"width":390,"height":844},"children":[
  {"type":"StaticText","AXLabel":"17:17","AXUniqueId":null,"AXValue":null,"frame":{"x":43,"y":15,"width":40,"height":20}},
  {"type":"Button","AXLabel":"Maps","AXUniqueId":"Maps","AXValue":null,"frame":{"x":0,"y":0,"width":0,"height":0}},
  {"type":"Button","AXLabel":"Weather","AXUniqueId":"Weather","AXValue":null,"frame":{"x":420,"y":100,"width":64,"height":64}},
  {"type":"Cell","AXLabel":"Row 40","AXUniqueId":null,"AXValue":null,"frame":{"x":0,"y":1700,"width":390,"height":44}},
  {"type":"Button","AXLabel":"Maintenance","AXUniqueId":"maintenance-tab","AXValue":null,"frame":{"x":100,"y":780,"width":80,"height":40}},
  {"type":"TextField","AXLabel":"Email","AXUniqueId":"login-email-input","AXValue":"rider@example.test","frame":{"x":20,"y":200,"width":350,"height":44}}]},
 {"type":"Sheet","AXLabel":"Allow “Maps” to use your location?","AXUniqueId":null,"AXValue":null,"frame":{"x":35,"y":245,"width":320,"height":366},"children":[
  {"type":"Slider","AXLabel":"Vertical scroll bar, 1 page","AXUniqueId":null,"AXValue":null,"frame":{"x":322,"y":245,"width":30,"height":174}},
  {"type":"Button","AXLabel":"Allow Once","AXUniqueId":null,"AXValue":null,"frame":{"x":51,"y":435,"width":288,"height":48}},
  {"type":"Button","AXLabel":"Don’t Allow","AXUniqueId":null,"AXValue":null,"frame":{"x":51,"y":547,"width":288,"height":48}}]}]}]`

// The simulators simctl lists: two of a name a create cut short left, one of another.
const simulators = `{"devices": {
 "com.apple.CoreSimulator.SimRuntime.iOS-26-1": [
  {"udid": "UDID-8", "name": "colony-ios-2", "state": "Shutdown"},
  {"udid": "UDID-9", "name": "colony-ios-1", "state": "Shutdown"}],
 "com.apple.CoreSimulator.SimRuntime.iOS-26-2": [
  {"udid": "UDID-10", "name": "colony-ios-2", "state": "Shutdown"}]}}`

// tools answers as xcrun simctl, simslim and AXe do, noting each call; hung, it answers nothing
// until the call is cut short.
type tools struct {
	mu    sync.Mutex
	calls []string
	hung  bool
	// cold has the next call to AXe time out as on a simulator just booted.
	cold bool
	axe  string
}

func (f *tools) exec(ctx context.Context, name string, args ...string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, filepath.Base(name)+" "+strings.Join(args, " "))
	hung, cold := f.hung, f.cold && name == f.axe
	if cold {
		f.cold = false
	}
	f.mu.Unlock()
	if hung {
		<-ctx.Done()
		return "", ctx.Err()
	}
	switch {
	case cold:
		return "", errors.New("axe: Error: Timed out creating the simulator remote automation session")
	case name == "xcrun" && len(args) > 1 && args[1] == "create":
		return "UDID-1\n", nil
	case name == "xcrun" && len(args) > 1 && args[1] == "spawn":
		return "line 1\nline 2\nline 3\n", nil
	case name == "xcrun" && len(args) > 1 && args[1] == "list":
		return simulators, nil
	case name == f.axe && args[0] == "describe-ui":
		return axeAlert, nil
	}
	return "", nil
}

func (f *tools) took() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func newDriver(t *testing.T, timeouts device.Timeouts) (device.Simulator, *tools) {
	t.Helper()
	axe := filepath.Join(t.TempDir(), "axe")
	require.NoError(t, os.WriteFile(axe, []byte("#!/bin/sh\n"), 0o700)) //nolint:gosec // a program the test names
	f := &tools{axe: axe}
	return simctl.New(simctl.Config{Exec: f.exec, Simslim: "/tools/bin/simslim", AXe: axe, Timeouts: timeouts}), f
}

var iphone = device.Profile{Platform: "ios", Model: "iPhone 17", Runtime: "iOS 26.1", Keep: []string{"store", "web"}, Permissions: []string{"location"}}

func TestTheSimulatorsKeepTheContractOfADriver(t *testing.T) {
	t.Parallel()
	devicetest.Run(t, func(t *testing.T, timeouts device.Timeouts) devicetest.Rig {
		t.Helper()
		d, f := newDriver(t, timeouts)
		return devicetest.Rig{
			Driver: d, Profile: iphone, App: "/w/build/App.app", AppID: "com.example.app",
			Hang: func() { f.mu.Lock(); f.hung = true; f.mu.Unlock() },
		}
	})
}

func TestASimulatorIsMadeBootedSlimAndRested(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	ctx := t.Context()
	id, err := d.Create(ctx, iphone, "colony-ios-1")
	require.NoError(t, err)
	assert.Equal(t, "UDID-1", id)
	require.NoError(t, d.Ready(ctx, id, iphone))
	serial, err := d.Serial(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "UDID-1", serial, "simctl and Maestro name a simulator by its UDID")
	require.NoError(t, d.Install(ctx, id, "/w/App.app"))
	require.NoError(t, d.Grant(ctx, id, "com.example.app", []string{"location", "photos"}))
	require.NoError(t, d.Open(ctx, id, "com.example.app", "http://127.0.0.1:20001"))
	require.NoError(t, d.Location(ctx, id, 48.85, 2.35))
	logs, err := d.Logs(ctx, id, "com.example.app", 2)
	require.NoError(t, err)
	assert.Equal(t, "line 2\nline 3\n", logs, "the last lines")
	require.NoError(t, d.Delete(ctx, id))
	assert.Equal(t, []string{
		"xcrun simctl create colony-ios-1 iPhone 17 com.apple.CoreSimulator.SimRuntime.iOS-26-1",
		"xcrun simctl shutdown UDID-1",
		"xcrun simctl erase UDID-1",
		"simslim on UDID-1 --except store,web",
		"xcrun simctl bootstatus UDID-1 -b",
		"xcrun simctl install UDID-1 /w/App.app",
		"xcrun simctl privacy UDID-1 grant location com.example.app",
		"xcrun simctl privacy UDID-1 grant photos com.example.app",
		"xcrun simctl launch --terminate-running-process UDID-1 com.example.app --initialUrl http://127.0.0.1:20001 " +
			"-EXDevMenuIsOnboardingFinished YES -EXDevMenuShowsAtLaunch NO -EXDevMenuShowFloatingActionButton NO",
		"xcrun simctl location UDID-1 set 48.85,2.35",
		`xcrun simctl spawn UDID-1 log show --last 5m --style compact --predicate subsystem BEGINSWITH "com.example.app" OR process == "app"`,
		"xcrun simctl shutdown UDID-1",
		"xcrun simctl delete UDID-1",
	}, f.took())
	assert.Equal(t, int64(2<<30), int64(d.Memory(device.Profile{Model: "iPad Pro 13-inch (M4)"})), "an iPad takes more")
	assert.Equal(t, int64(3<<29), int64(d.Memory(iphone)))
}

func TestASimulatorAlreadyShutDownRests(t *testing.T) {
	t.Parallel()
	calls := 0
	exec := func(_ context.Context, _ string, args ...string) (string, error) {
		calls++
		if args[1] == "shutdown" {
			return "", errors.New("Unable to shutdown device in current state: Shutdown")
		}
		return "", nil
	}
	d := simctl.New(simctl.Config{Exec: exec})
	require.NoError(t, d.Rest(t.Context(), "UDID-1"))
	assert.Equal(t, 2, calls, "then erased")

	failing := func(_ context.Context, _ string, args ...string) (string, error) {
		return "", errors.New(args[1] + " failed")
	}
	require.ErrorContains(t, simctl.New(simctl.Config{Exec: failing}).Rest(t.Context(), "UDID-1"), "shut down UDID-1")
	require.ErrorContains(t, simctl.New(simctl.Config{Exec: failing}).Ready(t.Context(), "UDID-1", iphone), "shut down UDID-1")
}

func TestASimulatorNotSlimmedOrBootedFails(t *testing.T) {
	t.Parallel()
	for failing, want := range map[string]string{"simslim": "slim UDID-1", "bootstatus": "boot UDID-1", "erase": "erase UDID-1"} {
		exec := func(_ context.Context, name string, args ...string) (string, error) {
			if filepath.Base(name) == failing || (len(args) > 1 && args[1] == failing) {
				return "", errors.New("failed")
			}
			return "", nil
		}
		err := simctl.New(simctl.Config{Exec: exec, Simslim: "/tools/bin/simslim"}).Ready(t.Context(), "UDID-1", device.Profile{})
		require.ErrorContains(t, err, want)
	}
	failing := func(context.Context, string, ...string) (string, error) { return "", errors.New("failed") }
	_, err := simctl.New(simctl.Config{Exec: failing}).Create(t.Context(), iphone, "colony-ios-1")
	require.Error(t, err)
	_, err = simctl.New(simctl.Config{Exec: failing}).Logs(t.Context(), "UDID-1", "com.example.app", 5)
	require.Error(t, err)
	require.Error(t, simctl.New(simctl.Config{Exec: failing}).Grant(t.Context(), "UDID-1", "com.example.app", []string{"location"}))
}

func TestTheScreenOfASimulatorIsWhatAPersonSees(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	f.cold = true
	elements, err := d.Elements(t.Context(), "UDID-1")
	require.NoError(t, err, "asked again once its automation session is up")
	var lines []string
	for _, e := range elements {
		lines = append(lines, e.String())
	}
	assert.Equal(t, []string{
		`StaticText "17:17" at 63,25`,
		`Button "Maintenance" id=maintenance-tab at 140,800`,
		`TextField "Email" id=login-email-input value="rider@example.test" at 195,222`,
		`Sheet "Allow “Maps” to use your location?" at 195,428`,
		`Button "Allow Once" at 195,459`,
		`Button "Don’t Allow" at 195,571`,
	}, lines, "no scroll bar, no group without a label, nothing off the screen nor without a size, nor the application")
	assert.Equal(t, []string{"axe describe-ui --udid UDID-1", "axe describe-ui --udid UDID-1"}, f.took())
}

func TestASimulatorIsDrivenThroughAXe(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	ctx := t.Context()
	require.NoError(t, d.TapAt(ctx, "UDID", 195, 571.33))
	require.NoError(t, d.Type(ctx, "UDID", "-424242 ok"))
	require.NoError(t, d.Swipe(ctx, "UDID", device.SwipeUp))
	require.NoError(t, d.Press(ctx, "UDID", device.ButtonBack))
	require.NoError(t, d.Press(ctx, "UDID", device.ButtonHome))
	require.NoError(t, d.Screenshot(ctx, "UDID", "/private/shot.png"))
	assert.Equal(t, []string{
		"axe tap -x 195.0 -y 571.3 --udid UDID",
		"axe type --udid UDID -- -424242 ok",
		"axe describe-ui --udid UDID", "axe swipe --start-x 195.0 --start-y 633.0 --end-x 195.0 --end-y 211.0 --udid UDID",
		"axe gesture swipe-from-left-edge --udid UDID",
		"axe button home --udid UDID",
		"xcrun simctl io UDID screenshot --type=png /private/shot.png",
	}, f.took())
}

func TestASimulatorWithoutAXeSaysHowToGetIt(t *testing.T) {
	t.Parallel()
	f := &tools{}
	for _, axe := range []string{"", filepath.Join(t.TempDir(), "axe")} {
		d := simctl.New(simctl.Config{Exec: f.exec, AXe: axe})
		_, err := d.Elements(t.Context(), "UDID")
		require.ErrorIs(t, err, device.ErrNoControl)
		assert.Contains(t, err.Error(), "colony doctor --fix")
		require.ErrorIs(t, d.TapAt(t.Context(), "UDID", 1, 1), device.ErrNoControl)
	}
	assert.Empty(t, f.took(), "nothing run")
}

func TestAScreenAXeCannotTellIsAnError(t *testing.T) {
	t.Parallel()
	for out, want := range map[string]error{"not json": nil, "[]": device.ErrNoControl} {
		axe := filepath.Join(t.TempDir(), "axe")
		require.NoError(t, os.WriteFile(axe, nil, 0o600))
		exec := func(context.Context, string, ...string) (string, error) { return out, nil }
		d := simctl.New(simctl.Config{Exec: exec, AXe: axe})
		_, err := d.Elements(t.Context(), "UDID")
		require.Error(t, err, out)
		require.Error(t, d.Swipe(t.Context(), "UDID", device.SwipeUp), out)
		if want != nil {
			require.ErrorIs(t, err, want, out)
		}
	}
}

func TestRuntimeIdentifiers(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "com.apple.CoreSimulator.SimRuntime.iOS-26-1", simctl.Runtime("iOS 26.1"))
}

func TestTheSimulatorsRunWhereTheMacHasSimslim(t *testing.T) {
	t.Parallel()
	simslim := filepath.Join(t.TempDir(), "simslim")
	_, ok := simctl.Detect(nil, simslim, "", device.Timeouts{})
	assert.False(t, ok, "no simslim")
	require.NoError(t, os.WriteFile(simslim, nil, 0o600))
	d, ok := simctl.Detect(nil, simslim, "", device.Timeouts{})
	require.True(t, ok)
	serial, err := d.Serial(t.Context(), "UDID-1")
	require.NoError(t, err)
	assert.Equal(t, "UDID-1", serial)
}

func TestWhatACreateCutShortLeftIsForgottenByItsName(t *testing.T) {
	t.Parallel()
	d, f := newDriver(t, device.Timeouts{})
	require.NoError(t, d.Forget(t.Context(), "colony-ios-2"))
	calls := f.took()
	assert.Equal(t, "xcrun simctl list --json devices", calls[0])
	assert.ElementsMatch(t, []string{"xcrun simctl delete UDID-8", "xcrun simctl delete UDID-10"}, deletes(calls),
		"every simulator of the name, whatever its runtime, and no other")

	failing := func(_ context.Context, _ string, args ...string) (string, error) {
		switch args[1] {
		case "create":
			return "", errors.New("timed out")
		case "list":
			return simulators, nil
		}
		return "", nil
	}
	var deleted []string
	recording := func(ctx context.Context, name string, args ...string) (string, error) {
		if args[1] == "delete" {
			deleted = append(deleted, args[2])
		}
		return failing(ctx, name, args...)
	}
	_, err := simctl.New(simctl.Config{Exec: recording}).Create(t.Context(), iphone, "colony-ios-1")
	require.Error(t, err)
	assert.Equal(t, []string{"UDID-9"}, deleted, "a create that failed leaves no simulator")

	for out, want := range map[string]string{"not json": "list the simulators", "": "list the simulators"} {
		exec := func(context.Context, string, ...string) (string, error) { return out, nil }
		require.ErrorContains(t, simctl.New(simctl.Config{Exec: exec}).Forget(t.Context(), "colony-ios-1"), want)
	}
	listFails := func(context.Context, string, ...string) (string, error) { return "", errors.New("failed") }
	require.Error(t, simctl.New(simctl.Config{Exec: listFails}).Forget(t.Context(), "colony-ios-1"))
	deleteFails := func(_ context.Context, _ string, args ...string) (string, error) {
		if args[1] == "list" {
			return simulators, nil
		}
		return "", errors.New("failed")
	}
	require.Error(t, simctl.New(simctl.Config{Exec: deleteFails}).Forget(t.Context(), "colony-ios-1"))
}

func deletes(calls []string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, "xcrun simctl delete ") {
			out = append(out, c)
		}
	}
	return out
}
