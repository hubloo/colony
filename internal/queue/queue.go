// Package queue admits the runs of a Mac within its budget of cores and memory: a command, a
// process, a build or a device starts only when what it declares fits in what remains, all
// repositories together, and within the concurrency of its command; the others wait, in order.
package queue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/hubloo/colony/internal/colonyfile"
)

// ErrTooLarge is returned for a run that does not fit the budget of the Mac even when idle.
var ErrTooLarge = errors.New("RUN_TOO_LARGE")

// ErrReplaced is the cause of a lease cancelled because its environment ran the same command again.
var ErrReplaced = errors.New("RUN_REPLACED")

// ErrWaitedTooLong is the cause of a wait given up after the longest wait of the queue.
var ErrWaitedTooLong = errors.New("WAITED_TOO_LONG")

// DefaultWait is the longest a run waits for its place, whatever it is: a command, a process or a
// device.
const DefaultWait = 30 * time.Minute

// Priority orders the waiting runs: higher first, then by arrival. Zero is none given, which
// waits as Normal.
type Priority int

const (
	// Low is the work of base/, which never takes the place of an agent.
	Low Priority = iota + 1
	// Normal is every other run.
	Normal
	// Gate is check, which an agent waits for before it hands its work over.
	Gate
)

// Budget is what the runs of a Mac may use together.
type Budget struct {
	CPU    float64
	Memory colonyfile.Memory
}

// Run is what asks for a place.
type Run struct {
	// ID names the run it is part of, as those watching the queue know it; none when empty.
	ID   string
	Env  string
	Repo string
	// Name is the command, process, build or device the run is; one place per name per environment.
	Name   string
	CPU    float64
	Memory colonyfile.Memory
	// Concurrency bounds the runs of this name for this repository on the Mac; 0 is no bound.
	Concurrency int
	Priority    Priority
	// Lasting is a run holding its place until it is stopped (a process, a device), not until it
	// ends: a run asking more than what the lasting ones leave is given what they leave, once
	// nothing else runs, rather than waiting for them for ever and every run behind it with it.
	Lasting bool
}

// Lease is a place held by a run until it is released.
type Lease struct {
	Run     Run
	Since   time.Time
	ctx     context.Context
	cancel  context.CancelCauseFunc
	release func()
}

// Done is closed when the run must stop: replaced by a new run of its environment.
func (l *Lease) Done() <-chan struct{} { return l.ctx.Done() }

// Cause says why the lease was cancelled.
func (l *Lease) Cause() error {
	if err := context.Cause(l.ctx); err != nil {
		return fmt.Errorf("%s of %s: %w", l.Run.Name, l.Run.Env, err)
	}
	return nil
}

// Release gives the place back; calling it again does nothing.
func (l *Lease) Release() { l.release() }

type ticket struct {
	run    Run
	seq    uint64
	since  time.Time
	ready  chan *Lease
	cancel context.CancelCauseFunc
	ctx    context.Context
}

// Queue admits runs within a budget.
type Queue struct {
	mu      sync.Mutex
	budget  Budget
	now     func() time.Time
	maxWait time.Duration
	seq     uint64
	running map[*Lease]struct{}
	waiting []*ticket
	// provisional is a budget the Mac was not measured for yet: a run larger than it waits for
	// the measure rather than being refused or given less.
	provisional bool
	// queued, when set, is called once a run is queued and the lock let go, before it waits: the
	// tests reach the moments between the two.
	queued func(Run)
	// watchers are told of each change (Watch).
	watchers []func(Snapshot)
}

// New returns a queue for a budget, whose runs wait DefaultWait at most.
func New(budget Budget, now func() time.Time) *Queue {
	return NewWithWait(budget, now, DefaultWait)
}

// NewProvisional returns a queue for a budget the Mac was not measured for yet, whose runs wait
// DefaultWait at most: the runs that fit it start at once, and a larger one waits for the budget
// of the Mac (SetBudget) rather than being refused.
func NewProvisional(budget Budget, now func() time.Time) *Queue {
	q := New(budget, now)
	q.provisional = true
	return q
}

// NewWithWait returns a queue for a budget whose runs wait maxWait at most, DefaultWait when it is
// not positive.
func NewWithWait(budget Budget, now func() time.Time, maxWait time.Duration) *Queue {
	if maxWait <= 0 {
		maxWait = DefaultWait
	}
	return &Queue{budget: budget, now: now, maxWait: maxWait, running: map[*Lease]struct{}{}}
}

