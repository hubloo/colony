package device

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/queue"
)

// Module provides the devices of the Mac to the service: the pool of the simulators and emulators
// the modules of their technologies detect, kept in their registry, each booted device holding its
// place in the queue of the Mac, sized by machine.yaml; and the devices of the environments, which
// build their apps and start what they reach through the Apps and the Processes the jobs give. An
// environment removed gives its devices back. As the service starts, the devices the one before
// left leased are put back at rest, the requests waiting meanwhile; then the leases unused for
// IdleLease go back, until the service stops.
var Module = fx.Module("device",
	fx.Provide(newPool, newDevices),
	fx.Invoke(func(envs *env.Manager, d Devices) { envs.Devices = d }),
)

// IdleEvery is how often the service looks for the leases unused for IdleLease.
const IdleEvery = time.Minute

// poolParams are what the pool of the service is made of; a driver only when the Mac has its
// tools.
type poolParams struct {
	fx.In

	Registry  Registry
	Simulator Simulator `optional:"true"`
	Emulator  Emulator  `optional:"true"`
	Queue     *queue.Queue
	Paths     machine.Paths
	Log       zerolog.Logger
}

func newPool(p poolParams) *Pool {
	return NewPool(PoolConfig{
		Registry: p.Registry, Simulator: p.Simulator, Emulator: p.Emulator, Queue: QueueOf(p.Queue),
		SettingsOf: func() Settings { return SettingsOf(p.Paths, p.Log) },
	})
}

// devicesParams are what the devices of the service are made of; the processes only when the
// service runs them.
type devicesParams struct {
	fx.In

	Lifecycle fx.Lifecycle
	Pool      *Pool
	Apps      Apps
	Processes Processes `optional:"true"`
	Paths     machine.Paths
	Log       zerolog.Logger
}

func newDevices(p devicesParams) Devices {
	log := p.Log.With().Str("module", "device").Logger()
	d := NewService(ServiceConfig{Pool: p.Pool, Apps: p.Apps, Processes: p.Processes, Private: p.Paths.Temp(), Log: log})
	s, run := Started(p.Pool, d, IdleEvery, log)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	p.Lifecycle.Append(fx.Hook{
		OnStart: func(context.Context) error {
			go func() {
				defer close(done)
				run(ctx)
			}()
			return nil
		},
		OnStop: func(stop context.Context) error {
			cancel()
			select {
			case <-done:
			case <-stop.Done():
			}
			if err := d.Close(stop); err != nil {
				log.Warn().Err(err).Msg("the leases in progress as the service stops")
			}
			return nil
		},
	})
	return s
}

// Started gives devices whose requests wait until the devices the service before left leased are
// back at rest, and what runs them: put in order (nothing to do, and nothing asked of a driver, on
// a Mac that never had a device), then the leases unused for IdleLease given back every every,
// until its ctx ends.
func Started(pool *Pool, d Devices, every time.Duration, log zerolog.Logger) (Devices, func(ctx context.Context)) {
	s := &started{Devices: d, pool: pool, reconciled: make(chan struct{})}
	return s, func(ctx context.Context) {
		if devices, err := pool.List(ctx); err != nil || len(devices) > 0 {
			if err := d.Reconcile(ctx); err != nil {
				log.Warn().Err(err).Msg("the devices the service before left leased")
			}
		}
		close(s.reconciled)
		d.Watch(ctx, every)
	}
}

// started are devices whose requests wait for the devices the service before left leased to be
// back at rest: what it held of them in memory (their places in the queue, among the booted ones)
// went with it.
type started struct {
	Devices

	pool       *Pool
	reconciled chan struct{}
}

func (s *started) wait(ctx context.Context) error {
	select {
	case <-s.reconciled:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("the devices the service before left leased, back at rest: %w", ctx.Err())
	}
}

func (s *started) Do(ctx context.Context, e Environment, f *colonyfile.File, req Request, out io.Writer) (string, error) {
	if err := s.wait(ctx); err != nil {
		return "", err
	}
	return s.Devices.Do(ctx, e, f, req, out) //nolint:wrapcheck // the devices say what failed
}

func (s *started) LeaseForRun(ctx context.Context, e Environment, f *colonyfile.File, out io.Writer, profile string) ([]string, func(bool, io.Writer), error) {
	if err := s.wait(ctx); err != nil {
		return nil, nil, err
	}
	return s.Devices.LeaseForRun(ctx, e, f, out, profile) //nolint:wrapcheck // the devices say what failed
}

// Release gives back the devices of an environment once the devices are in order; at once when the
// registry holds none of it, which the requests waiting for the order could not have leased yet.
func (s *started) Release(ctx context.Context, envName string) error {
	select {
	case <-s.reconciled:
	default:
		devices, err := s.pool.List(ctx)
		if err == nil && !slices.ContainsFunc(devices, func(d Device) bool { return d.Env == envName }) {
			return nil
		}
	}
	if err := s.wait(ctx); err != nil {
		return err
	}
	return s.Devices.Release(ctx, envName) //nolint:wrapcheck // the devices say what failed
}

// QueueOf gives the booted devices their place in the queue of the Mac, as lasting runs of their
// environment: held until the device is put back at rest. A wait the queue gives up is the
// devices' own (ErrWaitedTooLong).
func QueueOf(q *queue.Queue) Queue { return queueOf{q} }

type queueOf struct{ q *queue.Queue }

func (q queueOf) Hold(ctx context.Context, p Place) (func(), error) {
	lease, err := q.q.Acquire(ctx, queue.Run{
		Env: p.Env, Repo: p.Repo, Name: p.Name, CPU: p.CPU, Memory: p.Memory, Priority: queue.Normal, Lasting: true,
	})
	if errors.Is(err, queue.ErrWaitedTooLong) {
		return nil, fmt.Errorf("%w: %w", ErrWaitedTooLong, err)
	}
	if err != nil {
		return nil, err //nolint:wrapcheck // names the place
	}
	return lease.Release, nil
}

// SettingsOf are the devices of machine.yaml, sized by the Mac as last measured, read at each
// lease; its defaults when it does not read, which colony doctor says.
func SettingsOf(paths machine.Paths, log zerolog.Logger) Settings {
	observed, _ := machine.LoadObserved(paths.State())
	wanted, err := machine.LoadWanted(paths.Wanted(), observed)
	if err != nil {
		log.Warn().Err(err).Msg("the devices take the defaults of machine.yaml, which does not read")
		wanted = machine.Defaults(observed)
	}
	return Settings{MaxBooted: wanted.Devices.MaxBooted, Pools: wanted.Devices.Pools}
}
