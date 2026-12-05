package device

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/hubloo/colony/internal/colonyfile"
)

// Bounds of the leases as their requests follow them.
const (
	// DefaultFollow is how long a request follows a lease before it answers that the lease goes
	// on: under the two minutes the shell of an agent gives a command.
	DefaultFollow = 90 * time.Second
	// KeepEnded is how long the end of a lease no request was given waits for the next to give it.
	KeepEnded = 15 * time.Minute
	// maxTranscript bounds what a lease keeps of what it tells: its last megabyte.
	maxTranscript = 1 << 20
)

// ErrGoesOn is returned when a request stops following a lease that goes on in the service.
var ErrGoesOn = errors.New("LEASE_GOES_ON")

// actionRun is a lease a run of a command asks: it never takes the end of another.
const actionRun = "run"

// prep is the making of a lease (a device of its pool booted for the environment, its app built and
// installed), or the install of its app again: work of the service, which outlives the request
// that asked it. Every request for the device of that profile of that environment joins it, until
// it ends: the device is released, the environment removed, the service stops, or it waited too
// long for its place.
type prep struct {
	key    use
	action string
	cancel context.CancelCauseFunc
	done   chan struct{}
	out    transcript

	// The fields below are the service's, under its lock.
	keep    bool
	state   string
	started time.Time
	ended   time.Time
	device  Device
	err     error
}

// build is the build of the app of a platform for an environment, which the leases of its devices
// of that platform share: one at a time, and stopped once none of them waits for it.
type build struct {
	cancel  context.CancelCauseFunc
	done    chan struct{}
	waiters int
	err     error
}

// action is a request acting on a device, which a release stops and waits for.
type action struct {
	key    use
	cancel context.CancelCauseFunc
	done   chan struct{}
}

// act registers a request on the device an environment holds as name until end is called; its
// context ends with a release of that device.
func (s *service) act(ctx context.Context, envName, name string) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	a := &action{key: use{envName, name}, cancel: cancel, done: make(chan struct{})}
	s.mu.Lock()
	s.actions[a] = struct{}{}
	s.mu.Unlock()
	return ctx, func() {
		s.mu.Lock()
		delete(s.actions, a)
		s.mu.Unlock()
		cancel(nil)
		close(a.done)
	}
}

// prepare gives the lease of the device an environment holds as name, made or joined: the lease in
// progress for it, whatever asked it; else, for a request that is not a run, one that ended since
// no request was given its end; else a new one. out is told what it tells from where the last
// request stopped, for wait at most (no bound when zero): past it, the lease goes on
// (ErrGoesOn). keep marks the lease kept once made.
func (s *service) prepare(ctx context.Context, env Environment, f *colonyfile.File, name string, p Profile, asked string, keep bool, out io.Writer, wait time.Duration) (*prep, error) {
	if out == nil {
		out = io.Discard
	}
	key := use{env.Name, name}
	s.mu.Lock()
	pr := s.preps[key]
	switch {
	case pr != nil:
		pr.keep = pr.keep || keep
		if s.onJoin != nil {
			s.onJoin()
		}
		_, _ = fmt.Fprintf(out, "[colony: the lease of %s goes on (%s): following it]\n", name, pr.state)
	case asked != actionRun && s.endedFor(ctx, key):
		pr = s.ended[key]
	default:
		if asked == ActionReinstall {
			if _, err := s.pool.Leased(ctx, env.Name, name); err != nil {
				s.mu.Unlock()
				return nil, err
			}
		}
		pr = s.startLocked(env, f, name, p, asked, keep)
	}
	s.mu.Unlock()
	if !pr.out.follow(ctx, out, pr.done, wait) {
		if err := context.Cause(ctx); err != nil {
			return nil, fmt.Errorf("%s %s: %w", asked, name, err)
		}
		s.mu.Lock()
		state := pr.state
		s.mu.Unlock()
		verb := "leased"
		if asked == ActionReinstall {
			verb = "installed again"
		}
		return nil, fmt.Errorf("%w: %s: still being %s (%s), it keeps its place → colony device %s %s follows it again",
			ErrGoesOn, name, verb, state, asked, name)
	}
	s.mu.Lock()
	if s.ended[key] == pr {
		delete(s.ended, key)
	}
	s.mu.Unlock()
	if keep && pr.err == nil {
		if err := s.pool.Keep(ctx, pr.device); err != nil {
			return nil, err
		}
	}
	return pr, nil
}

