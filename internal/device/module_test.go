package device_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/device/files"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/queue"
)

// service is the devices of a service of root, as its module wires them, on a fake simulator.
func service(t *testing.T, root string, drv *fakeDriver) (device.Devices, *env.Manager, *fxtest.App) {
	t.Helper()
	paths := machine.Paths{Root: root}
	envs := &env.Manager{}
	var devices device.Devices
	app := fxtest.New(t,
		fx.Supply(zerolog.Nop(), paths, envs, queue.New(queue.Budget{CPU: 8, Memory: 16 * gb}, time.Now)),
		fx.Provide(
			func() device.Simulator { return simulator{drv} },
			func() device.Apps { return &fakeApps{} },
		),
		files.Module,
		device.Module,
		fx.Populate(&devices),
	)
	return devices, envs, app
}

func TestTheServicePutsTheLeasesOfTheOneBeforeAtRestBeforeItLeases(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	drv := &fakeDriver{}
	paths := machine.Paths{Root: root}
	before := device.NewPool(device.PoolConfig{Registry: files.New(paths.Devices()), Simulator: simulator{drv}, Queue: newQueue(10)})
	leased, _, err := before.Lease(t.Context(), "env-1", "acme/app", "iphone", iphone, true)
	require.NoError(t, err)

	devices, envs, app := service(t, root, drv)
	app.RequireStart()
	defer app.RequireStop()

	assert.Equal(t, devices, envs.Devices, "an environment removed gives its devices back")
	answer, err := devices.Do(t.Context(), device.Environment{Name: "env-1"}, nil, device.Request{Action: device.ActionList}, nil)
	require.NoError(t, err)
	assert.Equal(t, "free: "+leased.Name+" (pool "+iphonePool+")\n", answer, "at rest before the first request")
	assert.Equal(t, 1, drv.count("rest "+leased.ID))
}

func TestAServiceOnAMacWithoutDevicesAsksNothingOfItsDrivers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	drv := &fakeDriver{}
	devices, _, app := service(t, root, drv)

	app.RequireStart()
	require.NoError(t, devices.Release(t.Context(), "env-1"))
	_, _, err := devices.LeaseForRun(t.Context(), device.Environment{Name: "env-1"}, &colonyfile.File{}, nil, "iphone")
	app.RequireStop()

	require.ErrorIs(t, err, device.ErrNoPlatform, "a profile its colony.yaml lacks")
	assert.Zero(t, drv.count(""))
	assert.NoFileExists(t, machine.Paths{Root: root}.Devices(), "nothing written")
}

func TestARequestGivesUpWaitingForTheDevicesOfTheServiceBefore(t *testing.T) {
	t.Parallel()
	registry := files.New(filepath.Join(t.TempDir(), "devices.json"))
	pool := device.NewPool(device.PoolConfig{Registry: registry, Queue: newQueue(1)})
	devices, _ := device.Started(pool, device.NewService(device.ServiceConfig{Pool: pool}), time.Hour, zerolog.Nop())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	e := device.Environment{Name: "env-1"}

	_, err := devices.Do(ctx, e, nil, device.Request{Action: device.ActionList}, nil)
	require.ErrorIs(t, err, context.Canceled)
	_, _, err = devices.LeaseForRun(ctx, e, nil, nil, "iphone")
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, devices.Release(ctx, "env-1"), "an environment holding no device waits for nothing")
	require.NoError(t, registry.Save(t.Context(), []device.Device{{ID: "UDID-1", Name: "colony-ios-1", State: device.StateLeased, Env: "env-1", As: "iphone"}}))
	require.ErrorIs(t, devices.Release(ctx, "env-1"), context.Canceled, "one holding a device waits for it to be in order")
}

func TestABootedDeviceHoldsItsPlaceInTheQueueOfTheMac(t *testing.T) {
	t.Parallel()
	q := queue.New(queue.Budget{CPU: 4, Memory: 8 * gb}, time.Now)
	held := device.QueueOf(q)

	release, err := held.Hold(t.Context(), device.Place{Env: "env-1", Repo: "acme/app", Name: "device:iphone", CPU: 1, Memory: 2 * gb})
	require.NoError(t, err)
	snap := q.Snapshot()
	require.Len(t, snap.Running, 1)
	assert.Equal(t, "device:iphone", snap.Running[0].Run.Name)
	assert.True(t, snap.Running[0].Run.Lasting, "held until it is put at rest")
	release()
	assert.Empty(t, q.Snapshot().Running)

	_, err = held.Hold(t.Context(), device.Place{Env: "env-1", Name: "device:pixel", CPU: 1, Memory: 64 * gb})
	require.ErrorIs(t, err, queue.ErrTooLarge)

	short := queue.NewWithWait(queue.Budget{CPU: 1, Memory: 8 * gb}, time.Now, time.Millisecond)
	busy, err := short.Acquire(t.Context(), queue.Run{Env: "other", Name: "build", CPU: 1, Memory: gb})
	require.NoError(t, err)
	defer busy.Release()
	_, err = device.QueueOf(short).Hold(t.Context(), device.Place{Env: "env-1", Name: "device:iphone", CPU: 1, Memory: gb})
	require.ErrorIs(t, err, device.ErrWaitedTooLong)
	assert.Equal(t, 3, device.ExitCode(err))
}

func TestTheDevicesAreSizedByMachineYAML(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(paths.Colony(), 0o700))

	assert.Equal(t, device.Settings{MaxBooted: 1}, device.SettingsOf(paths, zerolog.Nop()), "a Mac never measured boots one")

	require.NoError(t, machine.SaveObserved(paths.State(), machine.Observed{CPU: 10, Memory: 32 * gb}))
	require.NoError(t, os.WriteFile(paths.Wanted(), []byte("devices: { pools: { iphone: 3 } }\n"), 0o600))
	assert.Equal(t, device.Settings{MaxBooted: 2, Pools: map[string]int{"iphone": 3}}, device.SettingsOf(paths, zerolog.Nop()))

	require.NoError(t, os.WriteFile(paths.Wanted(), []byte("devices: { pools: { iPhone: 3 } }\n"), 0o600))
	var logs strings.Builder
	assert.Equal(t, device.Settings{MaxBooted: 2}, device.SettingsOf(paths, zerolog.New(&logs)), "its defaults")
	assert.Contains(t, logs.String(), "INVALID_MACHINE_YAML")
}