// Acquire waits for a place for run, until ctx ends or the longest wait of the queue passes
// (ErrWaitedTooLong). A run of the same name in the same environment, waiting or running, is
// cancelled with ErrReplaced; a request whose ctx already ended replaces nothing.
func (q *Queue) Acquire(ctx context.Context, run Run) (*Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("wait for %s: %w", run.Name, context.Cause(ctx))
	}
	q.mu.Lock()
	if !q.provisional && (run.CPU > q.budget.CPU || run.Memory > q.budget.Memory) {
		budget := q.budget
		q.mu.Unlock()
		return nil, fmt.Errorf("%w: %s asks %.1f cores and %s, the Mac gives %.1f and %s",
			ErrTooLarge, run.Name, run.CPU, run.Memory, budget.CPU, budget.Memory)
	}
	q.replace(run)
	q.seq++
	leaseCtx, cancel := context.WithCancelCause(context.Background())
	t := &ticket{run: run, seq: q.seq, since: q.now(), ready: make(chan *Lease, 1), cancel: cancel, ctx: leaseCtx}
	q.waiting = append(q.waiting, t)
	q.admit()
	q.changed()
	q.mu.Unlock()
	if q.queued != nil {
		q.queued(run)
	}

	waitCtx, stopWait := context.WithTimeoutCause(ctx, q.maxWait, fmt.Errorf("%w: %s", ErrWaitedTooLong, q.maxWait))
	defer stopWait()
	select {
	case lease := <-t.ready:
		if leaseCtx.Err() != nil {
			// Admitted and replaced at once: the place goes back, whichever came first.
			lease.Release()
			return nil, fmt.Errorf("wait for %s: %w", run.Name, context.Cause(leaseCtx))
		}
		return lease, nil
	case <-leaseCtx.Done():
		// Replaced: the place it may have been given meanwhile goes back.
		q.giveUp(t)
		return nil, fmt.Errorf("wait for %s: %w", run.Name, context.Cause(leaseCtx))
	case <-waitCtx.Done():
		q.giveUp(t)
		cause := context.Cause(waitCtx)
		cancel(cause)
		return nil, fmt.Errorf("wait for %s: %w", run.Name, cause)
	}
}

// giveUp takes a ticket out of the queue: out of the waiting runs, or out of the running ones
// when it was admitted while its run gave up, its place given to the next.
func (q *Queue) giveUp(t *ticket) {
	q.mu.Lock()
	defer q.mu.Unlock()
	select {
	case lease := <-t.ready:
		q.drop(lease)
	default:
		q.unwait(t)
	}
	q.admit()
	q.changed()
}

// replace cancels the run of the same name in the same environment.
func (q *Queue) replace(run Run) {
	for lease := range q.running {
		if lease.Run.Env == run.Env && lease.Run.Name == run.Name {
			lease.cancel(ErrReplaced)
		}
	}
	for _, t := range q.waiting {
		if t.run.Env == run.Env && t.run.Name == run.Name {
			q.unwait(t)
			t.cancel(ErrReplaced)
			break
		}
	}
}

func (q *Queue) unwait(t *ticket) {
	q.waiting = slices.DeleteFunc(q.waiting, func(w *ticket) bool { return w == t })
}

// AgeAfter is how long a run waits before it takes a step up the priorities: a large run behind
// a stream of checks takes its turn all the same.
const AgeAfter = 10 * time.Minute

// priority is the priority of a waiting run at now: its own, Normal when none is given, one step
// up for each AgeAfter it waited, Gate at most.
func priority(t *ticket, now time.Time) Priority {
	own := t.run.Priority
	if own == 0 {
		own = Normal
	}
	steps := Priority(now.Sub(t.since) / AgeAfter)
	return min(own+steps, Gate)
}

