package queue_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/queue"
)

const gb = colonyfile.Memory(1 << 30)

func newQueue() *queue.Queue {
	return queue.New(queue.Budget{CPU: 8, Memory: 22 * gb}, time.Now)
}

func lint(env, repo string) queue.Run {
	return queue.Run{Env: env, Repo: repo, Name: "lint", CPU: 2, Memory: gb, Priority: queue.Normal}
}

// waiter is a run asking for its place in the background.
type waiter struct {
	run queue.Run
	got chan *queue.Lease
}

// acquireLater asks for a place in the background, once the run is waiting or running.
func acquireLater(t *testing.T, q *queue.Queue, run queue.Run) waiter {
	t.Helper()
	w := waiter{run: run, got: make(chan *queue.Lease, 1)}
	go func() {
		lease, err := q.Acquire(t.Context(), run)
		if err == nil {
			w.got <- lease
		}
		close(w.got)
	}()
	require.Eventually(t, func() bool {
		s := q.Snapshot()
		return s.Position(run.Env, run.Name) > 0 || running(s, run.Env, run.Name)
	}, 10*time.Second, time.Millisecond)
	return w
}

func running(s queue.Snapshot, env, name string) bool {
	for _, e := range s.Running {
		if e.Run.Env == env && e.Run.Name == name {
			return true
		}
	}
	return false
}

func admitted(t *testing.T, w waiter) *queue.Lease {
	t.Helper()
	select {
	case lease := <-w.got:
		require.NotNil(t, lease)
		return lease
	case <-time.After(10 * time.Second):
		t.Fatal("not admitted")
		return nil
	}
}

// notAdmitted checks a run still waits: the queue admits under its lock, so a run the snapshot
// shows waiting has no place.
func notAdmitted(t *testing.T, q *queue.Queue, w waiter) {
	t.Helper()
	assert.Positive(t, q.Snapshot().Position(w.run.Env, w.run.Name), "%s of %s is admitted", w.run.Name, w.run.Env)
	select {
	case lease := <-w.got:
		t.Fatalf("admitted %v", lease)
	default:
	}
}

func TestFourLintsInFourRepositoriesFillTheCores(t *testing.T) {
	t.Parallel()
	q := newQueue()
	var leases []*queue.Lease
	for _, repo := range []string{"a", "b", "c", "d"} {
		lease, err := q.Acquire(t.Context(), lint("env-"+repo, repo))
		require.NoError(t, err)
		leases = append(leases, lease)
	}
	s := q.Snapshot()
	assert.InDelta(t, 8, s.Used.CPU, 0.001)
	assert.Equal(t, 4*gb, s.Used.Memory)

	next := acquireLater(t, q, lint("env-e", "e"))
	notAdmitted(t, q, next)
	assert.Equal(t, 1, q.Snapshot().Position("env-e", "lint"))

	leases[0].Release()
	leases[0].Release()
	lease := admitted(t, next)
	assert.Equal(t, "env-e", lease.Run.Env)
}

func TestMemoryBoundsToo(t *testing.T) {
	t.Parallel()
	q := newQueue()
	big := queue.Run{Env: "a", Repo: "app", Name: "build", CPU: 1, Memory: 20 * gb}
	lease, err := q.Acquire(t.Context(), big)
	require.NoError(t, err)
	next := acquireLater(t, q, queue.Run{Env: "b", Repo: "app", Name: "test", CPU: 1, Memory: 3 * gb})
	notAdmitted(t, q, next)
	lease.Release()
	admitted(t, next).Release()
}

func TestConcurrencyHoldsOnlyItsCommand(t *testing.T) {
	t.Parallel()
	q := newQueue()
	e2e := func(env string) queue.Run {
		return queue.Run{Env: env, Repo: "api", Name: "test:e2e", CPU: 1, Memory: gb, Concurrency: 1}
	}
	first, err := q.Acquire(t.Context(), e2e("a"))
	require.NoError(t, err)
	second := acquireLater(t, q, e2e("b"))
	notAdmitted(t, q, second)
	// A lint of another environment passes the e2e held by its concurrency.
	other, err := q.Acquire(t.Context(), lint("c", "api"))
	require.NoError(t, err)
	other.Release()
	// The same command of another repository is not bound by it.
	elsewhere, err := q.Acquire(t.Context(), queue.Run{Env: "d", Repo: "app", Name: "test:e2e", CPU: 1, Memory: gb, Concurrency: 1})
	require.NoError(t, err)
	elsewhere.Release()

	first.Release()
	admitted(t, second).Release()
}

