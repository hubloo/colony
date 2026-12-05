package machine_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/machine/mocks"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/rootlock"
)

// measuredOnce is a root whose Mac was measured with 10 cores and 32g.
func measuredOnce(t *testing.T) machine.Paths {
	t.Helper()
	paths := machine.Paths{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(paths.Colony(), 0o750))
	require.NoError(t, machine.SaveObserved(paths.State(), observed()))
	return paths
}

func TestTheQueueOfAMacNeverMeasuredStartsAtOnceThenTakesItsMeasure(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(paths.Colony(), 0o750))
	m := mocks.NewMachine(t)
	measure := make(chan struct{})
	m.EXPECT().Observe(mock.Anything).RunAndReturn(func(context.Context) (machine.Observed, error) {
		<-measure
		return observed(), nil
	}).Once()
	lc := fxtest.NewLifecycle(t)

	q := machine.NewQueue(lc, m, paths, zerolog.Nop())

	assert.Equal(t, queue.Snapshot{Budget: machine.ProvisionalBudget, Provisional: true}, q.Snapshot(), "no wait for the measure")
	lc.RequireStart()
	close(measure)
	require.Eventually(t, func() bool {
		return q.Snapshot().Budget == queue.Budget{CPU: 8, Memory: 28 * gb}
	}, 10*time.Second, time.Millisecond)
	lc.RequireStop()
	assert.False(t, q.Snapshot().Provisional)
	assert.FileExists(t, paths.State(), "the measure is kept")
}

func TestTheQueueStartsFromTheLastMeasureThenTakesTheNewOne(t *testing.T) {
	t.Parallel()
	paths := measuredOnce(t)
	again := observed()
	again.CPU, again.Memory = 16, 64*gb
	lc := fxtest.NewLifecycle(t)
	var log bytes.Buffer

	q := machine.NewQueue(lc, newMac(t, again, nil), paths, zerolog.New(&log))

	assert.Equal(t, queue.Budget{CPU: 8, Memory: 28 * gb}, q.Snapshot().Budget, "the last measure, at once")
	lc.RequireStart()
	require.Eventually(t, func() bool {
		return q.Snapshot().Budget == queue.Budget{CPU: 14, Memory: 60 * gb}
	}, 10*time.Second, time.Millisecond)
	lc.RequireStop()
	assert.Contains(t, log.String(), "the Mac measured, the queue takes its budget")
}

func TestTheQueueKeepsItsBudgetWhenTheMacCannotBeMeasured(t *testing.T) {
	t.Parallel()
	paths := measuredOnce(t)
	m := mocks.NewMachine(t)
	measuring := make(chan struct{})
	m.EXPECT().Observe(mock.Anything).RunAndReturn(func(context.Context) (machine.Observed, error) {
		defer close(measuring)
		return machine.Observed{}, errors.New("no sysctl")
	}).Once()
	lc := fxtest.NewLifecycle(t)
	var log bytes.Buffer

	q := machine.NewQueue(lc, m, paths, zerolog.New(&log))

	lc.RequireStart()
	<-measuring
	lc.RequireStop()
	assert.Equal(t, queue.Budget{CPU: 8, Memory: 28 * gb}, q.Snapshot().Budget)
	assert.Contains(t, log.String(), "could not be measured")
}

func TestStoppingTheServiceStopsTheMeasure(t *testing.T) {
	t.Parallel()
	paths := measuredOnce(t)
	m := mocks.NewMachine(t)
	m.EXPECT().Observe(mock.Anything).RunAndReturn(func(ctx context.Context) (machine.Observed, error) {
		<-ctx.Done()
		return machine.Observed{}, ctx.Err()
	}).Once()
	lc := fxtest.NewLifecycle(t)

	machine.NewQueue(lc, m, paths, zerolog.Nop())

	lc.RequireStart().RequireStop()
}

func TestTheModuleGivesTheQueueOfTheRootItHolds(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp("/tmp", "colony-machine-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	var q *queue.Queue
	var paths machine.Paths

	app := fxtest.New(t,
		fx.Supply(config.Config{Root: root}, zerolog.Nop()),
		fx.Provide(func() machine.Machine { return newMac(t, observed(), nil) }),
		rootlock.Module,
		machine.Module,
		fx.Populate(&q, &paths),
	)
	app.RequireStart()
	require.Eventually(t, func() bool { return !q.Snapshot().Provisional }, 10*time.Second, time.Millisecond)
	app.RequireStop()

	assert.Equal(t, root, paths.Root)
	assert.Equal(t, queue.Budget{CPU: 8, Memory: 28 * gb}, q.Snapshot().Budget)
	assert.FileExists(t, paths.State(), "the measure is kept under the root held")
}

func TestTheQueueTakesTheMemoryOfTheServicesOutOfTheBudget(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		services func(context.Context) (colonyfile.Memory, error)
		budget   colonyfile.Memory
	}{
		{func(context.Context) (colonyfile.Memory, error) { return 2 * gb, nil }, 25 * gb},
		{func(context.Context) (colonyfile.Memory, error) {
			return 0, errors.New("a colony.yaml that does not read")
		}, 28 * gb},
	} {
		paths := machine.Paths{Root: t.TempDir()}
		require.NoError(t, os.MkdirAll(paths.Colony(), 0o750))
		m := mocks.NewMachine(t)
		m.EXPECT().Observe(mock.Anything).Return(observed(), nil).Once()
		lc := fxtest.NewLifecycle(t)

		q := machine.NewCountingQueue(lc, m, paths, zerolog.Nop(), c.services)

		lc.RequireStart()
		require.Eventually(t, func() bool { return !q.Snapshot().Provisional }, 10*time.Second, time.Millisecond)
		lc.RequireStop()
		assert.Equal(t, c.budget, q.Snapshot().Budget.Memory)
	}
}
