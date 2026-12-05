package device_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/device/files"
)

func TestALeaseGivesAnErasedBootedDeviceOfItsPool(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{MaxBooted: 2})
	ctx := t.Context()

	d, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	assert.Equal(t, "UDID-1", d.ID)
	assert.Equal(t, "colony-ios-iphone-17-ios-26-1-store-web-1", d.Name, "the services kept make another pool")
	assert.Equal(t, iphonePool, d.Pool)
	assert.Equal(t, device.StateLeased, d.State)
	assert.Equal(t, []string{"create colony-ios-iphone-17-ios-26-1-store-web-1 UDID-1", "ready UDID-1 web,store"}, r.drv.calls)
	assert.Equal(t, 1, r.queue.holding(), "its memory is held in the queue")

	again, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	assert.Equal(t, d.ID, again.ID, "held already: the same")
	assert.Equal(t, d.Lease, again.Lease, "the same lease")
	assert.Equal(t, 1, r.drv.count("ready"))

	other, _, err := r.pool.Lease(ctx, "env-2", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	assert.Equal(t, "UDID-2", other.ID, "the first is leased: a second made")

	released, err := r.pool.Release(ctx, "env-1", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"iphone"}, released)
	assert.Equal(t, 1, r.drv.count("rest UDID-1"))
	assert.Equal(t, 1, r.queue.holding(), "its place in the queue given back")
	_, err = r.pool.Leased(ctx, "env-1", "iphone")
	require.ErrorIs(t, err, device.ErrNotLeased)

	third, _, err := r.pool.Lease(ctx, "env-3", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	assert.Equal(t, "UDID-1", third.ID, "a free one of the pool before a new one")
	assert.NotEqual(t, d.Lease, third.Lease, "a lease of its own")
	assert.Equal(t, 2, r.drv.made)
	assert.Len(t, r.list(t), 2)
}

func TestAFullPoolWaitsForADeviceToComeBack(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{MaxBooted: 4, Pools: map[string]int{"iphone": 1}})
	ctx := t.Context()
	first, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)

	waiting := make(chan struct{}, 1)
	device.OnWait(r.pool, waiting)
	got := make(chan device.Device, 1)
	go func() {
		d, _, err := r.pool.Lease(ctx, "env-2", "acme/app", "iphone", iphone, true)
		assert.NoError(t, err, "it waits instead of refusing")
		got <- d
	}()
	within(t, waiting, "the wait of the second lease")
	assert.Equal(t, 1, r.queue.holding(), "it waits for its pool holding no place in the queue")
	_, err = r.pool.Release(ctx, "env-1", "iphone")
	require.NoError(t, err)
	select {
	case d := <-got:
		assert.Equal(t, first.ID, d.ID, "the device that came back")
		assert.Equal(t, "env-2", d.Env)
	case <-time.After(10 * time.Second):
		t.Fatal("the lease waiting for its pool never got the device")
	}
	assert.Equal(t, 1, r.drv.made, "its pool keeps one device: none made")
}

func TestAWaitForAPlaceGivesUpAsTheQueueDoes(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{Pools: map[string]int{"iphone": 1}})
	pool := device.NewPool(device.PoolConfig{
		Registry: r.registry, Simulator: simulator{r.drv}, Queue: r.queue, Now: r.clock.Now,
		Settings: device.Settings{Pools: map[string]int{"iphone": 1}}, Wait: 20 * time.Millisecond,
	})
	ctx := t.Context()
	_, _, err := pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)

	_, _, err = pool.Lease(ctx, "env-2", "acme/app", "iphone", iphone, true)
	require.ErrorIs(t, err, device.ErrWaitedTooLong, "the pool full past the wait of the queue")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, 1, r.queue.holding(), "the place it waited with given back")

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, _, err = pool.Lease(cancelled, "env-2", "acme/app", "iphone", iphone, true)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotErrorIs(t, err, device.ErrWaitedTooLong, "ended by its caller: no wait given up")
}

func TestTheDevicesBootedAtOnceAreBounded(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{MaxBooted: 1})
	ctx := t.Context()
	_, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	_, _, err = r.pool.Lease(short, "env-2", "acme/app", "iphone", iphone, true)
	require.ErrorIs(t, err, context.DeadlineExceeded, "it waits for a place")

	waiting := make(chan struct{}, 1)
	device.OnWait(r.pool, waiting)
	done := make(chan error, 1)
	go func() {
		_, _, err := r.pool.Lease(ctx, "env-2", "acme/app", "iphone", iphone, true)
		done <- err
	}()
	within(t, waiting, "the wait of the second lease")
	_, err = r.pool.Release(ctx, "env-1", "iphone")
	require.NoError(t, err)
	select {
	case err := <-done:
		require.NoError(t, err, "a place freed: the next one boots")
	case <-time.After(10 * time.Second):
		t.Fatal("the next lease never booted")
	}
}

func TestABrokenDeviceIsMadeAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{})
	r.drv.fail("ready UDID-1")
	d, _, err := r.pool.Lease(t.Context(), "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	assert.Equal(t, "UDID-2", d.ID)
	assert.Equal(t, 1, r.drv.count("delete UDID-1"))
	assert.Len(t, r.list(t), 1, "the broken one is gone")

	r.drv.fail("ready UDID-3", "ready UDID-4", "ready UDID-5")
	_, _, err = r.pool.Lease(t.Context(), "env-2", "acme/app", "iphone", iphone, true)
	require.ErrorIs(t, err, device.ErrBroken, "three attempts at most")
	assert.Equal(t, 1, r.queue.holding())

	r.drv.fail("create")
	_, _, err = r.pool.Lease(t.Context(), "env-2", "acme/app", "iphone", iphone, true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "make colony-ios-")
	assert.Len(t, r.list(t), 1, "no device the driver failed to make")
}

func TestANewDeviceNeverTakesTheNameOfAnother(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{Pools: map[string]int{"iphone": 3}})
	ctx := t.Context()
	for _, env := range []string{"env-1", "env-2"} {
		_, _, err := r.pool.Lease(ctx, env, "acme/app", "iphone", iphone, true)
		require.NoError(t, err)
	}
	// The first fails at rest: deleted. The pool counts one device fewer than its names go to.
	r.drv.fail("rest UDID-1")
	_, err := r.pool.Release(ctx, "env-1", "")
	require.Error(t, err)
	r.drv.fail()
	assert.Equal(t, []string{"colony-ios-iphone-17-ios-26-1-store-web-2"}, names(r.list(t)))

	d, _, err := r.pool.Lease(ctx, "env-3", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	assert.Equal(t, "colony-ios-iphone-17-ios-26-1-store-web-1", d.Name, "the first name free, never the -2 of the device leased")

	// A device the registry does not know holds a name: the driver refuses it, the pool takes the next.
	r.drv.taken = map[string]bool{"colony-ios-iphone-17-ios-26-1-store-web-3": true}
	d, _, err = r.pool.Lease(ctx, "env-4", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	assert.Equal(t, "colony-ios-iphone-17-ios-26-1-store-web-4", d.Name)
}

func TestAnEnvironmentHoldsOneDeviceOfAProfileWhateverItsRequests(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{Pools: map[string]int{"iphone": 4}})
	r.drv.ready = make(chan struct{})
	r.drv.booting = make(chan struct{})
	ctx := t.Context()

	var wg sync.WaitGroup
	leased := make([]device.Device, 3)
	for i := range leased {
		wg.Go(func() {
			d, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
			assert.NoError(t, err)
			leased[i] = d
		})
	}
	within(t, r.drv.booting, "the first boot")
	close(r.drv.ready)
	wg.Wait()
	assert.Equal(t, leased[0].ID, leased[1].ID, "the requests at once share the one lease")
	assert.Equal(t, leased[0].ID, leased[2].ID)
	assert.Equal(t, 1, r.drv.made, "one device made")
	assert.Equal(t, 1, r.queue.holding(), "one place in the queue")
}

func TestADeviceGoesBackOnceWhoeverGivesItBack(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{MaxBooted: 1})
	ctx := t.Context()
	d, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	r.clock.Add(time.Hour)

	var wg sync.WaitGroup
	wg.Go(func() { _, _ = r.pool.Release(ctx, "env-1", "iphone") })
	wg.Go(func() { _ = r.pool.ReturnIdle(ctx, device.IdleLease) })
	wg.Go(func() { _ = r.pool.Return(ctx, d) })
	wg.Wait()
	assert.Equal(t, 1, r.drv.count("rest "+d.ID), "rested once")
	assert.Equal(t, 0, r.queue.holding(), "its place given back once")

	// Its place among the booted devices went back once: one device boots, the next waits.
	_, _, err = r.pool.Lease(ctx, "env-2", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	waiting, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	_, _, err = r.pool.Lease(waiting, "env-3", "acme/app", "iphone", iphone, true)
	require.ErrorIs(t, err, context.DeadlineExceeded, "never two devices booted for one place")
}

func TestALeaseGoesBackByItsIDAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{})
	ctx := t.Context()
	first, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	_, err = r.pool.Release(ctx, "env-1", "iphone")
	require.NoError(t, err)
	second, _, err := r.pool.Lease(ctx, "env-2", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	require.Equal(t, first.ID, second.ID, "the same device, another lease")

	require.ErrorIs(t, r.pool.Return(ctx, first), device.ErrNotLeased, "the lease before is over")
	require.ErrorIs(t, r.pool.Holds(ctx, first), device.ErrNotLeased)
	require.NoError(t, r.pool.Holds(ctx, second))
	_, err = r.pool.Leased(ctx, "env-2", "iphone")
	require.NoError(t, err, "the lease of another is untouched")
	require.NoError(t, r.pool.Return(ctx, second))
	require.ErrorIs(t, r.pool.Holds(ctx, second), device.ErrNotLeased)
}

func TestIdleLeasesGoBack(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{})
	ctx := t.Context()
	_, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	_, _, err = r.pool.Lease(ctx, "env-2", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	r.clock.Add(10 * time.Minute)
	require.NoError(t, r.pool.Touch(ctx, "env-2", "iphone"))
	r.clock.Add(10 * time.Minute)
	assert.Equal(t, []string{"env-1/iphone"}, r.pool.ReturnIdle(ctx, device.IdleLease))
	_, err = r.pool.Leased(ctx, "env-2", "iphone")
	require.NoError(t, err, "used 10 minutes ago: kept")

	// A run using it, waiting its turn for long: never given back under it.
	done := r.pool.Use("env-2", "iphone")
	r.clock.Add(time.Hour)
	assert.Empty(t, r.pool.ReturnIdle(ctx, device.IdleLease))
	done()
	done()
	assert.Empty(t, r.pool.ReturnIdle(ctx, device.IdleLease), "used just now, when the run ended")
	r.clock.Add(time.Hour)
	assert.Equal(t, []string{"env-2/iphone"}, r.pool.ReturnIdle(ctx, device.IdleLease))
}

func TestPlatformsAndReleaseFailures(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{})
	pool := device.NewPool(device.PoolConfig{Registry: r.registry, Simulator: simulator{r.drv}, Queue: r.queue})
	ctx := t.Context()
	_, _, err := pool.Lease(ctx, "env-1", "acme/app", "pixel", device.Profile{Platform: "android"}, true)
	require.ErrorIs(t, err, device.ErrNoPlatform)

	_, _, err = pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	r.drv.fail("rest UDID-1")
	released, err := pool.Release(ctx, "env-1", "iphone")
	require.Error(t, err)
	assert.Equal(t, []string{"iphone"}, released)
	assert.Empty(t, r.list(t), "a device that cannot rest is removed")
	assert.Equal(t, 0, r.queue.holding())

	released, err = pool.Release(ctx, "env-1", "")
	require.NoError(t, err)
	assert.Empty(t, released, "nothing held")
}

func TestTheQueueRefusingALeaseLeavesNothingHeld(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{})
	r.queue.err = errors.New("RUN_TOO_LARGE")
	_, _, err := r.pool.Lease(t.Context(), "env-1", "acme/app", "iphone", iphone, true)
	require.ErrorContains(t, err, "RUN_TOO_LARGE")
	assert.Empty(t, r.list(t))
}

