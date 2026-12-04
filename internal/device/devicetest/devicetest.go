// Package devicetest holds the contract suites of the devices: every implementation of
// device.Driver runs Run, every implementation of device.Registry runs RunRegistry.
package devicetest

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/device"
)

// Rig is a driver on fake tools, as the suite drives it.
type Rig struct {
	Driver device.Driver
	// Profile is a profile of the platform of the driver.
	Profile device.Profile
	// App is an app the driver installs (an .app folder, an .apk), of id AppID.
	App   string
	AppID string
	// Hang has every tool stop answering from now on, until the call is cut short.
	Hang func()
}

// Run checks a driver against the contract of device.Driver; newRig makes one on fake tools, its
// calls bounded by timeouts.
func Run(t *testing.T, newRig func(t *testing.T, timeouts device.Timeouts) Rig) {
	t.Helper()
	t.Run("a device lives from its making to its deletion", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, device.Timeouts{})
		d, ctx := r.Driver, t.Context()
		id, err := d.Create(ctx, r.Profile, "colony-contract-1")
		require.NoError(t, err)
		require.NotEmpty(t, id)
		require.NoError(t, d.Ready(ctx, id, r.Profile))
		serial, err := d.Serial(ctx, id)
		require.NoError(t, err)
		assert.NotEmpty(t, serial, "what its tools name it")
		require.NoError(t, d.Install(ctx, id, r.App))
		require.NoError(t, d.Grant(ctx, id, r.AppID, r.Profile.Permissions))
		require.NoError(t, d.Open(ctx, id, r.AppID, ""))
		require.NoError(t, d.Open(ctx, id, r.AppID, "http://127.0.0.1:20001"))
		require.NoError(t, d.Screenshot(ctx, id, filepath.Join(t.TempDir(), "shot.png")))
		_, err = d.Logs(ctx, id, r.AppID, 5)
		require.NoError(t, err)
		require.NoError(t, d.Location(ctx, id, 48.85, 2.35))
		elements, err := d.Elements(ctx, id)
		require.NoError(t, err)
		assert.NotEmpty(t, elements, "the fake screen shows something")
		require.NoError(t, d.TapAt(ctx, id, 10, 10))
		require.NoError(t, d.Type(ctx, id, "hello world"))
		require.NoError(t, d.Swipe(ctx, id, device.SwipeUp))
		require.NoError(t, d.Press(ctx, id, device.ButtonHome))
		require.NoError(t, d.Press(ctx, id, device.ButtonBack))
		assert.Positive(t, d.Memory(r.Profile))
		require.NoError(t, d.Rest(ctx, id))
		require.NoError(t, d.Delete(ctx, id))
		require.NoError(t, d.Forget(ctx, "colony-contract-never-made"), "nothing to forget is nothing")
	})

	t.Run("a call to a tool that stops answering is cut short at its bound", func(t *testing.T) {
		t.Parallel()
		bound := 30 * time.Millisecond
		r := newRig(t, device.Timeouts{Call: bound, Boot: 2 * bound, Long: 2 * bound})
		d, ctx := r.Driver, t.Context()
		id, err := d.Create(ctx, r.Profile, "colony-contract-1")
		require.NoError(t, err)
		require.NoError(t, d.Ready(ctx, id, r.Profile))
		r.Hang()
		start := time.Now()
		for name, call := range map[string]func() error{
			"create":     func() error { _, err := d.Create(ctx, r.Profile, "colony-contract-2"); return err },
			"ready":      func() error { return d.Ready(ctx, id, r.Profile) },
			"install":    func() error { return d.Install(ctx, id, r.App) },
			"grant":      func() error { return d.Grant(ctx, id, r.AppID, []string{"location"}) },
			"open":       func() error { return d.Open(ctx, id, r.AppID, "") },
			"screenshot": func() error { return d.Screenshot(ctx, id, filepath.Join(t.TempDir(), "shot.png")) },
			"logs":       func() error { _, err := d.Logs(ctx, id, r.AppID, 5); return err },
			"location":   func() error { return d.Location(ctx, id, 1, 2) },
			"elements":   func() error { _, err := d.Elements(ctx, id); return err },
			"tap":        func() error { return d.TapAt(ctx, id, 1, 2) },
			"type":       func() error { return d.Type(ctx, id, "x") },
			"swipe":      func() error { return d.Swipe(ctx, id, device.SwipeDown) },
			"press":      func() error { return d.Press(ctx, id, device.ButtonHome) },
			"rest":       func() error { return d.Rest(ctx, id) },
			"delete":     func() error { return d.Delete(ctx, id) },
		} {
			require.ErrorIs(t, call(), context.DeadlineExceeded, name)
		}
		assert.Less(t, time.Since(start), 30*time.Second, "each call within its bound, never the wait of a tool")
	})

	t.Run("a value its tools would read as more than a value is refused", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, device.Timeouts{})
		d, ctx := r.Driver, t.Context()
		id, err := d.Create(ctx, r.Profile, "colony-contract-1")
		require.NoError(t, err)
		require.NoError(t, d.Ready(ctx, id, r.Profile))
		for _, app := range []string{"com.example.app;reboot", "com.example.app' && reboot '", ""} {
			require.ErrorIs(t, d.Grant(ctx, id, app, nil), device.ErrInvalidValue, app)
			require.ErrorIs(t, d.Open(ctx, id, app, ""), device.ErrInvalidValue, app)
			_, err := d.Logs(ctx, id, app, 5)
			require.ErrorIs(t, err, device.ErrInvalidValue, app)
		}
	})

	t.Run("a gesture or a button there is not is refused", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, device.Timeouts{})
		d, ctx := r.Driver, t.Context()
		id, err := d.Create(ctx, r.Profile, "colony-contract-1")
		require.NoError(t, err)
		require.NoError(t, d.Ready(ctx, id, r.Profile))
		require.ErrorIs(t, d.Swipe(ctx, id, "sideways"), device.ErrNoControl)
		require.ErrorIs(t, d.Press(ctx, id, "power"), device.ErrNoControl)
	})
}

