package jobs_test

import (
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/confinement/none"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/proc/registry"
)

const processFile = `version: 1
processes:
  api: { run: 'echo up; exec sleep 30', ready: 'log "up"', cpu: 1, memory: 256m }
  worker: { run: 'echo working; exec sleep 30', start: manual, cpu: 1, memory: 256m }
commands:
  test: { run: "echo testing", processes: [worker], cpu: 1, memory: 1g }
  check: [test]
`

// withProcesses are the jobs of the stack s, running the processes of its environments, which stop
// at the end of the test.
func withProcesses(t *testing.T, s *stack) (*jobs.Jobs, *proc.Supervisor) {
	t.Helper()
	sup := &proc.Supervisor{
		Runner: s.runner, Queue: s.queue, Confinement: none.New(), Strays: s.runner.Strays,
		Environments: registry.New(s.envs.Registry), Interval: 20 * time.Millisecond, Log: zerolog.Nop(),
	}
	t.Cleanup(func() { sup.StopAll() })
	j := jobs.New(jobs.Options{
		Envs: s.envs, Registry: s.envs.Registry, Runner: s.runner, Paths: s.paths, Queue: s.queue, Processes: sup, Log: zerolog.Nop(),
	})
	return j, sup
}

func TestTheProcessesOfAnEnvironment(t *testing.T) {
	t.Parallel()
	s := newStack(t, processFile, nil)
	dir := s.env(t, "task_1")
	j, _ := withProcesses(t, s)

	started, err := j.StartProcesses(t.Context(), dir, "")
	require.NoError(t, err)
	require.Len(t, started, 1, "those of start: auto")
	assert.Equal(t, "api", started[0].Name)
	assert.Equal(t, proc.Ready, started[0].State)

	all, err := j.Processes(dir)
	require.NoError(t, err)
	require.Len(t, all, 1)
	log, err := j.ProcessLog(dir, "api", 0)
	require.NoError(t, err)
	assert.Contains(t, log, "up")
	_, err = j.ProcessLog(dir, "nope", 10)
	require.ErrorIs(t, err, proc.ErrUnknownProcess)
	_, err = j.StartProcesses(t.Context(), dir, "nope")
	require.ErrorIs(t, err, proc.ErrUnknownProcess)

	stopped, err := j.StopProcesses(dir, "")
	require.NoError(t, err)
	assert.NotEmpty(t, stopped)
	all, err = j.Processes(dir)
	require.NoError(t, err)
	assert.Equal(t, proc.Stopped, all[0].State)
	_, err = j.Processes(t.TempDir())
	require.Error(t, err, "a folder in no environment")
}

func TestACommandStartsTheProcessesItNamesFirst(t *testing.T) {
	t.Parallel()
	s := newStack(t, processFile, nil)
	dir := s.env(t, "task_1")
	j, sup := withProcesses(t, s)

	job, err := j.Run(jobs.Request{Folder: dir, Command: "test"})
	require.NoError(t, err)
	f := follow(t, job, 60*time.Second)
	require.NoError(t, f.end.Err)

	ps := sup.Ps("task_1")
	require.Len(t, ps, 1)
	assert.Equal(t, "worker", ps[0].Name, "started before the command")
	assert.True(t, sup.Busy("task_1", time.Minute))
}

func TestAServiceWithoutProcesses(t *testing.T) {
	t.Parallel()
	s := newStack(t, processFile, nil)
	dir := s.env(t, "task_1")

	for _, err := range []error{
		func() error { _, err := s.jobs.StartProcesses(t.Context(), dir, ""); return err }(),
		func() error { _, err := s.jobs.Processes(dir); return err }(),
		func() error { _, err := s.jobs.ProcessLog(dir, "api", 0); return err }(),
		func() error { _, err := s.jobs.StopProcesses(dir, ""); return err }(),
	} {
		require.ErrorIs(t, err, jobs.ErrNoProcesses)
	}
}
