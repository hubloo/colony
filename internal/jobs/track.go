package jobs

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/event"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// IDs makes the identifiers of the runs of a service: when it started, then a count, so that a run
// of a service started again never takes the identifier of one of the service before.
type IDs struct {
	prefix string
	next   atomic.Uint64
}

// NewIDs returns the identifiers of the runs of a service started at start.
func NewIDs(start time.Time) *IDs {
	return &IDs{prefix: "run-" + strconv.FormatInt(start.UnixMilli(), 36) + "-"}
}

// New is the identifier of a new run.
func (ids *IDs) New() string {
	return ids.prefix + strconv.FormatUint(ids.next.Add(1), 10)
}

// Tracking tells the subscribers of the service what happens: each command a run asks for,
// queued, started and ended with its outcome; the queue after each change, each place named by the
// identifier of its run; the environments made and removed. The commands of a run (its install,
// the steps of check) carry its identifier; a command asked by no run (base/) has one of its own.
type Tracking struct {
	bus event.Bus
	ids *IDs
	now func() time.Time
}

// NewTracking returns the tracking of the runs of a service, which publishes on bus and names the
// runs with ids; nil ids are those of a service starting now.
func NewTracking(bus event.Bus, ids *IDs) *Tracking {
	if ids == nil {
		ids = NewIDs(time.Now())
	}
	return &Tracking{bus: bus, ids: ids, now: time.Now}
}

// Track follows a command a run asks for (run.Runner.Track), the run named id; a new identifier
// when id is empty.
func (t *Tracking) Track(id string, e run.Environment, name string, c colonyfile.Command) run.Tracker {
	if id == "" {
		id = t.ids.New()
	}
	r := &tracker{t: t, run: &colonyv1.Run{
		Id: id, Environment: e.Name, Command: name, Repository: e.Repo, Cpu: c.CPU, MemoryBytes: int64(c.Memory),
	}}
	return run.Tracker{ID: id, Queued: r.queued, Started: r.started, Ended: r.ended}
}

// Created tells that an environment was made (env.Manager.Created).
func (t *Tracking) Created(rec env.Record) {
	t.publish(&colonyv1.Event{Kind: &colonyv1.Event_EnvironmentCreated{EnvironmentCreated: &colonyv1.EnvironmentCreated{Environment: EnvironmentOf(rec)}}})
}

// Removed tells that an environment was removed (env.Manager.Removed).
func (t *Tracking) Removed(rec env.Record) {
	t.publish(&colonyv1.Event{Kind: &colonyv1.Event_EnvironmentRemoved{EnvironmentRemoved: &colonyv1.EnvironmentRemoved{Environment: EnvironmentOf(rec)}}})
}

// EnvironmentOf is the environment of a record, as the API gives it.
func EnvironmentOf(rec env.Record) *colonyv1.Environment {
	out := &colonyv1.Environment{
		Name: rec.Name, State: rec.State, Status: states[rec.State], Created: timestamppb.New(rec.Created), Since: timestamppb.New(rec.Since),
		Ports: map[string]int32{}, Link: rec.Link,
	}
	for name, port := range rec.Ports {
		out.Ports[name] = int32(port) //nolint:gosec // a port fits
	}
	for _, c := range rec.Checkouts {
		if out.Repository == "" && !c.ReadOnly {
			out.Repository = c.Repo
		}
		out.Checkouts = append(out.Checkouts, &colonyv1.Checkout{
			Repository: c.Repo, Path: c.Path, Branch: c.Branch, Start: c.Start, ReadOnly: c.ReadOnly, Base: c.Base,
		})
	}
	return out
}

// states are the states of the environments, as the API gives them.
var states = map[string]colonyv1.EnvironmentState{
	env.StateCreating: colonyv1.EnvironmentState_ENVIRONMENT_STATE_CREATING,
	env.StateReady:    colonyv1.EnvironmentState_ENVIRONMENT_STATE_READY,
	env.StateParked:   colonyv1.EnvironmentState_ENVIRONMENT_STATE_PARKED,
	env.StateRemoving: colonyv1.EnvironmentState_ENVIRONMENT_STATE_REMOVING,
}