// endedFor says whether a lease of key ended since no request was given its end, and is still
// what it gave: a device it made still held, or a failure. The caller holds the lock.
func (s *service) endedFor(ctx context.Context, key use) bool {
	pr := s.ended[key]
	if pr == nil {
		return false
	}
	if s.now().Sub(pr.ended) > KeepEnded || (pr.err == nil && s.pool.Holds(ctx, pr.device) != nil) {
		delete(s.ended, key)
		return false
	}
	return true
}

// startLocked starts a lease for the life of the service; the caller holds the lock.
func (s *service) startLocked(env Environment, f *colonyfile.File, name string, p Profile, act string, keep bool) *prep {
	ctx, cancel := context.WithCancelCause(s.life)
	pr := &prep{
		key: use{env.Name, name}, action: act, cancel: cancel, done: make(chan struct{}), keep: keep,
		state: "waiting for its place and booting", started: s.now(),
	}
	pr.out.changed = make(chan struct{})
	delete(s.ended, pr.key)
	s.preps[pr.key] = pr
	go s.run(ctx, pr, env, f, p)
	return pr
}

// run makes a lease, then gives back a device made or held for runs alone that nothing uses, or
// whose app failed; a lease asked for is kept.
func (s *service) run(ctx context.Context, pr *prep, env Environment, f *colonyfile.File, p Profile) {
	defer pr.cancel(nil)
	used := s.pool.Use(env.Name, pr.key.as)
	d, err := s.make(ctx, pr, env, f, p)
	if cause := context.Cause(ctx); err != nil && cause != nil && !errors.Is(err, cause) {
		err = fmt.Errorf("%w: %w", cause, err)
	}
	used()
	s.mu.Lock()
	delete(s.preps, pr.key)
	pr.device, pr.err, pr.ended = d, err, s.now()
	keep := pr.keep
	s.ended[pr.key] = pr
	s.mu.Unlock()
	rest := context.WithoutCancel(ctx)
	switch {
	case err == nil && keep:
		if err := s.pool.Keep(rest, d); err != nil {
			s.log.Warn().Err(err).Str("env", env.Name).Str("device", d.Name).Msg("keep a lease")
		}
	case d.ID != "":
		_, _ = s.pool.ReturnUnused(rest, d)
	}
	close(pr.done)
}

// make leases the device of a lease, or takes the one held for a new install, then builds and
// installs its app.
func (s *service) make(ctx context.Context, pr *prep, env Environment, f *colonyfile.File, p Profile) (Device, error) {
	var d Device
	var err error
	if pr.action == ActionReinstall {
		d, err = s.pool.Leased(ctx, env.Name, pr.key.as)
	} else {
		_, _ = fmt.Fprintf(&pr.out, "[colony: leasing %s: erased, booted]\n", pr.key.as)
		d, _, err = s.pool.Lease(ctx, env.Name, env.Repo, pr.key.as, p, false)
	}
	if err != nil {
		return Device{}, err
	}
	return d, s.installApp(ctx, pr, env, f, d, p, &pr.out)
}

// setState says where a lease is.
func (s *service) setState(pr *prep, state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pr.state = state
}

