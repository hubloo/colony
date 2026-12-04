package proc_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/run"
)

func TestIdleEnvironmentsAreStopped(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{"plain": {Run: "exec sleep 30", CPU: 1, Memory: gb}})
	f.sup.Touch("task_1")
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "plain"))
	assert.Empty(t, f.sup.StopIdle(time.Hour))
	f.clock.advance(30 * time.Minute)
	f.sup.Touch("task_1")
	f.clock.advance(40 * time.Minute)
	assert.Empty(t, f.sup.StopIdle(time.Hour), "it asked something 40 minutes ago")
	f.clock.advance(time.Hour)
	assert.Equal(t, []string{"task_1/plain"}, f.sup.StopIdle(time.Hour))
	assert.Equal(t, proc.Stopped, f.state("plain"))
	assert.Empty(t, f.sup.StopIdle(time.Hour), "nothing left to stop")
}

// An environment whose command waits for its place in the queue of the Mac is not idle, however
// long ago it asked: its processes are what the command waits to reach.
func TestAnEnvironmentWhoseCommandWaitsIsNotIdle(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{"plain": {Run: "exec sleep 30", CPU: 1, Memory: gb}})
	f.file.Commands = map[string]colonyfile.Command{
		"test": {Run: "true", CPU: 1, Memory: gb},
		"hold": {Run: "exec sleep 300", CPU: 3.5, Memory: gb},
	}
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "plain"))

	other := f.env
	other.Name = "task_2"
	holding, release := context.WithCancel(t.Context())
	held := make(chan error, 1)
	go func() {
		_, err := f.runner.Run(holding, run.Job{Env: other, File: f.file, Name: "hold"})
		held <- err
	}()
	require.Eventually(t, func() bool { return len(f.q.Snapshot().Running) == 2 }, waitFor, 10*time.Millisecond, "the Mac is full")
	waiting, giveUp := context.WithCancel(t.Context())
	waited := make(chan error, 1)
	go func() {
		_, err := f.runner.Run(waiting, run.Job{Env: f.env, File: f.file, Name: "test"})
		waited <- err
	}()
	require.Eventually(t, func() bool { return f.q.Snapshot().Position("task_1", "test") == 1 }, waitFor, 10*time.Millisecond)

	f.clock.advance(2 * time.Hour)
	assert.Empty(t, f.sup.StopIdle(proc.IdleAfter), "its command waits")
	assert.True(t, f.sup.Busy("task_1", proc.IdleAfter))

	giveUp()
	require.ErrorIs(t, <-waited, context.Canceled)
	assert.Empty(t, f.sup.StopIdle(proc.IdleAfter), "its last command just ended")

	f.clock.advance(time.Hour)
	assert.Equal(t, []string{"task_1/plain"}, f.sup.StopIdle(proc.IdleAfter))
	release()
	require.ErrorIs(t, <-held, context.Canceled)
}

func TestBusyEnvironments(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{"plain": {Run: "exec sleep 30", CPU: 1, Memory: gb}})
	assert.False(t, f.sup.Busy("task_1", time.Hour), "never asked anything")
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "plain"))
	f.clock.advance(2 * time.Hour)
	assert.True(t, f.sup.Busy("task_1", time.Hour), "its process runs")
	f.sup.Stop("task_1", "")
	assert.False(t, f.sup.Busy("task_1", time.Hour))
	f.sup.Touch("task_1")
	assert.True(t, f.sup.Busy("task_1", time.Hour), "it asked something just now")
}

// syncBuffer is a log the supervisor writes to from its own goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p) //nolint:wrapcheck // a buffer of the test
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestTheCleanupOfAnEnvironmentRunsOnceItsProcessesStoppedIdle(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{"plain": {Run: "exec sleep 30", CPU: 1, Memory: gb}})
	var logs syncBuffer
	f.sup.Log = zerolog.New(&logs)
	f.file.Cleanup = &colonyfile.Cleanup{OnStop: []string{"echo stopped >> on_stop", "exit 1"}}
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "plain"))
	f.clock.advance(2 * time.Hour)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.sup.StopIdleEvery(ctx, 10*time.Millisecond, proc.IdleAfter)
	}()
	ran := filepath.Join(f.env.Worktree, "on_stop")
	require.Eventually(t, func() bool { return f.state("plain") == proc.Stopped && bytes.Contains(read(ran), []byte("stopped")) }, waitFor, 10*time.Millisecond)
	require.Eventually(t, func() bool { return strings.Contains(logs.String(), "a command of cleanup.on_stop failed") }, waitFor, 10*time.Millisecond)
	cancel()
	<-done
	assert.Contains(t, logs.String(), "stopped, its environment idle")
	assert.Equal(t, "stopped\n", string(read(ran)), "run once")
}

func read(path string) []byte {
	data, _ := os.ReadFile(path) //nolint:gosec // a file of the test
	return data
}

func TestTheCleanupOfAnEnvironmentNoOneKnows(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	var logs syncBuffer
	f.sup.Log = zerolog.New(&logs)
	f.sup.OnStop(t.Context(), "gone")
	assert.Contains(t, logs.String(), "find the environment to run its cleanup.on_stop")

	f.sup.OnStop(t.Context(), "task_1")
	f.sup.Environments = nil
	f.sup.OnStop(t.Context(), "task_1")
	assert.NotContains(t, logs.String(), "cleanup.on_stop failed", "nothing to run")
	assert.NoFileExists(t, filepath.Join(f.env.Worktree, "on_stop"))
}
