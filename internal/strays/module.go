package strays

import (
	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/rootlock"
)

// Module stops, once the service holds its root, what the runs of the service before it left: a
// process, a command, the daemon of a tool hold ports and devices still, and none of them is the
// new one's.
var Module = fx.Module("strays", fx.Invoke(StopLeftovers))

// StopLeftovers kills the processes the runs of the root of lock left, the root held: never those
// of a service still running on it.
func StopLeftovers(lock rootlock.Lock, log zerolog.Logger) {
	if left := KillScope(Scope(lock.Root)); left > 0 {
		log.Info().Int("processes", left).Msg("what the runs of the service before left is stopped")
	}
}
