package proc

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hubloo/colony/internal/run"
)

// Touch notes that an environment asked Colony something: its processes are not idle.
func (s *Supervisor) Touch(env string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.touched == nil {
		s.touched = map[string]time.Time{}
	}
	s.touched[env] = s.now()
}

// idle says whether an environment ran no command of Colony for idle: none of its commands runs
// nor waits for its place, however long ago it was asked, and the last one ended, and the last
// request it made came, more than idle ago.
func (s *Supervisor) idle(env string, idle time.Duration) bool {
	// LastActive is read before Busy: a command starting between the two is seen busy, never taken
	// for one that never ran.
	last := s.Runner.LastActive(env)
	if s.Runner.Busy(env) {
		return false
	}
	s.mu.Lock()
	if touched := s.touched[env]; touched.After(last) {
		last = touched
	}
	s.mu.Unlock()
	return s.now().Sub(last) > idle
}

// Busy says whether an environment runs a process, or ran a command of Colony within idle.
func (s *Supervisor) Busy(env string, idle time.Duration) bool {
	return s.running(env) || !s.idle(env, idle)
}

// StopIdle stops the processes of the environments that ran no command of Colony for idle, and
// returns them as <env>/<process>.
func (s *Supervisor) StopIdle(idle time.Duration) []string {
	var stopped []string
	for _, env := range s.environments() {
		for _, name := range s.halt(s.askIdle(env, idle)) {
			stopped = append(stopped, env+"/"+name)
		}
	}
	return stopped
}

// askIdle asks the processes of an environment to stop when it is idle, decided under the lock a
// request takes to touch the environment, its commands read again there: a request or a command
// coming after finds its processes stopping, and starts them again.
func (s *Supervisor) askIdle(env string, idle time.Duration) []*process {
	if !s.idle(env, idle) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	last := s.Runner.LastActive(env)
	if touched := s.touched[env]; touched.After(last) {
		last = touched
	}
	if s.Runner.Busy(env) || s.now().Sub(last) <= idle {
		return nil
	}
	return s.ask(s.ofLocked(env, ""))
}

// StopIdleEvery stops, every interval until ctx ends, the processes of the environments that ran
// no command of Colony for idle, then runs the commands of cleanup.on_stop of each.
func (s *Supervisor) StopIdleEvery(ctx context.Context, every, idle time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.stopIdle(ctx, idle)
		}
	}
}

// stopIdle stops the processes of the idle environments, then runs their cleanup.on_stop.
func (s *Supervisor) stopIdle(ctx context.Context, idle time.Duration) {
	stopped := s.StopIdle(idle)
	var envs []string
	for _, name := range stopped {
		s.Log.Info().Str("process", name).Msg("stopped, its environment idle")
		env, _, _ := strings.Cut(name, "/")
		if !slices.Contains(envs, env) {
			envs = append(envs, env)
		}
	}
	for _, env := range envs {
		s.OnStop(ctx, env)
	}
}

// OnStop runs the commands of cleanup.on_stop of an environment whose processes stopped: commands
// of its repository, two minutes each, whose failure is logged and blocks nothing.
func (s *Supervisor) OnStop(ctx context.Context, name string) {
	if s.Environments == nil {
		return
	}
	env, err := s.Environments.Environment(ctx, name)
	if err != nil {
		s.Log.Warn().Err(err).Str("env", name).Msg("find the environment to run its cleanup.on_stop")
		return
	}
	if env.File.Cleanup == nil {
		return
	}
	for i := range env.File.Cleanup.OnStop {
		results, err := s.Runner.Run(ctx, run.Job{Env: env.Run, File: env.File, Name: run.OnStop + strconv.Itoa(i)})
		if err != nil || failed(results) {
			s.Log.Warn().Err(err).Str("env", name).Int("on_stop", i).Msg("a command of cleanup.on_stop failed")
		}
	}
}

// failed says whether one of the results is a command that failed.
func failed(results []run.Result) bool {
	return slices.ContainsFunc(results, func(res run.Result) bool { return res.ExitCode != 0 })
}
