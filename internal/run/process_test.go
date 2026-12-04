package run_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/run"
)

// lockedBuffer is a buffer the reader of the output writes while the test reads.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A process that exits on its own (one that crashed) is ended with all it started, in its group
// and out of it, before anything runs it again.
func TestAProcessThatExitedIsEndedWithAllItStarted(t *testing.T) {
	t.Parallel()
	s := &strays{dir: t.TempDir()}
	pids := filepath.Join(t.TempDir(), "pids")
	var out lockedBuffer
	line := `sleep 60 & echo $! > ` + pids + `; set -m; sleep 60 & echo $! > "$STRAYS/${COLONY_RUN}"; echo crashed; exit 2`
	p, err := run.Start([]string{"/bin/bash", "-c", line}, t.TempDir(), []string{"PATH=/usr/bin:/bin", "STRAYS=" + s.dir}, &out, s)
	require.NoError(t, err)
	assert.Positive(t, p.Pid())
	select {
	case <-p.Exited():
	case <-time.After(30 * time.Second):
		t.Fatal("the process never exited")
	}
	p.End()
	code, err := p.ExitCode()
	require.NoError(t, err)
	assert.Equal(t, 2, code)
	assert.Equal(t, "crashed\n", out.String())
	dead(t, pids)
	markers := s.markers()
	require.Len(t, markers, 1)
	dead(t, filepath.Join(s.dir, strings.TrimPrefix(markers[0], "COLONY_RUN=")))
	p.End()
	assert.Len(t, s.markers(), 1, "ended once")
}

func TestAProcessStoppedGetsItsGraceThenIsKilled(t *testing.T) {
	t.Parallel()
	s := &strays{dir: t.TempDir()}
	ready := filepath.Join(t.TempDir(), "ready")
	var out lockedBuffer
	// It takes SIGTERM for nothing: only SIGKILL ends it.
	p, err := run.Start([]string{"/bin/bash", "-c", `trap '' TERM; touch ` + ready + `; while :; do sleep 0.01; done`},
		t.TempDir(), []string{"PATH=/usr/bin:/bin"}, &out, s)
	require.NoError(t, err)
	require.Eventually(t, func() bool { _, err := os.Stat(ready); return err == nil }, 30*time.Second, 10*time.Millisecond)
	p.Stop(100 * time.Millisecond)
	code, err := p.ExitCode()
	require.NoError(t, err)
	assert.Equal(t, -1, code, "killed")

	gentle, err := run.Start([]string{"/bin/bash", "-c", "sleep 60"}, t.TempDir(), []string{"PATH=/usr/bin:/bin"}, &out, s)
	require.NoError(t, err)
	began := time.Now()
	gentle.Stop(time.Hour)
	assert.Less(t, time.Since(began), 30*time.Second, "one that stops at SIGTERM is not waited for")
}

func TestAProcessThatCannotStart(t *testing.T) {
	t.Parallel()
	s := &strays{dir: t.TempDir()}
	_, err := run.Start(nil, t.TempDir(), nil, &lockedBuffer{}, s)
	require.ErrorContains(t, err, "nothing to run")
	_, err = run.Start([]string{"/no/such/program"}, t.TempDir(), nil, &lockedBuffer{}, s)
	require.ErrorContains(t, err, "start")
}

func TestTheOutputHeldByAProgramOutOfReachIsReadNoLonger(t *testing.T) {
	t.Parallel()
	s := &strays{dir: t.TempDir()}
	pids := filepath.Join(t.TempDir(), "pids")
	var out lockedBuffer
	// Out of the group and unmarked: neither kill reaches it, and it holds the output.
	p, err := run.Start([]string{"/bin/bash", "-c", `set -m; env -u COLONY_RUN sleep 60 & echo $! > ` + pids + `; echo done`},
		t.TempDir(), []string{"PATH=/usr/bin:/bin"}, &out, s)
	require.NoError(t, err)
	<-p.Exited()
	began := time.Now()
	p.End()
	assert.Less(t, time.Since(began), 30*time.Second, "the output is read no longer than its delay")
	assert.Equal(t, "done\n", out.String())
	t.Cleanup(func() {
		s := &strays{dir: filepath.Dir(pids)}
		_ = os.Rename(pids, filepath.Join(s.dir, "left"))
		s.Kill("COLONY_RUN=left")
	})
}

// SIGTERM goes to the whole group, which has its grace: a child cleaning up is not killed because
// the program of the line exited at once.
func TestAStoppedGroupHasItsGrace(t *testing.T) {
	t.Parallel()
	s := &strays{dir: t.TempDir()}
	ready, cleaned := filepath.Join(t.TempDir(), "ready"), filepath.Join(t.TempDir(), "cleaned")
	line := `( trap 'sleep 0.3; echo cleaned > ` + cleaned + `; exit 0' TERM; touch ` + ready + `; while :; do sleep 0.01; done ) & wait`
	p, err := run.Start([]string{"/bin/bash", "-c", line}, t.TempDir(), []string{"PATH=/usr/bin:/bin"}, &lockedBuffer{}, s)
	require.NoError(t, err)
	require.Eventually(t, func() bool { _, err := os.Stat(ready); return err == nil }, 30*time.Second, 10*time.Millisecond)
	p.Stop(30 * time.Second)
	assert.Equal(t, "cleaned\n", read(t, cleaned), "the child cleaned up before the group was killed")
}
