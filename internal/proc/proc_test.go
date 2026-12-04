package proc_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
)

func TestAProcessIsReadyByItsHTTPPath(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"api": {Run: server, Port: "http", Ready: "/", CPU: 1, Memory: gb},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "api"))
	ps := f.sup.Ps("task_1")
	require.Len(t, ps, 1)
	assert.Equal(t, proc.Ready, ps[0].State)
	assert.Equal(t, f.env.Ports["http"], ps[0].Port)
	assert.Equal(t, filepath.Join(folder(f.paths, "api", "logs"), "api.log"), ps[0].Log)
	assert.InDelta(t, 0.5, f.q.Snapshot().Used.CPU, 0.001, "a process counts half a core")
	assert.Equal(t, "process:api", f.q.Snapshot().Running[0].Run.Name)
	assert.True(t, f.q.Snapshot().Running[0].Run.Lasting, "it holds its place until it stops")

	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "api"), "already ready: left as it is")
	assert.Equal(t, []string{"api"}, f.sup.Stop("task_1", "api"))
	assert.Equal(t, proc.Stopped, f.state("api"), "noted stopped once Stop returns")
	assert.Empty(t, f.q.Snapshot().Running, "its place goes back")
	assert.Empty(t, f.sup.Stop("task_1", "api"), "stopped already")

	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "api"), "started again once stopped")
	assert.Equal(t, proc.Ready, f.state("api"))
}

func TestAProcessIsReadyByALineOfItsLog(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"worker": {Run: "sleep 0.2; echo worker started; exec sleep 30", Ready: `log "worker started"`, CPU: 1, Memory: gb},
		"plain":  {Run: "exec sleep 30", CPU: 1, Memory: gb},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "worker"))
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "plain"), "no probe: ready once started")
	out, err := f.sup.Tail("task_1", "worker", 5)
	require.NoError(t, err)
	assert.Equal(t, "worker started", out)
	assert.Len(t, f.sup.Ps("task_1"), 2)
	_, err = f.sup.Tail("task_1", "nope", 5)
	require.ErrorIs(t, err, proc.ErrUnknownProcess)
	_, err = f.sup.Tail("task_1", "", 5)
	require.ErrorIs(t, err, proc.ErrUnknownProcess)
}

func TestAProcessNeverReadyFailsWithItsLog(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"api": {Run: "echo booting; exec sleep 30", Port: "http", Ready: "/health", CPU: 1, Memory: gb},
	})
	failed := make(chan error, 1)
	go func() { failed <- f.sup.Start(context.WithoutCancel(t.Context()), f.env, f.file, "api") }()
	// The time to be ready passes once it wrote what it says while it starts, however busy the Mac.
	require.Eventually(t, func() bool { return strings.Contains(f.logOf("api"), "booting") }, waitFor, 20*time.Millisecond)
	f.clock.advance(proc.ReadyWithin + time.Second)
	var err error
	select {
	case err = <-failed:
	case <-time.After(waitFor):
		t.Fatal("still starting")
	}
	require.ErrorIs(t, err, proc.ErrNotReady)
	assert.Contains(t, err.Error(), "not ready within 2m0s")
	assert.Contains(t, err.Error(), "booting")
	assert.Equal(t, proc.Crashed, f.state("api"), "not started again")
	assert.Len(t, f.strays.markers(), 1, "not started again")
	assert.Empty(t, f.q.Snapshot().Running, "its place goes back")
}

func TestACrashingProcessIsRestartedAFewTimes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"flaky": {Run: "echo up; sleep 0.1; exit 3", CPU: 1, Memory: gb},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "flaky"))
	require.Eventually(t, func() bool { return f.state("flaky") == proc.Crashed }, waitFor, 20*time.Millisecond)
	st := f.sup.Ps("task_1")[0]
	assert.Equal(t, proc.MaxRestarts, st.Restarts)
	assert.Contains(t, st.Reason, "PROCESS_CRASHED: exited 4 times in 5m0s, the last with exit code 3, left stopped")
	assert.Contains(t, st.Reason, "up")
	assert.Empty(t, f.q.Snapshot().Running)
	assert.Len(t, f.strays.markers(), proc.MaxRestarts+1, "a mark for each run")
}