func TestTheServiceStartingPutsTheLeasesOfTheOneBeforeAtRest(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{MaxBooted: 1})
	ctx := t.Context()
	leased, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	// What the registry holds once the service stopped in the middle of its work.
	devices := r.list(t)
	devices = append(devices,
		device.Device{ID: "UDID-8", Name: "colony-ios-x-8", Platform: "ios", Pool: "ios-x", State: device.StateReleasing, Env: "env-2", As: "iphone"},
		device.Device{ID: "UDID-9", Name: "colony-ios-x-9", Platform: "ios", Pool: "ios-x", State: device.StatePreparing, Env: "env-3", As: "iphone"},
		device.Device{Name: "colony-ios-x-10", Platform: "ios", Pool: "ios-x", State: device.StateCreating, Env: "env-4", As: "iphone"},
		device.Device{ID: "UDID-11", Name: "colony-ios-x-11", Platform: "ios", Pool: "ios-x", State: device.StateFree},
	)
	require.NoError(t, r.registry.Save(ctx, devices))

	// The service starting again: a new pool on the same registry, its queue and boots empty.
	q := newQueue(10)
	restarted := device.NewPool(device.PoolConfig{Registry: r.registry, Simulator: simulator{r.drv}, Queue: q, Settings: device.Settings{MaxBooted: 1}, Now: r.clock.Now})
	rested, err := restarted.Reconcile(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{leased.Name, "colony-ios-x-8", "colony-ios-x-9"}, rested)
	assert.Equal(t, 1, r.drv.count("rest "+leased.ID))
	assert.Equal(t, 1, r.drv.count("rest UDID-8"))
	assert.Equal(t, 0, r.drv.count("rest UDID-11"), "a free device is at rest already")
	all, err := restarted.List(ctx)
	require.NoError(t, err)
	for _, d := range all {
		assert.Equal(t, device.StateFree, d.State, d.Name)
		assert.Empty(t, d.Env, d.Name)
	}
	assert.NotContains(t, names(all), "colony-ios-x-10", "a device being made is forgotten")

	_, _, err = restarted.Lease(ctx, "env-5", "acme/app", "iphone", iphone, true)
	require.NoError(t, err, "its boot place free again")
	assert.Equal(t, 1, q.holding())
}

func TestALeaseSaysWhetherItMadeTheLeaseAndKeepsWhatItIsAskedToKeep(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{})
	ctx := t.Context()
	d, made, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, false)
	require.NoError(t, err)
	assert.True(t, made)
	assert.False(t, d.Kept, "leased for runs alone")
	again, made, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	assert.False(t, made, "held already")
	assert.True(t, again.Kept, "kept once the environment asks for it itself")
	again, _, err = r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, false)
	require.NoError(t, err)
	assert.True(t, again.Kept, "a run joining a kept lease never unkeeps it")
}

func TestALeaseForRunsGoesBackOnlyWhenNothingHoldsIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{})
	ctx := t.Context()
	d, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, false)
	require.NoError(t, err)

	using := r.pool.Use("env-1", "iphone")
	back, err := r.pool.ReturnUnused(ctx, d)
	require.NoError(t, err)
	assert.False(t, back, "a run still uses it")
	using()
	back, err = r.pool.ReturnUnused(ctx, d)
	require.NoError(t, err)
	assert.True(t, back, "no run uses it, and its environment did not keep it")
	assert.Equal(t, 1, r.drv.count("rest UDID-1"))

	kept, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	back, err = r.pool.ReturnUnused(ctx, kept)
	require.NoError(t, err)
	assert.False(t, back, "kept by its environment")
	back, err = r.pool.ReturnUnused(ctx, d)
	require.NoError(t, err)
	assert.False(t, back, "a lease over is no lease to give back")
}

func TestALeaseThatFindsItsPoolTakenGivesItsPlacesBackAndWaits(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{MaxBooted: 2, Pools: map[string]int{"iphone": 1}})
	ctx := t.Context()
	// One device in the pool, free.
	first, _, err := r.pool.Lease(ctx, "env-0", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	_, err = r.pool.Release(ctx, "env-0", "")
	require.NoError(t, err)

	// The second lease sees the free device, then the first takes it while the second holds its
	// place in the queue.
	held, taken := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.queue.mu.Lock()
	r.queue.onHold = func(place device.Place) {
		if place.Env == "env-2" {
			once.Do(func() {
				close(held)
				<-taken
			})
		}
	}
	r.queue.mu.Unlock()
	waiting := make(chan struct{}, 1)
	got := make(chan device.Device, 1)
	go func() {
		d, _, err := r.pool.Lease(ctx, "env-2", "acme/app", "iphone", iphone, true)
		assert.NoError(t, err)
		got <- d
	}()
	within(t, held, "the place of the second lease")
	_, _, err = r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	device.OnWait(r.pool, waiting)
	close(taken)
	within(t, waiting, "the second lease waiting again")
	assert.Equal(t, 1, r.queue.holding(), "its place in the queue given back while it waits")

	// Its place among the booted devices went back too: another pool boots beside the first.
	_, _, err = r.pool.Lease(ctx, "env-3", "acme/app", "ipad", device.Profile{Platform: "ios", Model: "iPad Pro 13-inch (M4)", Runtime: "iOS 26.1"}, true)
	require.NoError(t, err)

	_, err = r.pool.Release(ctx, "env-1", "")
	require.NoError(t, err)
	select {
	case d := <-got:
		assert.Equal(t, first.ID, d.ID)
	case <-time.After(10 * time.Second):
		t.Fatal("the second lease never got the device back")
	}
}