func TestALargeRunIsNotOvertakenByLaterSmallOnes(t *testing.T) {
	t.Parallel()
	q := newQueue()
	hold, err := q.Acquire(t.Context(), queue.Run{Env: "a", Repo: "r", Name: "x", CPU: 4, Memory: gb})
	require.NoError(t, err)
	large := acquireLater(t, q, queue.Run{Env: "b", Repo: "r", Name: "build", CPU: 6, Memory: gb, Priority: queue.Normal})
	small := acquireLater(t, q, lint("c", "r"))
	notAdmitted(t, q, small)
	hold.Release()
	admitted(t, large).Release()
	admitted(t, small).Release()
}

func TestCheckGoesFirstAndBaseLast(t *testing.T) {
	t.Parallel()
	q := newQueue()
	hold, err := q.Acquire(t.Context(), queue.Run{Env: "a", Repo: "r", Name: "x", CPU: 8, Memory: gb})
	require.NoError(t, err)
	base := acquireLater(t, q, queue.Run{Env: "base", Repo: "r", Name: "install", CPU: 8, Memory: gb, Priority: queue.Low})
	test := acquireLater(t, q, queue.Run{Env: "b", Repo: "r", Name: "test", CPU: 8, Memory: gb, Priority: queue.Normal})
	check := acquireLater(t, q, queue.Run{Env: "c", Repo: "r", Name: "check", CPU: 8, Memory: gb, Priority: queue.Gate})
	s := q.Snapshot()
	assert.Equal(t, 1, s.Position("c", "check"))
	assert.Equal(t, 2, s.Position("b", "test"))
	assert.Equal(t, 3, s.Position("base", "install"))

	hold.Release()
	admitted(t, check).Release()
	admitted(t, test).Release()
	admitted(t, base).Release()
}

func TestARerunReplacesTheRunOfItsEnvironment(t *testing.T) {
	t.Parallel()
	q := newQueue()
	first, err := q.Acquire(t.Context(), lint("a", "r"))
	require.NoError(t, err)
	second, err := q.Acquire(t.Context(), lint("a", "r"))
	require.NoError(t, err)
	select {
	case <-first.Done():
		require.ErrorIs(t, first.Cause(), queue.ErrReplaced)
	case <-time.After(10 * time.Second):
		t.Fatal("the first run was not cancelled")
	}
	assert.NoError(t, second.Cause())
	first.Release()
	second.Release()
}

func TestARerunReplacesAWaitingRun(t *testing.T) {
	t.Parallel()
	q := newQueue()
	hold, err := q.Acquire(t.Context(), queue.Run{Env: "z", Repo: "r", Name: "x", CPU: 8, Memory: gb})
	require.NoError(t, err)
	errs := make(chan error, 1)
	go func() {
		_, err := q.Acquire(t.Context(), lint("a", "r"))
		errs <- err
	}()
	require.Eventually(t, func() bool { return q.Snapshot().Position("a", "lint") == 1 }, 10*time.Second, time.Millisecond)
	again := acquireLater(t, q, lint("a", "r"))
	require.ErrorIs(t, <-errs, queue.ErrReplaced)
	assert.Len(t, q.Snapshot().Waiting, 1)
	hold.Release()
	admitted(t, again).Release()
}

// TestARunAdmittedThenReplacedGivesItsPlaceBack replaces a run in the moment it is admitted and
// not yet returned: whichever of its place or its replacement it then sees first, it gives its
// place back and says it was replaced.
func TestARunAdmittedThenReplacedGivesItsPlaceBack(t *testing.T) {
	t.Parallel()
	for range 64 {
		q := newQueue()
		var replaced atomic.Bool
		var replacement *queue.Lease
		queue.SetQueued(q, func(queue.Run) {
			if replaced.CompareAndSwap(false, true) {
				lease, err := q.Acquire(t.Context(), lint("a", "r"))
				assert.NoError(t, err)
				replacement = lease
			}
		})

		_, err := q.Acquire(t.Context(), lint("a", "r"))

		require.ErrorIs(t, err, queue.ErrReplaced)
		require.NotNil(t, replacement)
		s := q.Snapshot()
		require.Len(t, s.Running, 1, "the replacement alone holds a place")
		replacement.Release()
		require.Empty(t, q.Snapshot().Running, "a place held by no run")
	}
}