// buildApp builds the target of the app of a platform for an environment, or waits for the build
// another lease of the environment started: two builds of one target in a worktree would replace
// each other. A build no lease waits for any more stops, and is waited for.
func (s *service) buildApp(ctx context.Context, env Environment, f *colonyfile.File, target string, out io.Writer) error {
	key := use{env.Name, target}
	s.mu.Lock()
	b := s.builds[key]
	if b != nil {
		_, _ = fmt.Fprintf(out, "[colony: %s is being built for another device of %s: waiting for it]\n", target, env.Name)
	} else {
		ctx, cancel := context.WithCancelCause(s.life)
		b = &build{cancel: cancel, done: make(chan struct{})}
		s.builds[key] = b
		go func() {
			err := s.apps.Build(ctx, env, f, target, out)
			cancel(nil)
			s.mu.Lock()
			if s.builds[key] == b {
				delete(s.builds, key)
			}
			b.err = err
			s.mu.Unlock()
			close(b.done)
		}()
	}
	b.waiters++
	s.mu.Unlock()
	select {
	case <-b.done:
		return b.err
	case <-ctx.Done():
		s.mu.Lock()
		b.waiters--
		last := b.waiters == 0
		if last && s.builds[key] == b {
			delete(s.builds, key)
		}
		s.mu.Unlock()
		if last {
			b.cancel(context.Cause(ctx))
			<-b.done
		}
		return fmt.Errorf("the build of %s: %w", target, context.Cause(ctx))
	}
}

// release stops every lease in progress and every request acting on the devices an environment
// holds as name (every one when empty), waits for them, then gives the devices back.
func (s *service) release(ctx context.Context, envName, name string) ([]string, error) {
	matches := func(k use) bool { return k.env == envName && (name == "" || k.as == name) }
	s.mu.Lock()
	var waits []<-chan struct{}
	for k, pr := range s.preps {
		if matches(k) {
			pr.cancel(ErrReleased)
			waits = append(waits, pr.done)
		}
	}
	for a := range s.actions {
		if matches(a.key) {
			a.cancel(ErrReleased)
			waits = append(waits, a.done)
		}
	}
	s.mu.Unlock()
	for _, done := range waits {
		select {
		case <-done:
		case <-ctx.Done():
			return nil, fmt.Errorf("release the devices of %s: %w", envName, ctx.Err())
		}
	}
	s.mu.Lock()
	for k := range s.ended {
		if matches(k) {
			delete(s.ended, k)
		}
	}
	s.mu.Unlock()
	return s.pool.Release(ctx, envName, name) //nolint:wrapcheck // names the devices
}

func (s *service) Close(ctx context.Context) error {
	s.stop()
	s.mu.Lock()
	var waits []<-chan struct{}
	for _, pr := range s.preps {
		waits = append(waits, pr.done)
	}
	for _, b := range s.builds {
		waits = append(waits, b.done)
	}
	s.mu.Unlock()
	for _, done := range waits {
		select {
		case <-done:
		case <-ctx.Done():
			return fmt.Errorf("stop the leases: %w", ctx.Err())
		}
	}
	return nil
}

// transcript is what a lease tells, kept for the requests that follow it: each starts where the
// last one stopped, so that a request asking again is given what came since.
type transcript struct {
	mu   sync.Mutex
	data []byte
	// base is the position of data[0]: what came before was dropped (maxTranscript).
	base int64
	// given is how far a request was given it.
	given   int64
	changed chan struct{}
}

func (t *transcript) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if over := len(t.data) - maxTranscript; over > 0 {
		t.data = slices.Clone(t.data[over:])
		t.base += int64(over)
	}
	close(t.changed)
	t.changed = make(chan struct{})
	return len(p), nil
}

// next gives what was told from pos, and the position after it, noting it given.
func (t *transcript) next(pos int64) ([]byte, int64, <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	pos = max(pos, t.base)
	chunk := slices.Clone(t.data[pos-t.base:])
	pos += int64(len(chunk))
	t.given = max(t.given, pos)
	return chunk, pos, t.changed
}

// follow writes to out what is told from where the last request stopped, as it comes, until done
// is closed and all is written (true), or ctx ends or wait elapses (false); wait zero is no bound.
func (t *transcript) follow(ctx context.Context, out io.Writer, done <-chan struct{}, wait time.Duration) bool {
	var timeout <-chan time.Time
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		timeout = timer.C
	}
	t.mu.Lock()
	pos := t.given
	t.mu.Unlock()
	for {
		ended := false
		select {
		case <-done:
			ended = true
		default:
		}
		chunk, next, changed := t.next(pos)
		pos = next
		if len(chunk) > 0 {
			_, _ = out.Write(chunk)
		}
		if ended {
			return true
		}
		select {
		case <-changed:
		case <-done:
		case <-ctx.Done():
			return false
		case <-timeout:
			return false
		}
	}
}
