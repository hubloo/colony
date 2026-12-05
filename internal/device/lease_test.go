package device_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// seen is a writer telling once what it was written holds a text.
type seen struct {
	mu   sync.Mutex
	text strings.Builder
	want string
	told chan struct{}
	once sync.Once
}

func seeing(want string) *seen { return &seen{want: want, told: make(chan struct{})} }

func (w *seen) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.text.Write(p)
	if strings.Contains(w.text.String(), w.want) {
		w.once.Do(func() { close(w.told) })
	}
	return len(p), nil
}

func (s serviceRig) ask(ctx context.Context, req device.Request, out io.Writer) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := s.devices.Do(ctx, s.env, s.file, req, out)
		done <- err
	}()
	return done
}

func TestALeaseGoesOnInTheServiceBeyondItsRequest(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.apps.block, s.apps.building = make(chan struct{}), make(chan struct{}, 4)

	_, err := s.devices.Do(t.Context(), s.env, s.file, device.Request{Action: device.ActionLease, Name: "iphone", Wait: time.Millisecond}, io.Discard)
	require.ErrorIs(t, err, device.ErrGoesOn)
	assert.Equal(t, cli.ExitGaveUp, device.ExitCode(err))
	assert.Contains(t, err.Error(), "iphone: still being leased (")
	assert.Contains(t, err.Error(), "), it keeps its place → colony device lease iphone follows it again")
	within(t, s.apps.building, "the build of its app, its request gone")

	ctx, cancel := context.WithCancel(t.Context())
	stopped := s.ask(ctx, device.Request{Action: device.ActionLease, Name: "iphone"}, io.Discard)
	cancel()
	require.ErrorIs(t, <-stopped, context.Canceled, "a caller that leaves stops following")

	close(s.apps.block)
	device.Settle(s.devices)
	answer, err := s.do(t, device.Request{Action: device.ActionLease, Name: "iphone"})
	require.NoError(t, err)
	assert.Contains(t, answer, "iphone: colony-ios-iphone-17-ios-26-1-store-1 leased in ", "the end of the lease no request was given")
	builds, _ := s.apps.built()
	assert.Len(t, builds, 1, "one lease, which went on alone")
	d, err := s.pool.Leased(t.Context(), "env-1", "iphone")
	require.NoError(t, err)
	assert.True(t, d.Kept, "kept, though no request followed it to its end")

	_, err = s.do(t, device.Request{Action: device.ActionLease, Name: "iphone"})
	require.NoError(t, err)
	builds, _ = s.apps.built()
	assert.Len(t, builds, 2, "its end given, a lease asked again installs the app again")
}

func TestTheEndOfALeaseNoRequestWasGivenIsKeptForAWhile(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.apps.block = make(chan struct{})
	_, err := s.devices.Do(t.Context(), s.env, s.file, device.Request{Action: device.ActionReinstall, Name: "iphone", Wait: time.Millisecond}, io.Discard)
	require.ErrorIs(t, err, device.ErrNotLeased, "a new install of a device the environment does not hold")

	s.apps.err = errors.New("BUILD_FAILED")
	_, err = s.devices.Do(t.Context(), s.env, s.file, device.Request{Action: device.ActionLease, Name: "iphone", Wait: time.Millisecond}, io.Discard)
	require.ErrorIs(t, err, device.ErrGoesOn)
	close(s.apps.block)
	device.Settle(s.devices)
	s.clock.Add(device.KeepEnded + time.Minute)
	s.apps.err = nil

	_, err = s.do(t, device.Request{Action: device.ActionLease, Name: "iphone"})
	require.NoError(t, err, "the failure of a lease ended long ago is not given")
	assert.Equal(t, 1, s.drv.count("rest UDID-1"), "the device whose app failed went back")
}