func TestARequestAlreadyGivenUpReplacesNothing(t *testing.T) {
	t.Parallel()
	q := newQueue()
	first, err := q.Acquire(t.Context(), lint("a", "r"))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = q.Acquire(ctx, lint("a", "r"))

	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, first.Cause(), "the running run goes on")
	assert.Len(t, q.Snapshot().Running, 1)
	first.Release()
}

func TestAWaitGivenUpLeavesTheQueue(t *testing.T) {
	t.Parallel()
	q := newQueue()
	hold, err := q.Acquire(t.Context(), queue.Run{Env: "z", Repo: "r", Name: "x", CPU: 8, Memory: gb})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	_, err = q.Acquire(ctx, lint("a", "r"))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Empty(t, q.Snapshot().Waiting)
	hold.Release()
	assert.Empty(t, q.Snapshot().Running)
}

func TestARunAdmittedAsItsWaitIsGivenUpGivesItsPlaceBack(t *testing.T) {
	t.Parallel()
	for range 64 {
		q := newQueue()
		ctx, cancel := context.WithCancel(t.Context())
		queue.SetQueued(q, func(queue.Run) { cancel() })

		lease, err := q.Acquire(ctx, lint("a", "r"))
		if err == nil {
			lease.Release()
		} else {
			require.ErrorIs(t, err, context.Canceled)
		}

		require.Empty(t, q.Snapshot().Running, "a place held by no run")
	}
}

func TestEveryWaitIsBounded(t *testing.T) {
	t.Parallel()
	q := queue.NewWithWait(queue.Budget{CPU: 8, Memory: 22 * gb}, time.Now, 20*time.Millisecond)
	hold, err := q.Acquire(t.Context(), queue.Run{Env: "z", Repo: "r", Name: "x", CPU: 8, Memory: gb})
	require.NoError(t, err)
	for _, run := range []queue.Run{
		lint("a", "r"),
		{Env: "a", Repo: "r", Name: "process:web", CPU: 1, Memory: gb, Priority: queue.Normal, Lasting: true},
		{Env: "a", Repo: "r", Name: "device:iphone", CPU: 1, Memory: gb, Priority: queue.Normal, Lasting: true},
	} {
		_, err := q.Acquire(t.Context(), run)
		require.ErrorIs(t, err, queue.ErrWaitedTooLong, run.Name)
		assert.Empty(t, q.Snapshot().Waiting, run.Name)
	}
	hold.Release()
	assert.Empty(t, q.Snapshot().Running)

	assert.Equal(t, queue.DefaultWait, queue.MaxWait(queue.New(queue.Budget{}, time.Now)))
	assert.Equal(t, queue.DefaultWait, queue.MaxWait(queue.NewWithWait(queue.Budget{}, time.Now, 0)))
}

func TestTooLargeForTheMac(t *testing.T) {
	t.Parallel()
	q := newQueue()
	_, err := q.Acquire(t.Context(), queue.Run{Name: "build", CPU: 16, Memory: gb})
	require.ErrorIs(t, err, queue.ErrTooLarge)
	_, err = q.Acquire(t.Context(), queue.Run{Name: "build", CPU: 1, Memory: 64 * gb})
	require.ErrorIs(t, err, queue.ErrTooLarge)
}

// TestTheBudgetIsReadUnderTheLock measures the Mac again while runs ask for their places: the race
// detector fails the test when the budget is read outside the lock.
func TestTheBudgetIsReadUnderTheLock(t *testing.T) {
	t.Parallel()
	q := newQueue()
	measured := make(chan struct{})
	go func() {
		defer close(measured)
		for range 500 {
			q.SetBudget(queue.Budget{CPU: 8, Memory: 22 * gb})
		}
	}()
	for range 500 {
		lease, err := q.Acquire(t.Context(), lint("a", "r"))
		require.NoError(t, err)
		lease.Release()
	}
	<-measured
}

func TestSnapshotListsRunningByStart(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	q := queue.New(queue.Budget{CPU: 8, Memory: 22 * gb}, clock)
	first, err := q.Acquire(t.Context(), lint("b", "r"))
	require.NoError(t, err)
	mu.Lock()
	now = now.Add(time.Second)
	mu.Unlock()
	second, err := q.Acquire(t.Context(), lint("a", "r"))
	require.NoError(t, err)
	s := q.Snapshot()
	require.Len(t, s.Running, 2)
	assert.Equal(t, "b", s.Running[0].Run.Env)
	assert.Equal(t, "a", s.Running[1].Run.Env)
	assert.Equal(t, 0, s.Position("a", "lint"))
	first.Release()
	second.Release()
}