func TestAProcessKilledOverAndOverIsCrashed(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"killed": {Run: "echo up; kill -KILL $$", CPU: 1, Memory: gb},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "killed"))
	require.Eventually(t, func() bool { return f.state("killed") == proc.Crashed }, waitFor, 20*time.Millisecond)
	assert.Contains(t, f.sup.Ps("task_1")[0].Reason, "the last killed by a signal")
}

func TestAProcessCrashingBeforeItIsReadyFailsItsStart(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"api": {Run: "echo cannot listen; exit 1", Port: "http", Ready: "/", CPU: 1, Memory: gb},
	})
	err := f.sup.Start(t.Context(), f.env, f.file, "api")
	require.ErrorIs(t, err, proc.ErrCrashed)
	assert.Contains(t, err.Error(), "cannot listen")
}

// A run of a process that exits unasked leaves a child in its group and one out of it, which its
// mark alone finds. Each goes with its run, before the process starts again: a child keeping the
// port of a server keeps the next run from listening.
func TestACrashedProcessIsStoppedWithWhatItStartedBeforeItStartsAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"flaky": {Run: `sleep 300 & echo $! >> grouped; ` + stray + `echo up; sleep 0.1; exit 1`, CPU: 1, Memory: gb},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "flaky"))
	require.Eventually(t, func() bool { return f.state("flaky") == proc.Crashed }, waitFor, 20*time.Millisecond)

	grouped := pids(filepath.Join(f.env.Worktree, "grouped"))
	require.Len(t, grouped, proc.MaxRestarts+1)
	assert.Eventually(t, func() bool { return gone(grouped) }, waitFor, 20*time.Millisecond, "the children in the group of each run")
	strayed := f.strays.strayPids()
	require.Len(t, strayed, proc.MaxRestarts+1)
	assert.Eventually(t, func() bool { return gone(strayed) }, waitFor, 20*time.Millisecond, "the children out of the group of each run")

	events := f.strays.noted()
	markers := f.strays.markers()
	for i := 1; i < len(markers); i++ {
		killed := slices.Index(events, "kill "+markers[i-1])
		marked := slices.Index(events, "mark "+markers[i])
		assert.True(t, killed >= 0 && killed < marked, "what run %d marked is killed before run %d starts: %v", i, i+1, events)
	}
	last := slices.Index(events, "mark "+markers[len(markers)-1])
	assert.Contains(t, events[last+1:], "kill "+markers[len(markers)-1], "declared crashed, what its last run marked is killed")
}

// restartedOnce starts a process whose first run leaves first and exits, its second leaving then,
// and returns, once it ran again, the marks of the two runs and what the stop killed.
func restartedOnce(t *testing.T, first, then string) (markers, killed []string) {
	t.Helper()
	f := newFixture(t, map[string]colonyfile.Process{
		"worker": {Run: `if [ -f again ]; then ` + then + `exec sleep 300; fi; ` + first + `touch again; exit 1`, CPU: 1, Memory: gb},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "worker"))
	require.Eventually(t, func() bool {
		return f.sup.Ps("task_1")[0].Restarts == 1 && len(f.strays.strayPids()) == 2
	}, waitFor, 20*time.Millisecond)
	markers = f.strays.markers()
	require.Len(t, markers, 2)
	before := len(f.strays.noted())
	assert.Equal(t, []string{"worker"}, f.sup.Stop("task_1", ""))
	for _, e := range f.strays.noted()[before:] {
		if marker, ok := strings.CutPrefix(e, "kill "); ok {
			killed = append(killed, marker)
		}
	}
	strayed := f.strays.strayPids()
	assert.Eventually(t, func() bool { return gone(strayed) }, waitFor, 20*time.Millisecond, "nothing any run left lives on")
	return markers, killed
}

// A process started again keeps the mark of a run before while something still carries it once
// that run ended: stopping it kills what that mark finds then.
func TestAStoppedProcessTakesWhatItsRunsBeforeStillMark(t *testing.T) {
	t.Parallel()
	markers, killed := restartedOnce(t, escaping, stray)
	assert.Contains(t, killed, markers[0], "the first run left a process its first kill missed")
	assert.Contains(t, killed, markers[1])
}

