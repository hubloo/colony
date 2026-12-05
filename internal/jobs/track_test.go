package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

func TestTheRunsAndTheEnvironmentsAreTold(t *testing.T) {
	t.Parallel()
	s := newStack(t, file, nil)
	dir := s.env(t, "task_1")

	s.runToEnd(t, dir, "check")
	s.runToEnd(t, dir, "test")
	require.NoError(t, s.envs.Remove(t.Context(), "task_1", false))

	assert.Equal(t, []string{
		"created task_1",
		"queued task_1 test", "started task_1 test", "ended task_1 test RUN_OUTCOME_SUCCEEDED",
		"queued task_1 lint", "started task_1 lint", "ended task_1 lint RUN_OUTCOME_FAILED",
		"ended task_1 test RUN_OUTCOME_CACHED",
		"removed task_1",
	}, s.events.lines())
}

func TestTheSnapshotsOfTheQueueNameTheRunsOfTheEvents(t *testing.T) {
	t.Parallel()
	s := newStack(t, file, nil)
	hold, err := s.queue.Acquire(t.Context(), queue.Run{Env: "other", Name: "build", CPU: 4, Memory: gb})
	require.NoError(t, err)
	dir := s.env(t, "task_1")
	job, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "test"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return s.queue.Snapshot().Position("task_1", "test") == 1 }, 10*time.Second, 5*time.Millisecond)

	snap := jobs.Snapshot(s.queue.Snapshot())
	require.Len(t, snap.GetWaiting(), 1)
	require.Len(t, snap.GetRunning(), 1)
	waiting := snap.GetWaiting()[0]
	assert.Equal(t, "test", waiting.GetCommand())
	assert.Equal(t, "acme/api", waiting.GetRepository())
	assert.InDelta(t, 1.0, waiting.GetCpu(), 0)
	assert.Equal(t, int64(gb), waiting.GetMemoryBytes())
	assert.Empty(t, snap.GetRunning()[0].GetId(), "a run asked by no environment has no identifier")
	assert.InDelta(t, 4.0, snap.GetBudget().GetCpu(), 0)
	assert.InDelta(t, 4.0, snap.GetUsed().GetCpu(), 0)

	hold.Release()
	require.Equal(t, jobs.Ended, follow(t, job, 30*time.Second).how)
	var queued, ended string
	for _, ev := range s.events.events {
		if q := ev.GetRunQueued(); q != nil {
			queued = q.GetRun().GetId()
		}
		if e := ev.GetRunEnded(); e != nil {
			ended = e.GetRun().GetId()
		}
	}
	assert.Equal(t, waiting.GetId(), queued)
	assert.Equal(t, queued, ended)
	last := s.events.snapshots()
	assert.Empty(t, last[len(last)-1].GetRunning(), "the last snapshot finds the queue empty")
}

func TestTheOutcomeOfARun(t *testing.T) {
	t.Parallel()
	for want, end := range map[colonyv1.RunOutcome]struct {
		res run.Result
		err error
	}{
		colonyv1.RunOutcome_RUN_OUTCOME_SUCCEEDED: {res: run.Result{Started: true}},
		colonyv1.RunOutcome_RUN_OUTCOME_FAILED:    {res: run.Result{ExitCode: 2}},
		colonyv1.RunOutcome_RUN_OUTCOME_CACHED:    {res: run.Result{Cached: true}},
		colonyv1.RunOutcome_RUN_OUTCOME_TIMED_OUT: {err: fmt.Errorf("%w after 1s", run.ErrTimedOut)},
		colonyv1.RunOutcome_RUN_OUTCOME_REPLACED:  {err: fmt.Errorf("wait: %w", queue.ErrReplaced)},
		colonyv1.RunOutcome_RUN_OUTCOME_GAVE_UP:   {err: fmt.Errorf("wait: %w", queue.ErrWaitedTooLong)},
		colonyv1.RunOutcome_RUN_OUTCOME_STOPPED:   {err: fmt.Errorf("stopped: %w", context.Canceled)},
		colonyv1.RunOutcome_RUN_OUTCOME_ERROR:     {err: errors.New("log: disk full")},
	} {
		assert.Equal(t, want, jobs.Outcome(end.res, end.err))
	}
}

func TestTrackingWithoutABusTellsNothing(t *testing.T) {
	t.Parallel()
	tracking := jobs.NewTracking(nil, nil)
	tracker := tracking.Track("", run.Environment{Name: "task_1", Repo: "acme/api"}, "test", colonyfileCommand())

	tracker.Queued()
	tracker.Started()
	tracker.Ended(run.Result{}, nil)

	assert.Empty(t, jobs.Snapshot(queue.Snapshot{}).GetRunning())
	assert.True(t, strings.HasPrefix(tracker.ID, "run-"), "an identifier of its own")
}

func TestASnapshotSaysABudgetIsProvisional(t *testing.T) {
	t.Parallel()
	q := queue.NewProvisional(queue.Budget{CPU: 2, Memory: gb}, time.Now)

	assert.True(t, jobs.Snapshot(q.Snapshot()).GetProvisional())
}

// ended are the outcomes of the runs ended, by the identifier of each run and its command.
func (r *recorded) ended() map[string]colonyv1.RunOutcome {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]colonyv1.RunOutcome{}
	for _, ev := range r.events {
		if e := ev.GetRunEnded(); e != nil {
			out[e.GetRun().GetId()+" "+e.GetRun().GetCommand()] = e.GetOutcome()
		}
	}
	return out
}

func TestARunAskedAgainOrStoppedSaysWhy(t *testing.T) {
	t.Parallel()
	s := newStack(t, slowFile, nil)
	dir := s.env(t, "task_1")
	first, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "lint"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(s.queue.Snapshot().Running) == 1 }, 10*time.Second, 5*time.Millisecond)
	second, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "lint"})
	require.NoError(t, err)
	assert.Equal(t, jobs.Ended, follow(t, first, 30*time.Second).how)
	require.Eventually(t, func() bool {
		snap := jobs.Snapshot(s.queue.Snapshot())
		return len(snap.GetRunning()) == 1 && snap.GetRunning()[0].GetId() == second.ID
	}, 10*time.Second, 5*time.Millisecond, "the place is named by the run that holds it")

	require.NoError(t, s.jobs.Stop(t.Context(), "task_1"))
	f := follow(t, second, 30*time.Second)

	require.ErrorIs(t, f.end.Err, jobs.ErrStopped)
	assert.Equal(t, map[string]colonyv1.RunOutcome{
		first.ID + " lint":  colonyv1.RunOutcome_RUN_OUTCOME_REPLACED,
		second.ID + " lint": colonyv1.RunOutcome_RUN_OUTCOME_STOPPED,
	}, s.events.ended())
}

func TestTheCommandsOfARunCarryItsIdentifier(t *testing.T) {
	t.Parallel()
	s := newStack(t, file, nil)
	dir := s.env(t, "task_1")
	job, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "check"})
	require.NoError(t, err)
	require.Equal(t, jobs.Ended, follow(t, job, 30*time.Second).how)

	assert.Equal(t, map[string]colonyv1.RunOutcome{
		job.ID + " test": colonyv1.RunOutcome_RUN_OUTCOME_SUCCEEDED,
		job.ID + " lint": colonyv1.RunOutcome_RUN_OUTCOME_FAILED,
	}, s.events.ended())
}