func TestALeaseCancelledAsItBootsPutsItsDeviceAtRest(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{})
	r.drv.ready = make(chan struct{})
	r.drv.booting = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
		done <- err
	}()
	within(t, r.drv.booting, "the boot")
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(10 * time.Second):
		t.Fatal("the cancelled lease never ended")
	}
	assert.Equal(t, 0, r.drv.count("delete"), "cancelled, not broken: never deleted")
	assert.Equal(t, 1, r.drv.count("rest UDID-1"))
	all := r.list(t)
	require.Len(t, all, 1)
	assert.Equal(t, device.StateFree, all[0].State, "back in its pool")
	assert.Equal(t, 0, r.queue.holding())
}

func TestReleasingAnEnvironmentStopsTheLeasesItIsMaking(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{})
	r.drv.ready = make(chan struct{})
	r.drv.booting = make(chan struct{})
	ctx := t.Context()
	done := make(chan error, 1)
	go func() {
		_, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
		done <- err
	}()
	within(t, r.drv.booting, "the boot")
	released, err := r.pool.Release(ctx, "env-1", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"iphone"}, released, "the device still booting is released too")
	require.ErrorIs(t, <-done, device.ErrReleased)
	all := r.list(t)
	require.Len(t, all, 1)
	assert.Equal(t, device.StateFree, all[0].State, "at rest in its pool, never leased to the environment gone")
	assert.Equal(t, 0, r.drv.count("delete"))
	assert.Equal(t, 0, r.queue.holding())
}

func TestTheServiceStartingRemovesWhatADeviceBeingMadeLeft(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{})
	ctx := t.Context()
	require.NoError(t, r.registry.Save(ctx, []device.Device{
		{Name: "colony-" + iphonePool + "-1", Platform: "ios", Pool: iphonePool, State: device.StateCreating, Env: "env-1", As: "iphone"},
		{Name: "colony-" + iphonePool + "-2", Platform: "ios", Pool: iphonePool, State: device.StateCreating, Env: "env-2", As: "iphone"},
	}))
	r.drv.fail("forget colony-" + iphonePool + "-2")
	_, err := r.pool.Reconcile(ctx)
	require.ErrorContains(t, err, "colony-"+iphonePool+"-2", "what could not be removed is said")
	assert.True(t, r.drv.has("forget colony-"+iphonePool+"-1"), "removed by its name, which is all the registry has")
	assert.Empty(t, r.list(t))
	r.drv.fail()

	d, _, err := r.pool.Lease(ctx, "env-3", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	assert.Equal(t, "colony-"+iphonePool+"-1", d.Name, "a name whose leftovers went is free again")
	_, _, err = r.pool.Lease(ctx, "env-4", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)
	assert.Equal(t, 2, r.drv.made, "no attempt spent on a name taken")
	assert.NotContains(t, names(r.list(t)), "colony-"+iphonePool+"-2", "a name whose leftovers stay is never given again")
}

func TestALeaseIsKeptOnlyWhileItIsThatLease(t *testing.T) {
	t.Parallel()
	r := newRig(t, device.Settings{})
	ctx := t.Context()
	d, _, err := r.pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, false)
	require.NoError(t, err)

	require.NoError(t, r.pool.Keep(ctx, d))
	back, err := r.pool.ReturnUnused(ctx, d)
	require.NoError(t, err)
	assert.False(t, back, "kept")
	require.NoError(t, r.pool.Return(ctx, d))
	require.ErrorIs(t, r.pool.Keep(ctx, d), device.ErrNotLeased, "given back since")
}

func TestTheSettingsOfThePoolsAreReadAtEachLease(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	settings := device.Settings{MaxBooted: 1}
	drv := &fakeDriver{}
	pool := device.NewPool(device.PoolConfig{
		Registry: files.New(filepath.Join(t.TempDir(), "devices.json")), Simulator: simulator{drv}, Queue: newQueue(10),
		SettingsOf: func() device.Settings {
			mu.Lock()
			defer mu.Unlock()
			return settings
		},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, _, err := pool.Lease(ctx, "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)

	mu.Lock()
	settings = device.Settings{MaxBooted: 2}
	mu.Unlock()
	_, _, err = pool.Lease(ctx, "env-2", "acme/app", "iphone", iphone, true)
	require.NoError(t, err, "a second device boots once the Mac, measured, holds two")
}