// A mark that found nothing once its run ended is forgotten: a mark is only inherited, so nothing
// can carry it again, and the stop of the process looks for it no longer.
func TestAMarkThatFoundNothingOnceItsRunEndedIsForgotten(t *testing.T) {
	t.Parallel()
	markers, killed := restartedOnce(t, stray, stray)
	assert.NotContains(t, killed, markers[0])
	assert.Contains(t, killed, markers[1])
}

func TestAProcessStoppedWhileItWaitsForItsPlaceNeverStarts(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{"api": {Run: "exec sleep 30", CPU: 1, Memory: gb}})
	f.file.Commands = map[string]colonyfile.Command{"hold": {Run: "exec sleep 300", CPU: 1, Memory: 7*gb + gb/2}}
	other := f.env
	other.Name = "task_2"
	holding, release := context.WithCancel(t.Context())
	held := make(chan error, 1)
	go func() {
		_, err := f.runner.Run(holding, run.Job{Env: other, File: f.file, Name: "hold"})
		held <- err
	}()
	require.Eventually(t, func() bool { return len(f.q.Snapshot().Running) == 1 }, waitFor, 10*time.Millisecond, "the Mac is full")

	started := make(chan error, 1)
	go func() { started <- f.sup.Start(context.WithoutCancel(t.Context()), f.env, f.file, "api") }()
	require.Eventually(t, func() bool { return f.q.Snapshot().Position("task_1", "process:api") == 1 }, waitFor, 10*time.Millisecond)
	assert.Equal(t, []string{"api"}, f.sup.Stop("task_1", "api"))
	require.ErrorIs(t, <-started, proc.ErrStopped)
	assert.Equal(t, proc.Stopped, f.state("api"))
	assert.Empty(t, f.q.Snapshot().Waiting, "it waits no longer")
	assert.NoFileExists(t, filepath.Join(folder(f.paths, "api", "logs"), "api.log"), "never started")

	release()
	require.ErrorIs(t, <-held, context.Canceled)
}

func TestStartRefuses(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"scheduler": {Run: "true", Start: "never"},
		"api":       {Run: "echo ${services.db.url}", CPU: 1, Memory: gb},
		"huge":      {Run: "true", CPU: 1, Memory: 64 * gb},
	})
	err := f.sup.Start(t.Context(), f.env, f.file, "nope")
	require.ErrorIs(t, err, proc.ErrUnknownProcess)
	assert.Contains(t, err.Error(), "api, huge, scheduler")
	require.ErrorIs(t, f.sup.Start(t.Context(), f.env, f.file, "scheduler"), proc.ErrNeverStarts)
	require.Error(t, f.sup.Start(t.Context(), f.env, f.file, "api"), "an unresolved variable")
	assert.Equal(t, proc.Crashed, f.state("api"), "said in colony ps")
	require.ErrorIs(t, f.sup.Start(t.Context(), f.env, f.file, "huge"), queue.ErrTooLarge)
	assert.Empty(t, f.q.Snapshot().Running)

	bad := f.env
	bad.Worktree = filepath.Join(t.TempDir(), "gone")
	file := &colonyfile.File{Processes: map[string]colonyfile.Process{"plain": {Run: "true", CPU: 1, Memory: gb}}}
	require.Error(t, f.sup.Start(t.Context(), bad, file, "plain"))
	assert.Empty(t, f.q.Snapshot().Running)
}

func TestStartGivesUpWithItsContext(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"api": {Run: "exec sleep 30", Port: "http", Ready: "/", CPU: 1, Memory: gb},
	})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		// Once it runs, waiting for its probe.
		for len(f.strays.markers()) == 0 {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	require.ErrorIs(t, f.sup.Start(ctx, f.env, f.file, "api"), context.Canceled)
	assert.Equal(t, proc.Starting, f.state("api"), "it goes on starting")
}

func TestLogFileFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{"plain": {Run: "true", CPU: 1, Memory: gb}})
	logs := filepath.Join(folder(f.paths, "api", "logs"), "plain.log")
	require.NoError(t, os.MkdirAll(logs, 0o750))
	err := f.sup.Start(t.Context(), f.env, f.file, "plain")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "log")
	assert.Empty(t, f.q.Snapshot().Running)
}

