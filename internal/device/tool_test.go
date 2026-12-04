package device_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/device"
)

func TestACallToAToolIsCutShortAtItsBound(t *testing.T) {
	t.Parallel()
	hang := func(ctx context.Context, _ string, _ ...string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	start := time.Now()
	_, err := device.Bounded(t.Context(), hang, 20*time.Millisecond, "/sdk/platform-tools/adb", "-s", "emulator-5554", "shell", "getprop")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, err.Error(), "adb -s emulator-5554 shell: cut short after 20ms")
	assert.Less(t, time.Since(start), 10*time.Second)

	failed := func(context.Context, string, ...string) (string, error) { return "out", errors.New("exit status 1") }
	out, err := device.Bounded(t.Context(), failed, time.Minute, "adb")
	assert.Equal(t, "out", out)
	require.EqualError(t, err, "exit status 1", "a tool failing in time is its own error")
}

func TestTheToolsRunWithTheirEnvironmentAndAreKilledPastTheirBound(t *testing.T) {
	t.Parallel()
	run := device.RunTool([]string{"COLONY_TEST_VALUE=from the service"})
	out, err := run(t.Context(), "/bin/sh", "-c", `printf '%s' "$COLONY_TEST_VALUE"`)
	require.NoError(t, err)
	assert.Equal(t, "from the service", out)

	_, err = run(t.Context(), "/bin/sh", "-c", "echo broken; exit 3")
	require.ErrorContains(t, err, "exit status 3: broken")

	start := time.Now()
	_, err = device.Bounded(t.Context(), run, 50*time.Millisecond, "/bin/sleep", "30")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second, "never the 30 seconds of the tool")

	// A tool and the child it starts both stop at the bound: the whole group is killed, and a child
	// forked as the group was killed holds the call no longer than its wait for the output.
	start = time.Now()
	_, err = device.Bounded(t.Context(), run, 50*time.Millisecond, "/bin/sh", "-c", "sleep 8 & sleep 8")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 8*time.Second, "never the seconds of the tool, nor of its child")

	assert.Equal(t, device.Timeouts{Call: device.DefaultCall, Boot: device.DefaultBoot, Long: device.DefaultLong}, device.Timeouts{}.WithDefaults())
	assert.Equal(t, time.Second, device.Timeouts{Call: time.Second}.WithDefaults().Call)
}
