package jobs_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
)

const file = `version: 1
commands:
  test: { run: "echo testing $COLONY_ENV $*", cpu: 1, memory: 1g }
  lint: { run: "echo linting; exit 3", cpu: 1, memory: 1g }
  check: [test, lint]
`

func TestARunStreamsItsOutputThenItsEnd(t *testing.T) {
	t.Parallel()
	s := newStack(t, file, nil)
	dir := s.env(t, "task_1")

	f := s.runToEnd(t, filepath.Join(dir, "sub"), "test", "a b")

	assert.Equal(t, "testing task_1 a b\n", f.out)
	require.NoError(t, f.end.Err)
	require.Len(t, f.end.Results, 1)
	assert.Equal(t, "test", f.end.Results[0].Name)
	assert.Equal(t, 0, f.end.Results[0].ExitCode)

	again := s.runToEnd(t, dir, "test", "a b")
	assert.True(t, again.end.Results[0].Cached, "the same files passed")
}

func TestCheckStopsAtTheFailingStep(t *testing.T) {
	t.Parallel()
	s := newStack(t, file, nil)
	dir := s.env(t, "task_1")

	f := s.runToEnd(t, dir, "check")

	require.NoError(t, f.end.Err)
	require.Len(t, f.end.Results, 2)
	assert.Equal(t, 0, f.end.Results[0].ExitCode)
	assert.Equal(t, 3, f.end.Results[1].ExitCode)
	assert.Contains(t, f.out, "linting\n")
}

func TestARunIsRefusedOutsideAnEnvironmentAndForABadFile(t *testing.T) {
	t.Parallel()
	s := newStack(t, file, nil)
	dir := s.env(t, "task_1")
	other := s.env(t, "task_2")

	_, err := s.jobs.Run(jobs.Request{Folder: t.TempDir(), Command: "test"})
	require.ErrorIs(t, err, env.ErrEnvNotFound)
	_, err = s.jobs.Run(jobs.Request{Folder: "relative", Command: "test"})
	require.ErrorIs(t, err, jobs.ErrNotInEnvironment)

	require.NoError(t, os.Symlink(other, filepath.Join(dir, "elsewhere")))
	_, err = s.jobs.Run(jobs.Request{Folder: filepath.Join(dir, "elsewhere"), Command: "test"})
	require.ErrorIs(t, err, jobs.ErrNotInEnvironment, "a link into another environment is not this one")

	require.NoError(t, os.WriteFile(filepath.Join(dir, colonyfile.FileName), []byte("version: 1\nprocesses: { api: { run: x } }\n"), 0o600))
	_, err = s.jobs.Run(jobs.Request{Folder: dir, Command: "test"})
	require.ErrorIs(t, err, colonyfile.ErrProblems)
	require.NoError(t, os.WriteFile(filepath.Join(dir, colonyfile.FileName), []byte("version: [\n"), 0o600))
	_, err = s.jobs.Run(jobs.Request{Folder: dir, Command: "test"})
	require.ErrorIs(t, err, colonyfile.ErrInvalidFile)
	require.NoError(t, os.Remove(filepath.Join(dir, colonyfile.FileName)))
	_, err = s.jobs.Run(jobs.Request{Folder: dir, Command: "test"})
	require.ErrorIs(t, err, colonyfile.ErrNoFile)

	f := s.runToEnd(t, other, "deploy")
	require.ErrorIs(t, f.end.Err, run.ErrUnknownCommand, "refused once it runs")
}

func TestARunIsRefusedInAnEnvironmentNotReady(t *testing.T) {
	t.Parallel()
	s := newStack(t, file, nil)
	dir := s.env(t, "task_1")
	rec, err := s.envs.Registry.Load("task_1")
	require.NoError(t, err)
	rec.State = env.StateRemoving
	require.NoError(t, s.envs.Registry.Save(rec))

	_, err = s.jobs.Run(jobs.Request{Folder: dir, Command: "test"})

	require.ErrorIs(t, err, jobs.ErrNotReady)
	found, err := s.jobs.Find(dir)
	require.NoError(t, err, "it is found all the same")
	assert.Equal(t, "task_1", found.Name)
}

