package machine

import (
	"context"
	"time"

	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/rootlock"
)

// Module provides the layout of the root held by the service and the queue of the runs of the
// Mac, sized by its budget. The Machine comes from the module of its technology.
var Module = fx.Module("machine", fx.Provide(newPaths, newQueue))

func newPaths(cfg config.Config, _ rootlock.Lock) (Paths, error) {
	return NewPaths(cfg.Root)
}

// ProvisionalBudget is what the runs of a Mac never measured get until its measure lands: what
// any Mac Colony runs on gives, less what macOS keeps.
var ProvisionalBudget = queue.Budget{CPU: 2, Memory: 4 << 30}

// NewQueue returns the queue of the runs, sized by the budget of the Mac. The service never waits
// for a measure, which takes half a minute on a Mac under load while the clients wait: it starts
// from the Mac as last measured, or from ProvisionalBudget when it never was, measures it again in
// the background once started, and the queue takes the budget it finds.
func NewQueue(lc fx.Lifecycle, m Machine, paths Paths, log zerolog.Logger) *queue.Queue {
	return NewCountingQueue(lc, m, paths, log, nil)
}

// ServicesMemory counts the memory the services of the root declare, all workspaces together: the
// engine of containers takes it out of what the runs of the Mac may take.
type ServicesMemory func(ctx context.Context) (colonyfile.Memory, error)

// queueParams are what the queue of the service is made of; the memory of the services only when
// the service runs them.
type queueParams struct {
	fx.In
	Lifecycle fx.Lifecycle
	Machine   Machine
	Paths     Paths
	Log       zerolog.Logger
	Services  ServicesMemory `optional:"true"`
}

func newQueue(p queueParams) *queue.Queue {
	return NewCountingQueue(p.Lifecycle, p.Machine, p.Paths, p.Log, p.Services)
}

// NewCountingQueue is NewQueue, the memory of the services counted with each measure of the Mac
// when services is not nil: a count that fails leaves it uncounted, OrbStack then taking all it may.
func NewCountingQueue(lc fx.Lifecycle, m Machine, paths Paths, log zerolog.Logger, services ServicesMemory) *queue.Queue {
	var q *queue.Queue
	if observed, wanted, ok := LastMeasure(paths); ok {
		q = queue.New(Budget(wanted, observed), time.Now)
		logBudget(log, q.Snapshot().Budget, "the queue starts from the Mac as last measured")
	} else {
		q = queue.NewProvisional(ProvisionalBudget, time.Now)
		logBudget(log, q.Snapshot().Budget, "the Mac was never measured: the queue starts from a provisional budget")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	lc.Append(fx.Hook{
		OnStart: func(context.Context) error {
			go func() {
				defer close(done)
				observed, wanted, err := Measure(ctx, m, paths)
				if err != nil {
					log.Warn().Err(err).Msg("the Mac could not be measured: the queue keeps its budget")
					return
				}
				if services != nil {
					if memory, err := services(ctx); err != nil {
						log.Warn().Err(err).Msg("the memory of the services could not be counted: OrbStack takes all it may")
					} else {
						observed.ServicesMemory, observed.ServicesCounted = memory, true
					}
				}
				q.SetBudget(Budget(wanted, observed))
				logBudget(log, q.Snapshot().Budget, "the Mac measured, the queue takes its budget")
			}()
			return nil
		},
		OnStop: func(stop context.Context) error {
			cancel()
			select {
			case <-done:
			case <-stop.Done():
			}
			return nil
		},
	})
	return q
}

func logBudget(log zerolog.Logger, budget queue.Budget, msg string) {
	log.Info().Float64("cpu", budget.CPU).Str("memory", budget.Memory.String()).Msg(msg)
}
