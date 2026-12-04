// Package device keeps the simulators and emulators of a Mac in pools, by profile, and leases
// them to the environments: erased and booted for a lease, erased and shut down after it, given
// back unused after IdleLease (docs/devices.md). Agents never drive one themselves: Colony
// installs, opens and reads them for them, through a Simulator for the Apple devices and an
// Emulator for the Android ones.
package device

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/hubloo/colony/internal/colonyfile"
)

// Errors of the devices.
var (
	// ErrUnknownProfile is returned when a request names a profile its colony.yaml lacks.
	ErrUnknownProfile = errors.New("UNKNOWN_DEVICE_PROFILE")
	// ErrNotLeased is returned when an environment does not hold the device a request names.
	ErrNotLeased = errors.New("DEVICE_NOT_LEASED")
	// ErrBroken is returned when a device fails to boot, or no longer runs.
	ErrBroken = errors.New("DEVICE_BROKEN")
	// ErrNoPlatform is returned when the Mac runs no device of a platform.
	ErrNoPlatform = errors.New("PLATFORM_UNAVAILABLE")
	// ErrNoDevices is returned when the Mac runs no devices at all.
	ErrNoDevices = errors.New("NO_DEVICES")
	// ErrNameTaken is returned by a driver asked to make a device under the name of another.
	ErrNameTaken = errors.New("DEVICE_NAME_TAKEN")
	// ErrInvalidValue is returned by a driver given a value its tools would read as more than a
	// value: an app id, a scheme or a permission outside their strict patterns.
	ErrInvalidValue = errors.New("INVALID_DEVICE_VALUE")
	// ErrInvalidRequest is returned when a request lacks what its action needs.
	ErrInvalidRequest = errors.New("INVALID_DEVICE_REQUEST")
	// ErrReleased is returned by a lease its environment gave back while it was being made.
	ErrReleased = errors.New("DEVICE_RELEASED")
	// ErrWaitedTooLong is returned when a lease waited for its place longer than the queue lets any
	// run wait.
	ErrWaitedTooLong = errors.New("WAITED_TOO_LONG")
)

// DefaultHardware is the hardware of an Android emulator whose profile names none.
const DefaultHardware = "pixel_7"

// Profile is what a device is: its platform, model and system, and what the environment needs of
// it (permissions, services kept).
type Profile struct {
	Platform string `json:"platform"`
	Model    string `json:"model,omitempty"`
	Runtime  string `json:"runtime,omitempty"`
	Image    string `json:"image,omitempty"`
	// Hardware is the hardware profile of an Android emulator (pixel_9).
	Hardware    string   `json:"hardware,omitempty"`
	Permissions []string `json:"-"`
	Keep        []string `json:"keep,omitempty"`
}

// ProfileOf is the profile of a device of colony.yaml: an Android one without hardware gets
// DefaultHardware, so that a profile naming it and one leaving it out share their pool.
func ProfileOf(d colonyfile.Device) Profile {
	p := Profile{
		Platform: d.Platform, Model: d.Model, Runtime: d.Runtime, Image: d.Image, Hardware: d.Profile,
		Permissions: d.Permissions, Keep: d.Keep,
	}
	if p.Platform == colonyfile.Android && p.Hardware == "" {
		p.Hardware = DefaultHardware
	}
	return p
}

// Pool names the pool of a profile, shared by the repositories wanting the same device:
// ios-iphone-17-ios-26-1, ios-iphone-17-ios-26-1-store-web,
// android-android-36-google-apis-arm64-v8a-pixel-9.
func (p Profile) Pool() string {
	parts := []string{p.Platform}
	switch p.Platform {
	case colonyfile.Android:
		parts = append(parts, strings.TrimPrefix(p.Image, "system-images;"), p.Hardware)
	default:
		keep := slices.Clone(p.Keep)
		slices.Sort(keep)
		parts = append(append(parts, p.Model, p.Runtime), keep...)
	}
	return slug(strings.Join(parts, "-"))
}

// slug is a value in lowercase letters and digits, its other characters as one dash.
func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
			continue
		}
		dash = true
	}
	return b.String()
}

// Driver drives the devices of one platform. Every call to its tools is bounded in time.
type Driver interface {
	Screen
	// Create makes a device of a profile named name, shut down, and gives its id; a name another
	// device has is refused (ErrNameTaken), never replaced.
	Create(ctx context.Context, p Profile, name string) (string, error)
	// Ready erases a device, boots it as its profile wants and waits until it is up.
	Ready(ctx context.Context, id string, p Profile) error
	// Rest erases a device and shuts it down.
	Rest(ctx context.Context, id string) error
	// Delete removes a device for good.
	Delete(ctx context.Context, id string) error
	// Forget removes, by its name, what a Create may have left, made or half made, the service
	// having stopped or the call having failed before it gave an id: nothing when there is nothing.
	Forget(ctx context.Context, name string) error
	// Serial is the name the tools of the platform give a booted device: what a command run on it
	// gets as COLONY_DEVICE.
	Serial(ctx context.Context, id string) (string, error)
	// Install puts an app (an .app folder, an .apk) on a booted device.
	Install(ctx context.Context, id, app string) error
	// Grant gives an app the permissions of a profile.
	Grant(ctx context.Context, id, appID string, permissions []string) error
	// Open launches an app; a development client of Expo loads the JavaScript server at server.
	Open(ctx context.Context, id, appID, server string) error
	// Screenshot writes a PNG of the screen at path.
	Screenshot(ctx context.Context, id, path string) error
	// Logs gives the last lines of the logs of an app.
	Logs(ctx context.Context, id, appID string, lines int) (string, error)
	// Location sets where the device is.
	Location(ctx context.Context, id string, lat, lon float64) error
	// Memory is what a booted device of a profile takes.
	Memory(p Profile) colonyfile.Memory
}

// Simulator drives the Apple simulators of the Mac.
type Simulator interface {
	Driver
}

// Emulator drives the Android emulators of the Mac, whose apps reach the ports of the Mac only once
// they are forwarded.
type Emulator interface {
	Driver
	// Forward has the ports of the Mac reached at the same ports of the loopback of a device.
	Forward(ctx context.Context, id string, ports []int) error
}

// Exec runs a program and gives its output; an exit other than 0 is an error holding it.
type Exec func(ctx context.Context, name string, args ...string) (string, error)
