package jobs

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/rs/zerolog"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/generated"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/vars"
)

// forgetTimeout bounds what forgetting an environment removed waits for: the lock of the file of
// the generated values of its workspace.
const forgetTimeout = 30 * time.Second

// MockValues gives the commands of an environment of the registry, over what values gives, the
// URLs of the mocks of its colony.yaml (${services.<mock>.url}), where l answers them: made of the
// name of the environment and of when it was made. base/ reaches no mock, nor does what has no
// record: a variable naming one is left out of the commands of base/. The mocks not served, a
// command of an environment declaring one is refused before values runs: it claims no part of a
// service, nor makes a value, for a command that does not run.
func MockValues(values func(ctx context.Context, e run.Environment, f *colonyfile.File) (vars.Values, error), registry env.Registry, l *mock.Listener) func(ctx context.Context, e run.Environment, f *colonyfile.File) (vars.Values, error) {
	return func(ctx context.Context, e run.Environment, f *colonyfile.File) (vars.Values, error) {
		var rec *env.Record
		if !e.Trusted && hasMocks(f) {
			found, err := registry.Load(e.Name)
			switch {
			case errors.Is(err, env.ErrEnvNotFound), errors.Is(err, env.ErrInvalidName):
			case err != nil:
				return nil, err //nolint:wrapcheck // names the environment
			default:
				if err := l.Served(); err != nil {
					return nil, err //nolint:wrapcheck // says why, and what to do
				}
				rec = &found
			}
		}
		v, err := values(ctx, e, f)
		if err != nil || rec == nil {
			return v, err
		}
		urls, err := l.Values(rec.Name, rec.Created, f)
		if err != nil {
			return nil, err //nolint:wrapcheck // says what is missing
		}
		return v.With(urls), nil
	}
}

// hasMocks says whether a file declares a mock.
func hasMocks(f *colonyfile.File) bool {
	for _, s := range f.Services {
		if !s.Container() {
			return true
		}
	}
	return false
}

// MockEnvironment finds the environment of a folder, by its real path, for its mocks: the
// environment as the mocks know it, and the colony.yaml of its worktree as it is now, which names
// its mocks.
func (j *Jobs) MockEnvironment(folder string) (mock.Environment, *colonyfile.File, error) {
	rec, err := j.Find(folder)
	if err != nil {
		return mock.Environment{}, nil, err
	}
	c, _ := ownCheckout(rec)
	f, err := colonyfile.Load(filepath.Join(c.Path, colonyfile.FileName))
	if err != nil {
		return mock.Environment{}, nil, fmt.Errorf("the %s of %s: %w", colonyfile.FileName, rec.Name, err)
	}
	return mock.Environment{Name: rec.Name, Created: rec.Created, Worktree: c.Path}, f, nil
}

// Forgetting forgets what an environment removed leaves in the service, the calls of its mocks
// and the values generated for it alone (scope: env), then tells removed of it: whoever hears of
// it finds nothing of it left. l or store nil forgets none of theirs. Both are made of when it was
// made too: an environment made again under its name never sees them, and keeps its own.
func Forgetting(removed func(env.Record), l *mock.Listener, store generated.Store, log zerolog.Logger) func(env.Record) {
	return func(rec env.Record) {
		if l != nil {
			l.Forget(rec.Name, rec.Created)
		}
		if store != nil && rec.Workspace != "" {
			ctx, cancel := context.WithTimeout(context.Background(), forgetTimeout)
			err := generated.Forget(ctx, store, rec.Workspace, generated.Environment{Name: rec.Name, Created: rec.Created})
			cancel()
			if err != nil {
				log.Warn().Err(err).Str("env", rec.Name).Msg("forget the values generated for an environment removed")
			}
		}
		if removed != nil {
			removed(rec)
		}
	}
}