const slowFile = `version: 1
commands:
  test: { run: "echo first; until [ -e go ]; do sleep 0.05; done; echo second", cpu: 1, memory: 1g }
  lint: { run: "sleep 30", cpu: 1, memory: 1g }
  check: [test]
`

func TestACommandGoesOnBeyondItsWait(t *testing.T) {
	t.Parallel()
	s := newStack(t, slowFile, nil)
	dir := s.env(t, "task_1")

	job, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "test"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(s.queue.Snapshot().Running) == 1 }, 10*time.Second, 5*time.Millisecond)
	first := follow(t, job, 100*time.Millisecond)
	require.Equal(t, jobs.Pending, first.how)
	state, position := s.jobs.State(job)
	assert.Contains(t, state, "running test for")
	assert.Zero(t, position)
	// On a Mac under load, its first line may come only with the next follow.
	assert.Contains(t, []string{"", "first\n"}, first.out)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0o600))
	waited, err := s.jobs.Wait(dir, "test")
	require.NoError(t, err)
	second := follow(t, waited, 30*time.Second)
	require.Equal(t, jobs.Ended, second.how)
	// The file it waits for may change its worktree while it runs: its success is then not kept,
	// which it says.
	got := strings.TrimSuffix(first.out+second.out, "[colony: not kept in the cache of results: files changed while it ran]\n")
	assert.Equal(t, "first\nsecond\n", got, "the output since the last follow, nothing twice")
	require.NoError(t, second.end.Err)

	again := follow(t, waited, time.Second)
	assert.Equal(t, jobs.Ended, again.how, "the end stays")
	assert.Empty(t, again.out)

	_, err = s.jobs.Wait(dir, "lint")
	require.ErrorIs(t, err, jobs.ErrNothingRunning)
	assert.Contains(t, err.Error(), "run it: colony lint")
	_, err = s.jobs.Wait(dir, "seed-demo")
	require.ErrorIs(t, err, jobs.ErrNothingRunning)
	assert.Contains(t, err.Error(), "run it: colony run seed-demo", "a command of extra runs through colony run")
	_, err = s.jobs.Wait(t.TempDir(), "test")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
}

func TestAWaitingCommandKeepsItsPlace(t *testing.T) {
	t.Parallel()
	s := newStack(t, slowFile, nil)
	dir := s.env(t, "task_1")
	hold, err := s.queue.Acquire(t.Context(), queue.Run{Env: "other", Name: "build", CPU: 4, Memory: gb, Priority: queue.Normal})
	require.NoError(t, err)

	job, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "test"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return s.queue.Snapshot().Position("task_1", "test") == 1 }, 10*time.Second, 5*time.Millisecond)
	f := follow(t, job, 50*time.Millisecond)
	require.Equal(t, jobs.Pending, f.how)
	state, position := s.jobs.State(job)
	assert.Equal(t, "waiting for a place: test is 1st in the queue of the Mac, it keeps its place", state)
	assert.Equal(t, 1, position)
	assert.Equal(t, 1, s.queue.Snapshot().Position("task_1", "test"), "the follow ended, the place stays")

	hold.Release()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0o600))
	assert.Equal(t, jobs.Ended, follow(t, job, 30*time.Second).how)
}

func TestTheStateNamesThePlaceInTheQueue(t *testing.T) {
	t.Parallel()
	s := newStack(t, slowFile, nil)
	hold, err := s.queue.Acquire(t.Context(), queue.Run{Env: "other", Name: "build", CPU: 4, Memory: gb, Priority: queue.Normal})
	require.NoError(t, err)
	defer hold.Release()
	var queued []*jobs.Job
	for i, name := range []string{"task_1", "task_2", "task_3", "task_4"} {
		job, err := s.jobs.Run(jobs.Request{Folder: s.env(t, name), Command: "test"})
		require.NoError(t, err)
		require.Eventually(t, func() bool { return s.queue.Snapshot().Position(name, "test") == i+1 }, 10*time.Second, 5*time.Millisecond)
		queued = append(queued, job)
	}
	for i, want := range []string{"1st", "2nd", "3rd", "4th"} {
		state, _ := s.jobs.State(queued[i])
		assert.Contains(t, state, "test is "+want+" in the queue")
	}
}

