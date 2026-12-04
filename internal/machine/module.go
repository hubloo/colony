package machine

import (
	"context"
	"time"

	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/rootlock"
)

// Module provides the layout of the root held by the service and the queue of the runs of the
// Mac, sized by its budget. The Machine comes from the module of its technology.
var Module = fx.Module("machine", fx.Provide(newPaths, NewQueue))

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
