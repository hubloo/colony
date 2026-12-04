package proc

import (
	"context"
	"time"

	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/confinement"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
)

// Module provides the Supervisor of the processes of the Mac, which stops the processes of idle
// environments every minute while the service runs, and every process when it stops.
var Module = fx.Module("proc", fx.Provide(New))

// idleEvery is how often the processes of idle environments are looked for.
const idleEvery = time.Minute

// Params are what New is given.
type Params struct {
	fx.In

	Lifecycle    fx.Lifecycle
	Runner       *run.Runner
	Queue        *queue.Queue
	Confinement  confinement.Confinement
	Strays       run.Strays
	Environments Environments `optional:"true"`
	Log          zerolog.Logger
}

// New returns the Supervisor of the Mac, registering its work in the life of the service.
func New(p Params) *Supervisor {
	s := &Supervisor{
		Runner: p.Runner, Queue: p.Queue, Confinement: p.Confinement, Strays: p.Strays,
		Environments: p.Environments, Log: p.Log.With().Str("module", "proc").Logger(),
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	p.Lifecycle.Append(fx.Hook{
		OnStart: func(context.Context) error {
			go func() {
				defer close(done)
				s.StopIdleEvery(ctx, idleEvery, IdleAfter)
			}()
			return nil
		},
		OnStop: func(context.Context) error {
			cancel()
			<-done
			for _, name := range s.StopAll() {
				s.Log.Info().Str("process", name).Msg("stopped with the service")
			}
			return nil
		},
	})
	return s
}
