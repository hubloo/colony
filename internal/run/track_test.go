package run_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
)

// tracked records what the runs of a runner were told, in order.
type tracked struct {
	mu    sync.Mutex
	lines []string
}

func (t *tracked) track(id string, env run.Environment, name string, c colonyfile.Command) run.Tracker {
	r := &tracker{of: t, name: env.Name + "/" + name}
	return run.Tracker{ID: id, Queued: r.Queued, Started: r.Started, Ended: r.Ended}
}

func (t *tracked) add(line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lines = append(t.lines, line)
}

func (t *tracked) all() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string{}, t.lines...)
}

type tracker struct {
	of   *tracked
	name string
}

func (t *tracker) Queued()  { t.of.add(t.name + " queued") }
func (t *tracker) Started() { t.of.add(t.name + " started") }
func (t *tracker) Ended(res run.Result, err error) {
	state := "ended"
	switch {
	case err != nil:
		state = "stopped"
	case res.Cached:
		state = "cached"
	case res.ExitCode != 0:
		state = "failed"
	}
	t.of.add(t.name + " " + state)
}

func TestATrackerFollowsEachCommandOfARun(t *testing.T) {
	f := newFixture(t, map[string]colonyfile.Command{
		"lint":  {Run: "true", CPU: 1, Memory: gb},
		"test":  {Run: "exit 3", CPU: 1, Memory: gb},
		"check": {Steps: []colonyfile.CheckStep{{Do: "lint"}, {Do: "test"}}},
	})
	seen := &tracked{}
	f.runner.Track = seen.track

	_, _, err := f.run(t, "check")

	require.NoError(t, err)
	assert.Equal(t, []string{
		"task_1/lint queued", "task_1/lint started", "task_1/lint ended",
		"task_1/test queued", "task_1/test started", "task_1/test failed",
	}, seen.all())
}

func TestATrackerIsToldARunThatGaveUpItsPlace(t *testing.T) {
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "true", CPU: 8, Memory: gb}})
	seen := &tracked{}
	f.runner.Track = seen.track
	hold, err := f.runner.Queue.Acquire(t.Context(), queue.Run{Env: "other", Name: "build", CPU: 8, Memory: gb})
	require.NoError(t, err)
	defer hold.Release()
	ctx, cancel := context.WithCancel(t.Context())
	f.runner.Queue.Watch(func(s queue.Snapshot) {
		if s.Position("task_1", "test") > 0 {
			cancel()
		}
	})

	_, err = f.runner.Run(ctx, run.Job{Env: f.env, File: f.file, Name: "test"})

	require.Error(t, err)
	assert.Equal(t, []string{"task_1/test queued", "task_1/test stopped"}, seen.all())
}

func TestATrackerIsToldASuccessGivenAgain(t *testing.T) {
	f, _ := cachedFixture(t, map[string]colonyfile.Command{"lint": {Run: "true", CPU: 1, Memory: gb}})
	seen := &tracked{}
	f.runner.Track = seen.track

	f.ask(t, f.job("lint"))
	f.ask(t, f.job("lint"))

	assert.Equal(t, []string{"task_1/lint queued", "task_1/lint started", "task_1/lint ended", "task_1/lint cached"}, seen.all())
}

func TestATrackerLeftEmptyIsToldNothing(t *testing.T) {
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "true", CPU: 1, Memory: gb}})
	f.runner.Track = func(string, run.Environment, string, colonyfile.Command) run.Tracker { return run.Tracker{} }

	_, _, err := f.run(t, "test")

	require.NoError(t, err)
}

func TestThePlaceOfACommandCarriesTheIdOfItsRun(t *testing.T) {
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "true", CPU: 1, Memory: gb}})
	var ids []string
	f.runner.Queue.Watch(func(s queue.Snapshot) {
		for _, e := range s.Running {
			ids = append(ids, e.Run.ID)
		}
	})

	_, err := f.runner.Run(t.Context(), run.Job{ID: "run-1", Env: f.env, File: f.file, Name: "test"})
	require.NoError(t, err)
	f.runner.Track = func(string, run.Environment, string, colonyfile.Command) run.Tracker { return run.Tracker{ID: "made"} }
	_, err = f.runner.Run(t.Context(), run.Job{Env: f.env, File: f.file, Name: "test", Args: []string{"x"}})
	require.NoError(t, err)

	assert.Equal(t, []string{"run-1", "made"}, ids)
}

func TestARunStoppedSaysWhy(t *testing.T) {
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "sleep 30", CPU: 1, Memory: gb}})
	why := errors.New("RUN_STOPPED")
	ctx, cancel := context.WithCancelCause(t.Context())
	f.runner.Queue.Watch(func(s queue.Snapshot) {
		if len(s.Running) == 1 {
			go cancel(why)
		}
	})

	_, err := f.runner.Run(ctx, run.Job{Env: f.env, File: f.file, Name: "test"})

	require.ErrorIs(t, err, why)
}
