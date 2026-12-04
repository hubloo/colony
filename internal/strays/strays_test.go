package strays_test

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/strays"
)

// TestMain sleeps when asked, a program whose environment macOS lets its user read (it hides the
// environment of the programs of the system).
func TestMain(m *testing.M) {
	if os.Getenv("STRAYS_SLEEP") != "" {
		time.Sleep(time.Minute)
		return
	}
	os.Exit(m.Run())
}

// sleeper starts a process carrying marker, killed at the end of the test if it still runs.
func sleeper(t *testing.T, marker string, attr *syscall.SysProcAttr) <-chan struct{} {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(context.Background(), self, "-test.run=^$")
	cmd.Env = append(os.Environ(), "STRAYS_SLEEP=1", marker)
	cmd.SysProcAttr = attr
	require.NoError(t, cmd.Start())
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
	})
	return done
}

func ended(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal(what)
	}
}

func TestAProcessLeavingItsGroupIsFoundByItsMark(t *testing.T) {
	t.Parallel()
	scope := strays.Scope(t.TempDir())
	marker := strays.Marker(scope)
	// A daemon: a session of its own, out of the group of the run.
	done := sleeper(t, marker, &syscall.SysProcAttr{Setsid: true})
	otherDone := sleeper(t, strays.Marker(strays.Scope(t.TempDir())), nil)

	require.Eventually(t, func() bool { return strays.Kill(marker) == 1 }, 10*time.Second, 50*time.Millisecond,
		"the process of the run, never another")
	ended(t, done, "the stray lives on")
	assert.Zero(t, strays.Kill(""))
	select {
	case <-otherDone:
		t.Fatal("the process of another run was killed")
	default:
	}
}

func TestTheServiceFindsWhatItLeftBeforeItStarted(t *testing.T) {
	t.Parallel()
	scope := strays.Scope(t.TempDir())
	done := sleeper(t, strays.Marker(scope), &syscall.SysProcAttr{Setsid: true})
	otherDone := sleeper(t, strays.Marker(strays.Scope(t.TempDir())), nil)

	require.Eventually(t, func() bool { return strays.CountScope(scope) == 1 }, 10*time.Second, 50*time.Millisecond, "counted, not killed")
	require.Eventually(t, func() bool { return strays.KillScope(scope) == 1 }, 10*time.Second, 50*time.Millisecond,
		"what a run of its root left, never what another root runs")
	ended(t, done, "what the service left lives on")
	select {
	case <-otherDone:
		t.Fatal("the process of another root was killed")
	default:
	}
}

func TestTheMarksOfARootShareItsScope(t *testing.T) {
	t.Parallel()
	scope := strays.Scope("/Users/you/.colony")
	assert.Equal(t, scope, strays.Scope("/Users/you/.colony"))
	assert.NotEqual(t, scope, strays.Scope("/Volumes/Colony"))
	assert.Regexp(t, `^COLONY_RUN=[0-9a-f]{12}\.$`, scope)
	first, second := strays.Marker(scope), strays.Marker(scope)
	assert.NotEqual(t, first, second)
	assert.Regexp(t, `^COLONY_RUN=[0-9a-f]{12}\.[0-9a-f]{24}$`, first)
}