// Watch publishes the queue after each change (queue.Queue.Watch): it runs with the queue held.
func (t *Tracking) Watch(s queue.Snapshot) {
	t.publish(&colonyv1.Event{Kind: &colonyv1.Event_QueueSnapshot{QueueSnapshot: Snapshot(s)}})
}

// Snapshot is a snapshot of the queue as the API gives it, each place named by the identifier of
// its run: one asked by no run (a place a test holds) has none.
func Snapshot(s queue.Snapshot) *colonyv1.QueueSnapshot {
	out := &colonyv1.QueueSnapshot{
		Budget:      &colonyv1.Resources{Cpu: s.Budget.CPU, MemoryBytes: int64(s.Budget.Memory)},
		Used:        &colonyv1.Resources{Cpu: s.Used.CPU, MemoryBytes: int64(s.Used.Memory)},
		Provisional: s.Provisional,
	}
	for _, e := range s.Running {
		out.Running = append(out.Running, runOf(e))
	}
	for _, e := range s.Waiting {
		out.Waiting = append(out.Waiting, runOf(e))
	}
	return out
}

func runOf(e queue.Entry) *colonyv1.Run {
	return &colonyv1.Run{
		Id: e.Run.ID, Environment: e.Run.Env, Command: e.Run.Name, Repository: e.Run.Repo,
		Cpu: e.Run.CPU, MemoryBytes: int64(e.Run.Memory), Since: timestamppb.New(e.Since),
	}
}

func (t *Tracking) publish(ev *colonyv1.Event) {
	if t.bus == nil {
		return
	}
	ev.Time = timestamppb.New(t.now())
	t.bus.Publish(ev)
}

// tracker follows one command of a run.
type tracker struct {
	t   *Tracking
	run *colonyv1.Run
}

func (r *tracker) queued() {
	r.t.publish(&colonyv1.Event{Kind: &colonyv1.Event_RunQueued{RunQueued: &colonyv1.RunQueued{Run: r.run}}})
}

func (r *tracker) started() {
	r.t.publish(&colonyv1.Event{Kind: &colonyv1.Event_RunStarted{RunStarted: &colonyv1.RunStarted{Run: r.run}}})
}

func (r *tracker) ended(res run.Result, err error) {
	r.t.publish(&colonyv1.Event{Kind: &colonyv1.Event_RunEnded{RunEnded: &colonyv1.RunEnded{
		Run: r.run, Outcome: Outcome(res, err), ExitCode: int32(res.ExitCode), //nolint:gosec // an exit code fits
		Duration: durationpb.New(res.Duration),
	}}})
}

// Outcome is how a command ended, from its result and what stopped it.
func Outcome(res run.Result, err error) colonyv1.RunOutcome {
	switch {
	case errors.Is(err, run.ErrTimedOut):
		return colonyv1.RunOutcome_RUN_OUTCOME_TIMED_OUT
	case errors.Is(err, run.ErrReplaced), errors.Is(err, queue.ErrReplaced):
		return colonyv1.RunOutcome_RUN_OUTCOME_REPLACED
	case errors.Is(err, queue.ErrWaitedTooLong):
		return colonyv1.RunOutcome_RUN_OUTCOME_GAVE_UP
	case errors.Is(err, ErrStopped), errors.Is(err, context.Canceled):
		return colonyv1.RunOutcome_RUN_OUTCOME_STOPPED
	case err != nil:
		return colonyv1.RunOutcome_RUN_OUTCOME_ERROR
	case res.Cached:
		return colonyv1.RunOutcome_RUN_OUTCOME_CACHED
	case res.ExitCode == 0:
		return colonyv1.RunOutcome_RUN_OUTCOME_SUCCEEDED
	default:
		return colonyv1.RunOutcome_RUN_OUTCOME_FAILED
	}
}
