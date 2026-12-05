package gc

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/run"
)

// Module provides the Collector of the root, which refuses a new environment when the volume is
// too full, and keeps the root within bounds for the life of the service: a pass at its start,
// then every hour.
var Module = fx.Module("gc", fx.Provide(newCollector), fx.Invoke(keep))

// Activity is what the collector knows of the runs of the environments (run.Runner).
type Activity interface {
	// Busy says whether an environment has a run running or waiting for its place.
	Busy(env string) bool
	// LastActive is when the last run of an environment ended; zero when none ended since the
	// service started, or one runs now.
	LastActive(env string) time.Time
}

// collectorParams are what the collector is made of; the processes only when the service runs
// them.
type collectorParams struct {
	fx.In
	Paths     machine.Paths
	Envs      *env.Manager
	Runner    *run.Runner
	Processes *proc.Supervisor `optional:"true"`
	Log       zerolog.Logger
}

func newCollector(p collectorParams) *Collector {
	c := &Collector{
		Paths: p.Paths, Envs: p.Envs, Disk: DiskOf(p.Paths), Now: time.Now,
		Log: p.Log.With().Str("module", "gc").Logger(),
	}
	c.Busy = BusyOf(p.Runner, c.Now)
	if p.Processes != nil {
		// An environment running a process, or a command within Idle, is busy.
		c.Busy = func(env string) bool { return p.Processes.Busy(env, Idle) }
	}
	p.Envs.Room = c.Room
	return c
}

// BusyOf says whether an environment runs a command or waits for its place, or ran one within
// Idle.
func BusyOf(a Activity, now func() time.Time) func(env string) bool {
	return func(env string) bool {
		if a.Busy(env) {
			return true
		}
		last := a.LastActive(env)
		return !last.IsZero() && now().Sub(last) < Idle
	}
}

// keep runs the passes of the collector for the life of the service.
func keep(lc fx.Lifecycle, c *Collector) {
	ctx, cancel := context.WithCancel(context.Background())
	var done sync.WaitGroup
	lc.Append(fx.Hook{
		OnStart: func(context.Context) error {
			done.Add(1)
			go func() {
				defer done.Done()
				c.Keep(ctx, Every)
			}()
			return nil
		},
		OnStop: func(stop context.Context) error {
			cancel()
			finished := make(chan struct{})
			go func() {
				done.Wait()
				close(finished)
			}()
			select {
			case <-finished:
			case <-stop.Done():
			}
			return nil
		},
	})
}

// Keep runs a pass at once, then every interval, until ctx ends, logging what each removed.
func (c *Collector) Keep(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		items, freed, err := c.Pass(ctx)
		if len(items) > 0 {
			c.Log.Info().Int("removed", len(items)).Str("freed", colonyfile.Memory(freed).String()).Msg("the root kept within bounds")
		}
		if err != nil && ctx.Err() == nil {
			c.Log.Warn().Err(err).Msg("a pass of the cleanup failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