func TestAProcessStartedAgainIsReadyByWhatItWritesItself(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"worker": {Run: "sleep 0.5; echo worker started; exec sleep 30", Ready: `log "worker started"`, CPU: 1, Memory: gb},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "worker"))
	f.sup.Stop("task_1", "worker")
	start := time.Now()
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "worker"))
	assert.GreaterOrEqual(t, time.Since(start), 400*time.Millisecond, "the line of the run before is in its log: never taken for this one's")
}

func TestStopAllStopsEveryEnvironment(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"plain": {Run: "trap '' TERM; while true; do sleep 1; done", CPU: 1, Memory: gb},
	})
	other := f.env
	other.Name = "task_2"
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "plain"))
	require.NoError(t, f.sup.Start(t.Context(), other, f.file, "plain"))
	assert.Equal(t, []string{"task_1/plain", "task_2/plain"}, f.sup.StopAll(), "killed once SIGTERM is not enough")
	assert.Equal(t, proc.Stopped, f.state("plain"))
	assert.Empty(t, f.q.Snapshot().Running)
	assert.Empty(t, f.sup.StopAll())
	assert.Empty(t, f.sup.Ps("task_3"))
}

func TestAnEnvironmentThatGoesReleasesItsProcesses(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"plain":  {Run: "exec sleep 30", CPU: 1, Memory: gb},
		"broken": {Run: "exit 1", Ready: `log "up"`, CPU: 1, Memory: gb},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "plain"))
	require.ErrorIs(t, f.sup.Start(t.Context(), f.env, f.file, "broken"), proc.ErrCrashed)
	other := f.env
	other.Name = "task_2"
	require.NoError(t, f.sup.Start(t.Context(), other, f.file, "plain"))

	end := f.sup.Release("task_1")
	assert.Equal(t, proc.Stopped, f.state("plain"), "stopped once Release returns")
	assert.Len(t, f.q.Snapshot().Running, 1, "another environment keeps its own")
	// While the environment goes (its work looked at, its cleanup run), nothing of it starts: a
	// process would outlive its worktree.
	require.ErrorIs(t, f.sup.Start(t.Context(), f.env, f.file, "plain"), proc.ErrStopped)
	require.ErrorIs(t, f.sup.Start(t.Context(), f.env, f.file, "plain"), proc.ErrStopped, "however many times it is asked")

	end()
	end()
	assert.Empty(t, f.sup.Ps("task_1"), "forgotten once it went, the crashed one too")
	assert.False(t, f.sup.Busy("task_1", time.Hour), "what it asked is forgotten too")
	assert.Len(t, f.sup.Ps("task_2"), 1)
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "plain"), "an environment made again, or kept, under its name")
}

func TestAStartDuringARestartWaitsUntilTheProcessIsReadyAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"worker": {
			Run:   `if [ -f again ]; then sleep 0.3; echo worker up; exec sleep 300; fi; echo worker up; while [ ! -f crash ]; do sleep 0.02; done; touch again; exit 1`,
			Ready: `log "worker up"`, CPU: 1, Memory: gb,
		},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "worker"))
	require.NoError(t, os.WriteFile(filepath.Join(f.env.Worktree, "crash"), nil, 0o600))
	require.Eventually(t, func() bool { return f.sup.Ps("task_1")[0].Restarts == 1 }, waitFor, 5*time.Millisecond)
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "worker"))
	assert.Equal(t, proc.Ready, f.state("worker"), "ready again, never the run before")
	assert.Equal(t, 1, f.sup.Ps("task_1")[0].Restarts)
}

func TestStartsAtOnceShareOneProcess(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"worker": {Run: "sleep 0.3; echo worker up; exec sleep 300", Ready: `log "worker up"`, CPU: 1, Memory: gb},
	})
	errs := make(chan error, 4)
	for range 4 {
		go func() { errs <- f.sup.Start(t.Context(), f.env, f.file, "worker") }()
	}
	for range 4 {
		require.NoError(t, <-errs)
	}
	assert.Len(t, f.strays.markers(), 1, "one run for all")
	assert.Len(t, f.q.Snapshot().Running, 1)
}