func TestRunningAgainStartsOver(t *testing.T) {
	t.Parallel()
	s := newStack(t, slowFile, nil)
	dir := s.env(t, "task_1")
	first, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "lint"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(s.queue.Snapshot().Running) == 1 }, 10*time.Second, 5*time.Millisecond)

	second, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "lint"})
	require.NoError(t, err)

	ended := follow(t, first, 30*time.Second)
	require.Equal(t, jobs.Ended, ended.how)
	require.ErrorIs(t, ended.end.Err, run.ErrReplaced)
	assert.False(t, second.Done())
	waited, err := s.jobs.Wait(dir, "lint")
	require.NoError(t, err)
	assert.Same(t, second, waited, "a wait follows the last")
}

func TestStopStopsTheJobsOfAnEnvironment(t *testing.T) {
	t.Parallel()
	s := newStack(t, slowFile, nil)
	dir := s.env(t, "task_1")
	other := s.env(t, "task_2")
	job, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "lint"})
	require.NoError(t, err)
	kept, err := s.jobs.Run(jobs.Request{Folder: other, Command: "lint"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(s.queue.Snapshot().Running) == 2 }, 10*time.Second, 5*time.Millisecond)

	require.NoError(t, s.jobs.Stop(t.Context(), "task_1"))

	assert.True(t, job.Done())
	assert.False(t, kept.Done())
	assert.False(t, s.runner.Busy("task_1"))
	_, err = s.jobs.Wait(dir, "lint")
	require.ErrorIs(t, err, jobs.ErrNothingRunning, "a job stopped is forgotten")
}

func TestRemovingAnEnvironmentStopsItsRunsFirst(t *testing.T) {
	t.Parallel()
	s := newStack(t, slowFile, nil)
	dir := s.env(t, "task_1")
	job, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "lint"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(s.queue.Snapshot().Running) == 1 }, 10*time.Second, 5*time.Millisecond)

	require.NoError(t, s.envs.Remove(t.Context(), "task_1", true))

	assert.True(t, job.Done())
	assert.Empty(t, s.queue.Snapshot().Running)
}

func TestCloseLosesTheJobs(t *testing.T) {
	t.Parallel()
	s := newStack(t, slowFile, nil)
	dir := s.env(t, "task_1")
	job, err := s.jobs.Run(jobs.Request{Folder: dir, Command: "lint"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(s.queue.Snapshot().Running) == 1 }, 10*time.Second, 5*time.Millisecond)

	require.NoError(t, s.jobs.Close(t.Context()))

	f := follow(t, job, 5*time.Second)
	assert.Equal(t, jobs.Lost, f.how, "no end: the service went")
	assert.Nil(t, f.end)
}

func TestAJobThatEndedIsForgottenAfterAWhile(t *testing.T) {
	t.Parallel()
	s := newStack(t, file, nil)
	short := jobs.New(jobs.Options{Envs: s.envs, Registry: s.envs.Registry, Runner: s.runner, Paths: s.paths, KeepEnded: 50 * time.Millisecond})
	dir := s.env(t, "task_1")
	job, err := short.Run(jobs.Request{Folder: dir, Command: "test"})
	require.NoError(t, err)
	require.Equal(t, jobs.Ended, follow(t, job, 30*time.Second).how)

	require.Eventually(t, func() bool {
		_, err := short.Wait(dir, "test")
		return err != nil
	}, 10*time.Second, 10*time.Millisecond)
}

func TestOnRemoveRunsTheCleanupOfAnEnvironment(t *testing.T) {
	t.Parallel()
	s := newStack(t, file+"cleanup:\n  on_remove: [\"echo bye > ../bye-$COLONY_ENV\", \"exit 1\"]\n", nil)
	dir := s.env(t, "task_1")

	require.NoError(t, s.envs.Remove(t.Context(), "task_1", true))

	data, err := os.ReadFile(filepath.Join(filepath.Dir(dir), "bye-task_1"))
	require.NoError(t, err)
	assert.Equal(t, "bye\n", string(data))
}