func TestEveryRequestForADeviceJoinsItsLease(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.apps.block, s.apps.building = make(chan struct{}), make(chan struct{}, 4)
	joined := make(chan struct{}, 1)
	device.OnJoin(s.devices, joined)

	leased := s.ask(t.Context(), device.Request{Action: device.ActionLease, Name: "iphone"}, io.Discard)
	within(t, s.apps.building, "the build of the app of the lease")
	reinstalled := s.ask(t.Context(), device.Request{Action: device.ActionReinstall, Name: "iphone"}, io.Discard)
	within(t, joined, "the new install joining the lease")
	running, end := make(chan struct{}), make(chan struct{})
	over := s.onDevice(t, running, end)
	within(t, joined, "the run joining the lease")
	close(s.apps.block)

	require.NoError(t, <-leased)
	require.NoError(t, <-reinstalled)
	within(t, running, "the run")
	close(end)
	within(t, over, "the end of the run")
	builds, _ := s.apps.built()
	assert.Equal(t, []string{"app-ios"}, builds, "one build, never replaced by another")
	assert.Equal(t, 1, s.drv.count("install UDID-1"))
	assert.Equal(t, 0, s.drv.count("rest"), "never handed back under a request")
	d, err := s.pool.Leased(t.Context(), "env-1", "iphone")
	require.NoError(t, err)
	assert.True(t, d.Kept)
}

func TestTwoDevicesOfAPlatformShareTheBuildOfItsApp(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.apps.block, s.apps.building = make(chan struct{}), make(chan struct{}, 4)

	iphone := s.ask(t.Context(), device.Request{Action: device.ActionLease, Name: "iphone"}, io.Discard)
	within(t, s.apps.building, "the build for the iphone")
	waiting := seeing("[colony: app-ios is being built for another device of env-1: waiting for it]")
	ipad := s.ask(t.Context(), device.Request{Action: device.ActionLease, Name: "ipad"}, waiting)
	within(t, waiting.told, "the ipad waiting for the build of the iphone")
	close(s.apps.block)

	require.NoError(t, <-iphone)
	require.NoError(t, <-ipad)
	builds, _ := s.apps.built()
	assert.Equal(t, []string{"app-ios"}, builds)
	assert.Equal(t, 2, s.drv.count("install"), "on each device")
}

func TestAReleaseStopsTheLeasesOfItsEnvironmentAndWaitsForThem(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.apps.block, s.apps.building = make(chan struct{}), make(chan struct{}, 4)
	leased := s.ask(t.Context(), device.Request{Action: device.ActionLease, Name: "iphone"}, io.Discard)
	within(t, s.apps.building, "the build of the app, the device booted")

	require.NoError(t, s.devices.Release(t.Context(), "env-1"))

	_, stopped := s.apps.built()
	assert.Equal(t, 1, stopped, "its build stopped before the release returned")
	require.ErrorIs(t, <-leased, device.ErrReleased)
	assert.Equal(t, 1, s.drv.count("rest UDID-1"))
	assert.Equal(t, 0, s.drv.count("install"))
	_, err := s.pool.Leased(t.Context(), "env-1", "iphone")
	require.ErrorIs(t, err, device.ErrNotLeased)
	answer, err := s.do(t, device.Request{Action: device.ActionRelease})
	require.NoError(t, err)
	assert.Equal(t, "nothing to release\n", answer)
}

func TestTheLeasesStopWithTheService(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	s.apps.block, s.apps.building = make(chan struct{}), make(chan struct{}, 4)
	_, err := s.devices.Do(t.Context(), s.env, s.file, device.Request{Action: device.ActionLease, Name: "iphone", Wait: time.Millisecond}, io.Discard)
	require.ErrorIs(t, err, device.ErrGoesOn)
	within(t, s.apps.building, "the build")

	require.NoError(t, s.devices.Close(t.Context()))

	_, stopped := s.apps.built()
	assert.Equal(t, 1, stopped)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.NoError(t, s.devices.Close(ctx), "nothing left to wait for")
	_, err = s.do(t, device.Request{Action: device.ActionLease, Name: "iphone"})
	require.ErrorIs(t, err, context.Canceled, "no lease once the service stops")
}

func TestARunStoppedKeepsNothingOfItsDevice(t *testing.T) {
	t.Parallel()
	s := newServiceRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	err := device.OnDevice(ctx, s.devices, s.env, s.file, io.Discard, "test:e2e", s.file.Commands["test:e2e"], "",
		func([]string) (bool, error) {
			cancel()
			return true, context.Canceled
		})
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 0, s.drv.count("shot"), "replaced or stopped: it did not fail on the device")
}
