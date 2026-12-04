package proc_test

import (
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/confinement/none"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/run"
)

func TestTheProcessesStopWithTheService(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{"plain": {Run: "exec sleep 30", CPU: 1, Memory: gb}})
	var sup *proc.Supervisor
	app := fxtest.New(t,
		fx.Supply(zerolog.Nop(), f.q, f.runner),
		fx.Provide(
			none.New,
			func() run.Strays { return f.strays },
		),
		proc.Module,
		fx.Populate(&sup),
	)
	app.RequireStart()
	require.NoError(t, sup.Start(t.Context(), f.env, f.file, "plain"))
	assert.Len(t, f.q.Snapshot().Running, 1)
	app.RequireStop()
	assert.Empty(t, running(sup.Ps("task_1")), "stopped with it")
	assert.Empty(t, f.q.Snapshot().Running, "its place goes back")
}

// running are the statuses of the processes still starting or ready.
func running(all []proc.Status) []proc.Status {
	var live []proc.Status
	for _, st := range all {
		if st.State == proc.Starting || st.State == proc.Ready {
			live = append(live, st)
		}
	}
	return live
}