// admit starts the waiting runs that fit, in order. A run held back by its concurrency alone
// lets the next ones pass; one held back by the budget stops the round, so that a large run is
// never overtaken for ever by small ones.
func (q *Queue) admit() {
	now := q.now()
	slices.SortStableFunc(q.waiting, func(a, b *ticket) int {
		if pa, pb := priority(a, now), priority(b, now); pa != pb {
			return int(pb) - int(pa)
		}
		return int(a.seq - b.seq) //nolint:gosec // sequence numbers of one queue stay small
	})
	for i := 0; i < len(q.waiting); {
		t := q.waiting[i]
		if q.atConcurrency(t.run) {
			i++
			continue
		}
		if !q.fits(t.run) {
			if q.provisional {
				return
			}
			shrunk, ok := q.shrunk(t.run)
			if !ok {
				return
			}
			t.run = shrunk
		}
		q.waiting = slices.Delete(q.waiting, i, i+1)
		lease := &Lease{Run: t.run, Since: now, ctx: t.ctx, cancel: t.cancel}
		var once sync.Once
		lease.release = func() {
			once.Do(func() {
				q.mu.Lock()
				defer q.mu.Unlock()
				q.drop(lease)
				q.admit()
				q.changed()
			})
		}
		q.running[lease] = struct{}{}
		t.ready <- lease
	}
}

func (q *Queue) drop(lease *Lease) {
	delete(q.running, lease)
}

func (q *Queue) fits(run Run) bool {
	cpu, memory := q.used()
	return cpu+run.CPU <= q.budget.CPU && memory+run.Memory <= q.budget.Memory
}

// shrunk is run given what the lasting runs leave, when nothing but them runs and it asks more.
func (q *Queue) shrunk(run Run) (Run, bool) {
	var cpu float64
	var memory colonyfile.Memory
	for lease := range q.running {
		if !lease.Run.Lasting {
			return run, false
		}
		cpu += lease.Run.CPU
		memory += lease.Run.Memory
	}
	leftCPU, leftMemory := q.budget.CPU-cpu, q.budget.Memory-memory
	if leftCPU < 1 || leftMemory <= 0 {
		return run, false
	}
	run.CPU, run.Memory = min(run.CPU, leftCPU), min(run.Memory, leftMemory)
	return run, true
}

func (q *Queue) atConcurrency(run Run) bool {
	if run.Concurrency <= 0 {
		return false
	}
	n := 0
	for lease := range q.running {
		if lease.Run.Repo == run.Repo && lease.Run.Name == run.Name {
			n++
		}
	}
	return n >= run.Concurrency
}

func (q *Queue) used() (float64, colonyfile.Memory) {
	var cpu float64
	var memory colonyfile.Memory
	for lease := range q.running {
		cpu += lease.Run.CPU
		memory += lease.Run.Memory
	}
	return cpu, memory
}

// Entry is a run in a snapshot.
type Entry struct {
	Run   Run
	Since time.Time
}

// Snapshot is what runs and what waits, for colony queue and the messages of a wait.
type Snapshot struct {
	Budget  Budget
	Used    Budget
	Running []Entry
	Waiting []Entry
	// Provisional says the Mac was not measured yet: Budget is a guess.
	Provisional bool
}

// SetBudget changes the budget of the queue to the one of the Mac as measured, and admits what
// now fits. A waiting run larger than the budget is given the whole budget once nothing runs.
func (q *Queue) SetBudget(budget Budget) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.budget = budget
	q.provisional = false
	q.admit()
	q.changed()
}

// Watch has watch told the state of the queue after each change: a run queued, admitted,
// replaced, given up or done, the budget changed. It is told in the order of the changes, the
// queue held meanwhile: it must neither block nor call the queue.
func (q *Queue) Watch(watch func(Snapshot)) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.watchers = append(q.watchers, watch)
}

// changed tells the watchers the state of the queue; the caller holds mu.
func (q *Queue) changed() {
	if len(q.watchers) == 0 {
		return
	}
	s := q.snapshot()
	for _, watch := range q.watchers {
		watch(s)
	}
}

// Snapshot returns the state of the queue: running by start, waiting in order.
func (q *Queue) Snapshot() Snapshot {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.snapshot()
}

// snapshot is Snapshot; the caller holds mu.
func (q *Queue) snapshot() Snapshot {
	s := Snapshot{Budget: q.budget, Provisional: q.provisional}
	s.Used.CPU, s.Used.Memory = q.used()
	for lease := range q.running {
		s.Running = append(s.Running, Entry{Run: lease.Run, Since: lease.Since})
	}
	slices.SortFunc(s.Running, func(a, b Entry) int { return a.Since.Compare(b.Since) })
	for _, t := range q.waiting {
		s.Waiting = append(s.Waiting, Entry{Run: t.run, Since: t.since})
	}
	return s
}

// Position is where a run of an environment waits, 1 first; 0 when it does not wait.
func (s Snapshot) Position(env, name string) int {
	for i, e := range s.Waiting {
		if e.Run.Env == env && e.Run.Name == name {
			return i + 1
		}
	}
	return 0
}
