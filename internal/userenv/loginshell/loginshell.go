// Package loginshell is the environment of the user as their login shell exports it: run once as
// editors run it, and again when a command starts long after, for a tool installed meanwhile.
package loginshell

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/userenv"
	"github.com/hubloo/colony/pkg/kit/config"
)

// Module provides the Environment of the login shell of the user, resolved from the start of the
// service.
var Module = fx.Module("loginshell", fx.Provide(New))

const (
	// DefaultTimeout bounds a run of the login shell: past it, the shell and what it started are
	// killed.
	DefaultTimeout = 5 * time.Second
	// DefaultMaxAge is how long an environment serves the commands before the next one to start
	// resolves it again, for a tool installed meanwhile.
	DefaultMaxAge = 5 * time.Minute
	// DefaultStaleWait is how long a command waits for an environment past its age to be resolved
	// again before it starts with the one it has.
	DefaultStaleWait = time.Second
)

var (
	// ErrShellTimeout is returned when the login shell did not print its environment in time.
	ErrShellTimeout = errors.New("LOGIN_SHELL_TIMEOUT")
	// ErrNoEnvironment is returned when the login shell exited without printing its environment.
	ErrNoEnvironment = errors.New("LOGIN_SHELL_NO_ENVIRONMENT")
)

// User is the account the commands run for: its login shell and its home directory.
type User struct {
	// Shell is the login shell; empty when the record names none.
	Shell string
	// Home is the home directory; empty when the record names none.
	Home string
}

// Options tune the Environment; a zero field takes its default.
type Options struct {
	// User is the account whose shell runs; nil reads the record of the account of the process.
	User *User
	// Service is the environment of the service; nil takes the one of the process. Only the
	// variables a login shell starts from, and those of Colony, are taken from it.
	Service []string
	// Timeout bounds a run of the login shell.
	Timeout time.Duration
	// MaxAge is how long an environment serves before it is resolved again.
	MaxAge time.Duration
	// StaleWait is how long a command waits for an environment past MaxAge to be resolved again.
	StaleWait time.Duration
	// ToolDirs are the folders the fallback puts first in PATH, a leading ~/ for the home
	// directory; those that do not exist are left out.
	ToolDirs []string
}

// defaultToolDirs are where the installers of the usual tools put them, in the order a terminal
// configured by them looks: Homebrew, then the folders of the user.
var defaultToolDirs = []string{
	"~/.local/bin", "/opt/homebrew/bin", "/opt/homebrew/sbin", "/usr/local/bin", "~/go/bin",
}

func (o Options) withDefaults(ctx context.Context) Options {
	if o.User == nil {
		user := ReadUser(ctx)
		o.User = &user
	}
	if o.Service == nil {
		o.Service = config.Environ()
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.MaxAge <= 0 {
		o.MaxAge = DefaultMaxAge
	}
	if o.StaleWait <= 0 {
		o.StaleWait = DefaultStaleWait
	}
	if o.ToolDirs == nil {
		o.ToolDirs = defaultToolDirs
	}
	return o
}

type loginShell struct {
	opts Options
	log  zerolog.Logger

	// lifetime is done once the service stops, which kills a shell still running.
	lifetime context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup

	// mu guards what follows.
	mu sync.Mutex
	// env is nil until the first resolution ends.
	env        []string
	resolvedAt time.Time
	// resolving is closed when the resolution in flight ends; nil when none is.
	resolving chan struct{}
	stopped   bool
}

// New returns the Environment of the login shell of the account of the process, resolved from the
// start of the service and killed with it.
func New(lc fx.Lifecycle, log zerolog.Logger) userenv.Environment {
	return NewWithOptions(lc, log, Options{})
}

// NewWithOptions is New tuned by opts.
func NewWithOptions(lc fx.Lifecycle, log zerolog.Logger, opts Options) userenv.Environment {
	lifetime, cancel := context.WithCancel(context.Background())
	s := &loginShell{opts: opts.withDefaults(lifetime), log: log, lifetime: lifetime, cancel: cancel}
	lc.Append(fx.Hook{
		OnStart: func(context.Context) error {
			if s.opts.User.Shell == "" {
				s.log.Warn().Msg("the user record names no login shell: the commands run with the environment a login shell starts from")
			}
			s.mu.Lock()
			s.resolveLocked()
			s.mu.Unlock()
			return nil
		},
		OnStop: func(context.Context) error {
			s.mu.Lock()
			s.stopped = true
			s.mu.Unlock()
			s.cancel()
			s.wg.Wait()
			return nil
		},
	})
	return s
}

func (s *loginShell) Environ(ctx context.Context) []string {
	s.mu.Lock()
	current := s.env
	if current != nil && time.Since(s.resolvedAt) < s.opts.MaxAge {
		s.mu.Unlock()
		return current
	}
	done := s.resolveLocked()
	s.mu.Unlock()
	// An environment past its age still serves a command the shell keeps waiting; none yet is
	// worth the whole wait, which the timeout of the shell bounds.
	var stale <-chan time.Time
	if current != nil {
		timer := time.NewTimer(s.opts.StaleWait)
		defer timer.Stop()
		stale = timer.C
	}
	select {
	case <-done:
	case <-stale:
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.env == nil {
		return s.fallback()
	}
	return s.env
}

// resolveLocked starts a resolution unless one is in flight, and returns a channel closed once it
// ends. s.mu is held.
func (s *loginShell) resolveLocked() <-chan struct{} {
	if s.resolving != nil {
		return s.resolving
	}
	done := make(chan struct{})
	if s.stopped {
		close(done)
		return done
	}
	s.resolving = done
	s.wg.Go(func() {
		env := s.resolve()
		s.mu.Lock()
		switch {
		case env != nil:
			s.env = env
		case s.env == nil:
			s.env = s.fallback()
		}
		// A failure keeps the last environment until the next command past MaxAge, so that a
		// shell that hangs costs one wait per MaxAge, not one per command.
		s.resolvedAt = time.Now()
		s.resolving = nil
		s.mu.Unlock()
		close(done)
	})
	return done
}

// resolve runs the login shell and returns the environment of the commands, or nil when it fails.
func (s *loginShell) resolve() []string {
	shell := s.opts.User.Shell
	if shell == "" {
		return nil
	}
	started := time.Now()
	printed, err := run(s.lifetime, shell, s.opts.User.Home, start(s.opts.Service, *s.opts.User), s.opts.Timeout)
	if err != nil {
		if s.lifetime.Err() == nil {
			// The error says what failed, never what the shell printed.
			s.log.Warn().Err(err).Str("shell", shell).
				Msg("resolve the environment of the login shell: the commands keep the last one, else the environment a login shell starts from")
		}
		return nil
	}
	env := merge(base(s.opts.Service, *s.opts.User), printed)
	s.log.Info().Str("shell", shell).Int("variables", len(env)).Dur("took", time.Since(started)).
		Msg("resolved the environment of the login shell")
	return env
}

// fallback is the environment a login shell starts from, the folders of ToolDirs first in PATH.
func (s *loginShell) fallback() []string {
	return slices.Clip(withToolDirs(merge(base(s.opts.Service, *s.opts.User), nil), s.opts.User.Home, s.opts.ToolDirs))
}
