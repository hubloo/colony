package gc_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/gc"
)

// activity is what runs: the environments busy now, and when each last ran.
type activity struct {
	busy map[string]bool
	last map[string]time.Time
}

func (a activity) Busy(env string) bool            { return a.busy[env] }
func (a activity) LastActive(env string) time.Time { return a.last[env] }

func TestAnEnvironmentIsBusyWhileItRunsAndForAWhileAfter(t *testing.T) {
	t.Parallel()
	now := time.Now()
	a := activity{
		busy: map[string]bool{"running": true},
		last: map[string]time.Time{"just_ran": now.Add(-time.Minute), "ran_long_ago": now.Add(-gc.Idle - time.Minute)},
	}
	busy := gc.BusyOf(a, func() time.Time { return now })

	assert.True(t, busy("running"))
	assert.True(t, busy("just_ran"))
	assert.False(t, busy("ran_long_ago"))
	assert.False(t, busy("never_ran"), "nothing ran since the service started")
}

func TestKeepRunsAPassAtOnceThenEveryInterval(t *testing.T) {
	t.Parallel()
	c := opened(t)
	old := time.Now().Add(-20 * 24 * time.Hour)
	logs := must(repoPaths(t, c.Paths, shop).Logs("task_gone"))
	write(t, filepath.Join(logs, "test.log"), "old", old)
	require.NoError(t, os.Chtimes(logs, old, old))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)
		c.Keep(ctx, time.Hour)
	}()

	require.Eventually(t, func() bool {
		_, err := os.Stat(logs)
		return os.IsNotExist(err)
	}, 30*time.Second, 10*time.Millisecond, "a pass at once")
	cancel()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		require.Fail(t, "Keep did not stop")
	}
}
