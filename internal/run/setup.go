package run

import (
	"context"
	"fmt"
	"time"
)

// Setup brings an environment up to date before its commands run, a step after the other until
// one fails. Each step decides whether it has work: an install done for the same install files
// does nothing.
type Setup struct {
	// Install brings the install of the environment in line with its install files.
	Install func(ctx context.Context) ([]Result, error)
	// Migrate brings the data of the environment in line with its worktree; nil without data.
	Migrate func(ctx context.Context) ([]Result, error)
}

// SetUp runs the setup of an environment one caller at a time, under the lock of its worktree: a
// command asking while another sets the environment up waits for that setup, then finds the
// install done, instead of replacing it and both failing. The migrations run under the same lock,
// after the install. A caller giving up its wait (ctx) leaves the setup running to the one it
// waits for.
func (r *Runner) SetUp(ctx context.Context, env Environment, s Setup) ([]Result, error) {
	defer r.enter(env.Name)()
	unlock, err := r.lockWorktree(ctx, env.Worktree)
	if err != nil {
		return nil, err
	}
	defer unlock()
	var results []Result
	for _, step := range []func(context.Context) ([]Result, error){s.Install, s.Migrate} {
		if step == nil {
			continue
		}
		ran, err := step(ctx)
		results = append(results, ran...)
		if err != nil || failed(ran) {
			return results, err
		}
	}
	return results, nil
}

// lockWorktree waits for the lock of the setup of a worktree until ctx ends, and returns what
// gives it to the next.
func (r *Runner) lockWorktree(ctx context.Context, dir string) (func(), error) {
	r.setupsMu.Lock()
	if r.setups == nil {
		r.setups = map[string]*worktreeTurn{}
	}
	lock, ok := r.setups[dir]
	if !ok {
		lock = &worktreeTurn{held: make(chan struct{}, 1)}
		r.setups[dir] = lock
	}
	lock.users++
	r.setupsMu.Unlock()
	leave := func() {
		r.setupsMu.Lock()
		defer r.setupsMu.Unlock()
		if lock.users--; lock.users == 0 {
			delete(r.setups, dir)
		}
	}
	select {
	case lock.held <- struct{}{}:
		return func() {
			<-lock.held
			leave()
		}, nil
	case <-ctx.Done():
		leave()
		return nil, fmt.Errorf("wait for the setup of the environment: %w", ctx.Err())
	}
}

// failed says whether one of the results is a command that failed.
func failed(results []Result) bool {
	for _, res := range results {
		if res.ExitCode != 0 {
			return true
		}
	}
	return false
}

// activity is what an environment runs: its runs running or waiting, and when the last ended.
type activity struct {
	runs int
	last time.Time
}

// enter counts a run of an environment from its request to its end, its wait for a place
// included, and returns what counts it out.
func (r *Runner) enter(env string) func() {
	r.activeMu.Lock()
	defer r.activeMu.Unlock()
	if r.active == nil {
		r.active = map[string]*activity{}
	}
	a, ok := r.active[env]
	if !ok {
		a = &activity{}
		r.active[env] = a
	}
	a.runs++
	return func() {
		r.activeMu.Lock()
		defer r.activeMu.Unlock()
		a.runs--
		a.last = r.now()
	}
}

// Busy says whether an environment has a run running or waiting for its place: an environment is
// never idle while one of its commands waits, however long ago it was asked.
func (r *Runner) Busy(env string) bool {
	r.activeMu.Lock()
	defer r.activeMu.Unlock()
	a, ok := r.active[env]
	return ok && a.runs > 0
}

// LastActive is when the last run of an environment ended; zero when none ended since the service
// started, and when one runs or waits now (Busy).
func (r *Runner) LastActive(env string) time.Time {
	r.activeMu.Lock()
	defer r.activeMu.Unlock()
	a, ok := r.active[env]
	if !ok || a.runs > 0 {
		return time.Time{}
	}
	return a.last
}

// Forget drops what the runner knows of the activity of an environment, once it is removed.
func (r *Runner) Forget(env string) {
	r.activeMu.Lock()
	defer r.activeMu.Unlock()
	if a, ok := r.active[env]; ok && a.runs == 0 {
		delete(r.active, env)
	}
}