func TestAStartWhileTheProcessStopsStartsItAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"slow": {Run: "trap 'echo stopping; sleep 0.5; exit 0' TERM; echo up; while true; do sleep 0.05; done", Ready: `log "up"`, CPU: 1, Memory: gb},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "slow"))
	stopped := make(chan []string, 1)
	go func() { stopped <- f.sup.Stop("task_1", "slow") }()
	require.Eventually(t, func() bool { return strings.Contains(f.logOf("slow"), "stopping") }, waitFor, 5*time.Millisecond)

	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "slow"), "once the one stopping is stopped")
	assert.Equal(t, []string{"slow"}, <-stopped)
	assert.Equal(t, proc.Ready, f.state("slow"))
	assert.Len(t, f.strays.markers(), 2, "a run of its own")
}

// stubborn is a process that says when it is asked to stop, and goes on: it is killed once the
// grace of its stop passed, which leaves a test five seconds to act while it stops.
const stubborn = "trap 'echo stopping' TERM; echo up; while true; do sleep 0.05; done"

func TestASecondStopWaitsForTheFirst(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"slow": {Run: stubborn, Ready: `log "up"`, CPU: 1, Memory: gb},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "slow"))
	first := make(chan []string, 1)
	go func() { first <- f.sup.Stop("task_1", "") }()
	require.Eventually(t, func() bool { return strings.Contains(f.logOf("slow"), "stopping") }, waitFor, 5*time.Millisecond)

	end := f.sup.Release("task_1")
	assert.Equal(t, proc.Stopped, f.state("slow"), "Release returns once it is stopped")
	assert.Equal(t, []string{"slow"}, <-first)
	end()
	assert.Empty(t, f.sup.Ps("task_1"))
}

func TestNothingStartsInAnEnvironmentBeingReleased(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"slow":  {Run: stubborn, Ready: `log "up"`, CPU: 1, Memory: gb},
		"plain": {Run: "exec sleep 300", CPU: 1, Memory: gb},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "slow"))
	released := make(chan func(), 1)
	go func() { released <- f.sup.Release("task_1") }()
	require.Eventually(t, func() bool { return strings.Contains(f.logOf("slow"), "stopping") }, waitFor, 5*time.Millisecond)
	require.ErrorIs(t, f.sup.Start(t.Context(), f.env, f.file, "plain"), proc.ErrStopped, "while its processes stop")
	end := <-released
	assert.Equal(t, proc.Stopped, f.state("slow"))
	end()
	assert.Empty(t, f.sup.Ps("task_1"))

	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "plain"), "an environment made again under its name")
	f.sup.StopAll()
	require.ErrorIs(t, f.sup.Start(t.Context(), f.env, f.file, "plain"), proc.ErrStopped, "the service stops")
}

func TestOnlyTheExitsOfTheLastFiveMinutesCount(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"flaky": {Run: `echo up; while [ ! -f exit ]; do sleep 0.02; done; rm exit; exit 1`, CPU: 1, Memory: gb},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "flaky"))
	exitOnce := func(restarts int) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(f.env.Worktree, "exit"), nil, 0o600))
		require.Eventually(t, func() bool {
			st := f.sup.Ps("task_1")[0]
			return st.Restarts == restarts || st.State == proc.Crashed
		}, waitFor, 5*time.Millisecond)
	}
	for i := 1; i <= 2*proc.MaxRestarts; i++ {
		f.clock.advance(proc.RestartsSpan + time.Second)
		exitOnce(i)
		require.NotEqual(t, proc.Crashed, f.state("flaky"), "exit %d: those before are more than five minutes old", i)
	}
	for i := 1; i <= proc.MaxRestarts; i++ {
		exitOnce(2*proc.MaxRestarts + i)
	}
	assert.Equal(t, proc.Crashed, f.state("flaky"), "four exits in five minutes")
}

// The group of a process has the grace of its stop: a child still saving its work once the program
// of the line exited is not killed at once.
func TestTheGroupOfAProcessHasTheGraceOfItsStop(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Process{
		"api": {
			Run:   `(trap 'sleep 0.3; echo saved > saved; exit 0' TERM; echo child up; while true; do sleep 0.05; done) & wait`,
			Ready: `log "child up"`, CPU: 1, Memory: gb,
		},
	})
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "api"))
	assert.Equal(t, []string{"api"}, f.sup.Stop("task_1", "api"))
	assert.FileExists(t, filepath.Join(f.env.Worktree, "saved"), "the child had the time to save")
}
