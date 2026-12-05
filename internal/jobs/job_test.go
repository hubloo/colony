package jobs_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/jobs"
)

func TestOrdinals(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]string{
		1: "1st", 2: "2nd", 3: "3rd", 4: "4th", 11: "11th", 12: "12th", 13: "13th", 21: "21st", 22: "22nd", 23: "23rd", 101: "101st", 111: "111th",
	} {
		assert.Equal(t, want, jobs.Ordinal(n), n)
	}
}

func TestACharacterCutShortWaitsForItsEnd(t *testing.T) {
	t.Parallel()
	euro := []byte("€") // three bytes
	assert.Equal(t, 0, jobs.Complete(euro[:1]))
	assert.Equal(t, 0, jobs.Complete(euro[:2]))
	assert.Equal(t, 3, jobs.Complete(euro))
	assert.Equal(t, 2, jobs.Complete(append([]byte("ab"), euro[:2]...)))
	assert.Equal(t, 2, jobs.Complete([]byte{'a', 0xff}), "a byte no character starts with goes as it is")
	assert.Equal(t, 0, jobs.Complete(nil))
}

// collect follows a job from from until it ends or a moment elapses, and gives its output and
// how it ended.
func collect(t *testing.T, job *jobs.Job, from int64) (string, jobs.Followed) {
	t.Helper()
	var out strings.Builder
	how, _ := job.Follow(t.Context(), from, func(f jobs.Frame) error {
		out.WriteString(f.Output)
		return nil
	}, 10*time.Millisecond)
	return out.String(), how
}

func TestAFollowGivesValidTextAndCharactersWhole(t *testing.T) {
	t.Parallel()
	job := jobs.NewJob("task_1", "test")
	euro := []byte("€")
	_, err := job.Write(append([]byte("price: 3"), euro[:1]...))
	require.NoError(t, err)

	out, how := collect(t, job, jobs.FromLast)
	assert.Equal(t, jobs.Pending, how)
	assert.Equal(t, "price: 3", out, "the start of a character waits for its end")

	_, err = job.Write(append(euro[1:], '\n', 0xff, '\n'))
	require.NoError(t, err)
	out, _ = collect(t, job, jobs.FromLast)
	assert.Equal(t, "€\n\uFFFD\n", out, "a byte that is no text is replaced")
}

func TestAJobKeepsTheEndOfItsOutput(t *testing.T) {
	t.Parallel()
	job := jobs.NewJob("task_1", "test")
	_, err := job.Write([]byte("head"))
	require.NoError(t, err)
	_, err = job.Write(bytes.Repeat([]byte("x"), jobs.MaxPending))
	require.NoError(t, err)

	out, _ := collect(t, job, 0)

	assert.True(t, strings.HasPrefix(out, jobs.Truncated), "the oldest went, and it says so")
	assert.Len(t, out, jobs.MaxPending+len(jobs.Truncated))
	again, _ := collect(t, job, jobs.FromLast)
	assert.Empty(t, again, "a wait gives what came since the last follow")
	far, _ := collect(t, job, 10*jobs.MaxPending)
	assert.Empty(t, far, "past the end, nothing")
}

func TestFollowersAtOnceEachGetTheWholeOutput(t *testing.T) {
	t.Parallel()
	job := jobs.NewJob("task_1", "test")
	_, err := job.Write([]byte("one\n"))
	require.NoError(t, err)

	first, _ := collect(t, job, 0)
	second, _ := collect(t, job, 0)
	_, err = job.Write([]byte("two\n"))
	require.NoError(t, err)
	job.Finish(nil, nil)
	end, how := collect(t, job, 0)

	assert.Equal(t, "one\n", first)
	assert.Equal(t, "one\n", second)
	assert.Equal(t, "one\ntwo\n", end)
	assert.Equal(t, jobs.Ended, how)
}

func TestAFrameThatCannotBeSentIsNotLost(t *testing.T) {
	t.Parallel()
	job := jobs.NewJob("task_1", "test")
	_, err := job.Write([]byte("out\n"))
	require.NoError(t, err)

	how, pos := job.Follow(t.Context(), jobs.FromLast, func(jobs.Frame) error { return assert.AnError }, time.Second)
	assert.Equal(t, jobs.Left, how)
	assert.Zero(t, pos)

	out, _ := collect(t, job, jobs.FromLast)
	assert.Equal(t, "out\n", out, "the next follow gives it")
	job.Finish(nil, nil)
	how, _ = job.Follow(t.Context(), jobs.FromLast, func(f jobs.Frame) error {
		if f.End != nil {
			return assert.AnError
		}
		return nil
	}, time.Second)
	assert.Equal(t, jobs.Left, how, "an end that cannot be sent")
}

func TestAFollowerWhoseContextEndsLeaves(t *testing.T) {
	t.Parallel()
	job := jobs.NewJob("task_1", "test")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	how, _ := job.Follow(ctx, jobs.FromLast, func(jobs.Frame) error { return nil }, time.Minute)

	assert.Equal(t, jobs.Left, how)
}
