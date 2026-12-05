package proc

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/run"
)

// StartFresh starts what a command with database: fresh needs before its run, on the values of
// that run: env names its database (run.Environment.Fresh), own is the environment as its other
// commands see it. The processes of the dependencies start first, on their own values, as for any
// command naming processes; then each process the command names is stopped when it runs, started
// again as env, and waited for until it is ready. back puts them back once the run ended: each is
// stopped, and those that ran before start again on the values of the environment, the end of the
// run not waiting for them to be ready. One run of an environment at a time has its processes on a
// database of its own: another waits until the first put them back.
func (s *Supervisor) StartFresh(ctx context.Context, env, own run.Environment, f *colonyfile.File, name string) (back func(), err error) {
	c, ok := lookup(f, name)
	if !ok || len(c.Processes) == 0 {
		return func() {}, nil
	}
	if err := s.StartDependencies(ctx, own, f); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	leave, err := s.freshTurn(ctx, own.Name)
	if err != nil {
		return nil, err
	}
	var ran []string
	for _, p := range c.Processes {
		if s.live(own.Name, p) {
			ran = append(ran, p)
		}
	}
	s.stopNamed(own.Name, c.Processes)
	var once sync.Once
	back = func() {
		once.Do(func() {
			defer leave()
			s.stopNamed(own.Name, c.Processes)
			for _, p := range ran {
				s.startAgain(own, f, p)
			}
		})
	}
	for _, p := range c.Processes {
		if err := s.Start(ctx, env, f, p); err != nil {
			back()
			return nil, fmt.Errorf("%s needs %s: %w", name, p, err)
		}
	}
	return back, nil
}

// freshTurn waits for the turn of an environment to run its processes on a database of its own,
// until ctx ends, and returns what gives it to the next.
func (s *Supervisor) freshTurn(ctx context.Context, env string) (func(), error) {
	for {
		s.mu.Lock()
		if s.fresh == nil {
			s.fresh = map[string]chan struct{}{}
		}
		held, busy := s.fresh[env]
		if !busy {
			mine := make(chan struct{})
			s.fresh[env] = mine
			s.mu.Unlock()
			return func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				delete(s.fresh, env)
				close(mine)
			}, nil
		}
		s.mu.Unlock()
		select {
		case <-held:
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for the processes of %s, on the database of another run: %w", env, ctx.Err())
		}
	}
}

// live says whether a process of an environment is starting or ready, and not asked to stop.
func (s *Supervisor) live(env, name string) bool {
	for _, p := range s.of(env, name) {
		p.mu.Lock()
		live := (p.status.State == Starting || p.status.State == Ready) && p.ending == ""
		p.mu.Unlock()
		if live {
			return true
		}
	}
	return false
}

// stopNamed stops the processes of an environment names, at once, and returns once they are.
func (s *Supervisor) stopNamed(env string, names []string) {
	var procs []*process
	for _, name := range names {
		procs = append(procs, s.of(env, name)...)
	}
	s.halt(s.ask(procs))
}

// startAgain starts a process of an environment again without waiting for it to be ready: a
// failure is logged, and one refused because the environment or the service goes is not.
func (s *Supervisor) startAgain(env run.Environment, f *colonyfile.File, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), stopWait)
	defer cancel()
	if _, err := s.start(ctx, env, f, name, name); err != nil && !errors.Is(err, ErrStopped) {
		s.Log.Warn().Err(err).Str("env", env.Name).Str("process", name).Msg("not started again on the database of its environment")
	}
}
