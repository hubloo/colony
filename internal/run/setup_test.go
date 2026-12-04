package run_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/run"
)

// installIfNeeded is the install of an environment as the service runs it before a command: once
// for the same install files, a marker standing for them.
func installIfNeeded(f fixture, marker string) func(ctx context.Context) ([]run.Result, error) {
	return func(ctx context.Context) ([]run.Result, error) {
		if _, err := os.Stat(marker); err == nil {
			return nil, nil
		}
		results, err := f.runner.Run(ctx, run.Job{Env: f.env, File: f.file, Name: run.Install})
		if err == nil && len(results) == 1 && results[0].ExitCode == 0 {
			err = os.WriteFile(marker, nil, 0o600)
		}
		return results, err
	}
}

// Two commands asking at once for an environment to be set up wait for the same install instead
// of replacing one another and both failing.
func TestTwoCommandsAtOnceWaitForTheSameInstall(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	counter := filepath.Join(t.TempDir(), "installs")
	release := filepath.Join(t.TempDir(), "release")
	f.file.Install = &colonyfile.Install{Run: "echo run >> " + counter + "; while [ ! -e " + release + " ]; do sleep 0.01; done"}
	marker := filepath.Join(t.TempDir(), "installed")
	setup := run.Setup{Install: installIfNeeded(f, marker)}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	ran := make([][]run.Result, 2)
	for i := range 2 {
		wg.Go(func() { ran[i], errs[i] = f.runner.SetUp(context.Background(), f.env, setup) })
	}
	require.Eventually(t, func() bool { return runs(t, counter) == 1 }, 30*time.Second, 10*time.Millisecond)
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.Equal(t, 1, runs(t, counter), "one install, which the other waited for")
	assert.Len(t, append(ran[0], ran[1]...), 1, "the one that waited found it done")
}

func TestTheMigrationsRunAfterTheInstallUnderTheSameLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	var mu sync.Mutex
	var steps []string
	step := func(name string, code int, err error) func(context.Context) ([]run.Result, error) {
		return func(context.Context) ([]run.Result, error) {
			mu.Lock()
			steps = append(steps, name)
			mu.Unlock()
			return []run.Result{{Name: name, ExitCode: code, Started: true}}, err
		}
	}
	results, err := f.runner.SetUp(context.Background(), f.env, run.Setup{Install: step("install", 0, nil), Migrate: step("migrate", 0, nil)})
	require.NoError(t, err)
	assert.Len(t, results, 2)
	assert.Equal(t, []string{"install", "migrate"}, steps)

	steps = nil
	results, err = f.runner.SetUp(context.Background(), f.env, run.Setup{Install: step("install", 1, nil), Migrate: step("migrate", 0, nil)})
	require.NoError(t, err)
	assert.Len(t, results, 1)
	assert.Equal(t, []string{"install"}, steps, "no migration on an install that failed")

	steps = nil
	_, err = f.runner.SetUp(context.Background(), f.env, run.Setup{Install: step("install", 0, errors.New("disk full")), Migrate: step("migrate", 0, nil)})
	require.ErrorContains(t, err, "disk full")
	assert.Equal(t, []string{"install"}, steps)

	_, err = f.runner.SetUp(context.Background(), f.env, run.Setup{})
	require.NoError(t, err, "nothing to set up")
}

func TestACallerGivingUpItsWaitForTheSetupLeavesIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	holding, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := f.runner.SetUp(context.Background(), f.env, run.Setup{Install: func(context.Context) ([]run.Result, error) {
			close(holding)
			<-release
			return nil, nil
		}})
		done <- err
	}()
	<-holding
	ctx, cancel := context.WithCancel(context.Background())
	waited := make(chan error, 1)
	go func() {
		_, err := f.runner.SetUp(ctx, f.env, run.Setup{Install: func(context.Context) ([]run.Result, error) {
			t.Error("a caller that gave up runs nothing")
			return nil, nil
		}})
		waited <- err
	}()
	require.Eventually(t, func() bool { return f.runner.Busy(f.env.Name) }, 30*time.Second, 10*time.Millisecond)
	cancel()
	require.ErrorIs(t, <-waited, context.Canceled)
	close(release)
	require.NoError(t, <-done, "the setup it waited for goes on")

	other := f.env
	other.Name, other.Worktree = "task_2", t.TempDir()
	_, err := f.runner.SetUp(context.Background(), other, run.Setup{})
	require.NoError(t, err, "the lock of another worktree is another")
}

// An environment is busy while one of its runs runs or waits for its place, however long ago it
// was asked: the cleaning never takes it for idle meanwhile.
func TestAnEnvironmentIsBusyWhileARunOfItsWaitsOrRuns(t *testing.T) {
	t.Parallel()
	release := filepath.Join(t.TempDir(), "release")
	f := newFixture(t, map[string]colonyfile.Command{
		"test": {Run: "while [ ! -e " + release + " ]; do sleep 0.01; done", CPU: 8, Memory: gb},
		"lint": {Run: "true", CPU: 8, Memory: gb},
	})
	assert.False(t, f.runner.Busy(f.env.Name))
	assert.True(t, f.runner.LastActive(f.env.Name).IsZero(), "none since the service started")

	other := f.env
	other.Name, other.Worktree = "task_2", t.TempDir()
	done := make(chan error, 2)
	go func() {
		_, err := f.runner.Run(context.Background(), run.Job{Env: other, File: f.file, Name: "test"})
		done <- err
	}()
	require.Eventually(t, func() bool { return len(f.runner.Queue.Snapshot().Running) == 1 }, 30*time.Second, 10*time.Millisecond)
	go func() {
		_, err := f.runner.Run(context.Background(), run.Job{Env: f.env, File: f.file, Name: "lint"})
		done <- err
	}()
	require.Eventually(t, func() bool { return len(f.runner.Queue.Snapshot().Waiting) == 1 }, 30*time.Second, 10*time.Millisecond)
	assert.True(t, f.runner.Busy(f.env.Name), "waiting for its place")
	assert.True(t, f.runner.LastActive(f.env.Name).IsZero(), "never idle while it waits")
	assert.True(t, f.runner.Busy("task_2"), "running")

	before := time.Now()
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	require.NoError(t, <-done)
	require.NoError(t, <-done)
	assert.False(t, f.runner.Busy(f.env.Name))
	assert.False(t, f.runner.LastActive(f.env.Name).Before(before), "idle since its run ended")

	f.runner.Forget(f.env.Name)
	assert.True(t, f.runner.LastActive(f.env.Name).IsZero(), "an environment removed is forgotten")
}
