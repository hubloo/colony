// Package runtest is the contract every run.Strays passes.
package runtest

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/run"
)

// Spawn starts a process of the Mac carrying marker in its environment, one whose environment
// the user may read, and gives a channel closed once it ended; the process is killed at the end
// of the test if it still runs.
type Spawn func(t *testing.T, marker string) <-chan struct{}

// Strays runs the contract of what finds the processes a run left against the Strays newStrays
// returns.
func Strays(t *testing.T, newStrays func(t *testing.T) run.Strays, spawn Spawn) {
	t.Helper()

	t.Run("each run has a mark of its own", func(t *testing.T) {
		s := newStrays(t)
		a, b := s.Marker(), s.Marker()
		assert.NotEqual(t, a, b)
		for _, marker := range []string{a, b} {
			name, value, ok := strings.Cut(marker, "=")
			assert.True(t, ok && name != "" && value != "", "%q is a line NAME=value", marker)
		}
	})

	t.Run("what carries a mark is killed, never another", func(t *testing.T) {
		s := newStrays(t)
		marker := s.Marker()
		stray, kept := spawn(t, marker), spawn(t, s.Marker())
		require.Eventually(t, func() bool { return s.Kill(marker) == 1 }, 30*time.Second, 50*time.Millisecond)
		select {
		case <-stray:
		case <-time.After(30 * time.Second):
			t.Fatal("the process carrying the mark lives on")
		}
		select {
		case <-kept:
			t.Fatal("the process of another run was killed")
		default:
		}
		assert.Zero(t, s.Kill(s.Marker()), "a mark nothing carries kills nothing")
	})
}