func TestARunAskingMoreThanTheProcessesLeaveIsGivenWhatTheyLeave(t *testing.T) {
	t.Parallel()
	q := newQueue()
	metro, err := q.Acquire(t.Context(), queue.Run{Env: "a", Repo: "r", Name: "process:metro", CPU: 0.5, Memory: gb, Lasting: true})
	require.NoError(t, err)
	test, err := q.Acquire(t.Context(), queue.Run{Env: "b", Repo: "r", Name: "test", CPU: 2, Memory: gb})
	require.NoError(t, err)
	whole := acquireLater(t, q, queue.Run{Env: "c", Repo: "r", Name: "build", CPU: 8, Memory: 8 * gb, Priority: queue.Normal})
	small := acquireLater(t, q, lint("d", "r"))
	notAdmitted(t, q, whole)
	notAdmitted(t, q, small)

	test.Release()
	lease := admitted(t, whole)
	assert.InDelta(t, 7.5, lease.Run.CPU, 0.001, "what metro leaves, rather than waiting for metro for ever")
	snapshot := q.Snapshot()
	assert.LessOrEqual(t, snapshot.Used.CPU, snapshot.Budget.CPU, "never over the budget")
	lease.Release()
	admitted(t, small).Release()
	metro.Release()
}

func TestARunIsNotShrunkBelowACore(t *testing.T) {
	t.Parallel()
	q := newQueue()
	device, err := q.Acquire(t.Context(), queue.Run{Env: "a", Repo: "r", Name: "device:iphone", CPU: 7.5, Memory: gb, Lasting: true})
	require.NoError(t, err)
	build := acquireLater(t, q, queue.Run{Env: "b", Repo: "r", Name: "build", CPU: 4, Memory: gb, Priority: queue.Normal})
	notAdmitted(t, q, build)
	device.Release()
	admitted(t, build).Release()
}

func TestARunWaitingLongTakesItsTurnBeforeLaterChecks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	q := queue.New(queue.Budget{CPU: 8, Memory: 22 * gb}, clock)
	check, err := q.Acquire(t.Context(), queue.Run{Env: "a", Repo: "r", Name: "go-test", CPU: 6, Memory: gb, Priority: queue.Gate})
	require.NoError(t, err)
	build := acquireLater(t, q, queue.Run{Env: "b", Repo: "r", Name: "build", CPU: 8, Memory: gb, Priority: queue.Normal})
	early := acquireLater(t, q, queue.Run{Env: "c", Repo: "r", Name: "go-test", CPU: 6, Memory: gb, Priority: queue.Gate})
	check.Release()
	admitted(t, early).Release()

	mu.Lock()
	now = now.Add(queue.AgeAfter + time.Minute)
	mu.Unlock()
	late := acquireLater(t, q, queue.Run{Env: "e", Repo: "r", Name: "go-test", CPU: 6, Memory: gb, Priority: queue.Gate})
	admitted(t, build).Release()
	admitted(t, late).Release()
}

func TestARunWithoutPriorityWaitsAsNormal(t *testing.T) {
	t.Parallel()
	q := newQueue()
	hold, err := q.Acquire(t.Context(), queue.Run{Env: "z", Repo: "r", Name: "x", CPU: 8, Memory: gb})
	require.NoError(t, err)
	base := acquireLater(t, q, queue.Run{Env: "base", Repo: "r", Name: "install", CPU: 8, Memory: gb, Priority: queue.Low})
	none := acquireLater(t, q, queue.Run{Env: "a", Repo: "r", Name: "test", CPU: 8, Memory: gb})
	s := q.Snapshot()
	assert.Equal(t, 1, s.Position("a", "test"), "before base/")
	assert.Equal(t, 2, s.Position("base", "install"))
	hold.Release()
	admitted(t, none).Release()
	admitted(t, base).Release()
}