// RunRegistry checks a registry against the contract of device.Registry; newRegistry makes an
// empty one.
func RunRegistry(t *testing.T, newRegistry func(t *testing.T) device.Registry) {
	t.Helper()
	leased := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	devices := []device.Device{
		{ID: "UDID-1", Name: "colony-ios-1", Platform: "ios", Pool: "ios/iphone-17/ios-26-1", State: device.StateFree},
		{
			ID: "UDID-2", Name: "colony-ios-2", Platform: "ios", Pool: "ios/iphone-17/ios-26-1", State: device.StateLeased,
			Env: "env-1", As: "iphone", Lease: "lease-1", Leased: leased, Used: leased.Add(time.Minute),
		},
	}

	t.Run("nothing kept yet is no device", func(t *testing.T) {
		t.Parallel()
		got, err := newRegistry(t).Load(t.Context())
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("the devices saved are those loaded", func(t *testing.T) {
		t.Parallel()
		r := newRegistry(t)
		require.NoError(t, r.Save(t.Context(), devices))
		got, err := r.Load(t.Context())
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, devices[0], got[0])
		assert.Equal(t, devices[1].Lease, got[1].Lease)
		assert.True(t, devices[1].Leased.Equal(got[1].Leased))
		assert.True(t, devices[1].Used.Equal(got[1].Used))
	})

	t.Run("a save replaces the devices whole", func(t *testing.T) {
		t.Parallel()
		r := newRegistry(t)
		require.NoError(t, r.Save(t.Context(), devices))
		require.NoError(t, r.Save(t.Context(), devices[1:]))
		got, err := r.Load(t.Context())
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "UDID-2", got[0].ID)
		require.NoError(t, r.Save(t.Context(), nil))
		got, err = r.Load(t.Context())
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}
