package strays_test

import (
	"bytes"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/rootlock"
	"github.com/hubloo/colony/internal/strays"
)

func TestTheServiceStopsWhatTheOneBeforeLeft(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	done := sleeper(t, strays.Marker(strays.Scope(root)), &syscall.SysProcAttr{Setsid: true})
	require.Eventually(t, func() bool { return strays.CountScope(strays.Scope(root)) == 1 }, 10*time.Second, 50*time.Millisecond)
	var log bytes.Buffer

	strays.StopLeftovers(rootlock.Lock{Root: root}, zerolog.New(&log))

	ended(t, done, "what the service before left lives on")
	assert.Contains(t, log.String(), `"processes":1`)

	log.Reset()
	strays.StopLeftovers(rootlock.Lock{Root: root}, zerolog.New(&log))
	assert.Empty(t, log.String(), "nothing left, nothing said")
}