func TestTheRunsAdmittedTogetherStartAtTheSameTime(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	calls := 0
	// A clock a second later at each reading.
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return start.Add(time.Duration(calls) * time.Second)
	}
	q := queue.New(queue.Budget{CPU: 2, Memory: 22 * gb}, clock)
	hold, err := q.Acquire(t.Context(), queue.Run{Env: "z", Repo: "r", Name: "x", CPU: 2, Memory: gb})
	require.NoError(t, err)
	first := acquireLater(t, q, lint("a", "r"))
	second := acquireLater(t, q, lint("b", "r"))

	q.SetBudget(queue.Budget{CPU: 8, Memory: 22 * gb})

	a, b := admitted(t, first), admitted(t, second)
	assert.Equal(t, a.Since, b.Since, "one reading of the clock per round")
	a.Release()
	b.Release()
	hold.Release()
}

func TestAProvisionalBudgetStartsWhatFitsAndKeepsTheRestForTheMeasure(t *testing.T) {
	t.Parallel()
	q := queue.NewProvisional(queue.Budget{CPU: 2, Memory: 4 * gb}, time.Now)
	assert.True(t, q.Snapshot().Provisional)
	small, err := q.Acquire(t.Context(), queue.Run{Env: "a", Repo: "r", Name: "lint", CPU: 1, Memory: gb})
	require.NoError(t, err, "what fits starts at once")
	large := acquireLater(t, q, queue.Run{Env: "b", Repo: "r", Name: "build", CPU: 6, Memory: 8 * gb, Priority: queue.Normal})
	small.Release()
	notAdmitted(t, q, large)

	q.SetBudget(queue.Budget{CPU: 8, Memory: 22 * gb})

	lease := admitted(t, large)
	assert.InDelta(t, 6, lease.Run.CPU, 0.001, "all it asked, never a guess")
	assert.False(t, q.Snapshot().Provisional)
	lease.Release()
	_, err = q.Acquire(t.Context(), queue.Run{Name: "build", CPU: 16, Memory: gb})
	require.ErrorIs(t, err, queue.ErrTooLarge, "measured, a run larger than the Mac is refused")
}

func TestARunLargerThanALoweredBudgetIsGivenTheWholeBudgetOnceNothingRuns(t *testing.T) {
	t.Parallel()
	q := newQueue()
	hold, err := q.Acquire(t.Context(), queue.Run{Env: "z", Repo: "r", Name: "x", CPU: 4, Memory: gb})
	require.NoError(t, err)
	build := acquireLater(t, q, queue.Run{Env: "a", Repo: "r", Name: "build", CPU: 6, Memory: gb, Priority: queue.Normal})

	q.SetBudget(queue.Budget{CPU: 4, Memory: 22 * gb})
	notAdmitted(t, q, build)
	hold.Release()

	lease := admitted(t, build)
	assert.InDelta(t, 4, lease.Run.CPU, 0.001)
	lease.Release()
}

func TestTheBudgetChangesWhenTheMacIsMeasuredAgain(t *testing.T) {
	t.Parallel()
	q := queue.New(queue.Budget{CPU: 2, Memory: 2 * gb}, time.Now)
	hold, err := q.Acquire(t.Context(), queue.Run{Env: "a", Repo: "r", Name: "x", CPU: 2, Memory: gb})
	require.NoError(t, err)
	more := acquireLater(t, q, queue.Run{Env: "b", Repo: "r", Name: "y", CPU: 2, Memory: gb, Priority: queue.Normal})
	notAdmitted(t, q, more)
	q.SetBudget(queue.Budget{CPU: 8, Memory: 8 * gb})
	admitted(t, more).Release()
	hold.Release()
	assert.InDelta(t, 8.0, q.Snapshot().Budget.CPU, 0.001)
}

func TestAWatcherIsToldEachChangeInOrder(t *testing.T) {
	q := queue.New(queue.Budget{CPU: 2, Memory: 22 * gb}, time.Now)
	var mu sync.Mutex
	var seen []string
	q.Watch(func(s queue.Snapshot) {
		mu.Lock()
		defer mu.Unlock()
		var line strings.Builder
		for _, e := range s.Running {
			line.WriteString("run:" + e.Run.Env + " ")
		}
		for _, e := range s.Waiting {
			line.WriteString("wait:" + e.Run.Env + " ")
		}
		seen = append(seen, line.String())
	})

	first, err := q.Acquire(t.Context(), lint("a", "acme/api"))
	require.NoError(t, err)
	second := acquireLater(t, q, lint("b", "acme/api"))
	first.Release()
	admitted(t, second).Release()
	q.SetBudget(queue.Budget{CPU: 4, Memory: 22 * gb})

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"run:a ", "run:a wait:b ", "run:b ", "", ""}, seen)
}
