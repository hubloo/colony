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
// record: a variable naming one is left out of the commands of base/.
func MockValues(values func(ctx context.Context, e run.Environment, f *colonyfile.File) (vars.Values, error), registry env.Registry, l *mock.Listener) func(ctx context.Context, e run.Environment, f *colonyfile.File) (vars.Values, error) {
	return func(ctx context.Context, e run.Environment, f *colonyfile.File) (vars.Values, error) {
		v, err := values(ctx, e, f)
		if err != nil || e.Trusted || !hasMocks(f) {
			return v, err
		}
		rec, err := registry.Load(e.Name)
		if errors.Is(err, env.ErrEnvNotFound) || errors.Is(err, env.ErrInvalidName) {
			return v, nil
		}
		if err != nil {
			return nil, err //nolint:wrapcheck // names the environment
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

// Forgetting tells removed of an environment removed, then forgets what it leaves in the service:
// the calls of its mocks, and the values generated for it alone (scope: env). l or store nil
// forgets none of theirs. Both are made of when it was made too: an environment made again under
// its name never sees them, whatever this forgets.
func Forgetting(removed func(env.Record), l *mock.Listener, store generated.Store, log zerolog.Logger) func(env.Record) {
	return func(rec env.Record) {
		if removed != nil {
			removed(rec)
		}
		if l != nil {
			l.Forget(rec.Name, rec.Created)
		}
		if store == nil || rec.Workspace == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), forgetTimeout)
		defer cancel()
		if err := generated.Forget(ctx, store, rec.Workspace, generated.Environment{Name: rec.Name, Created: rec.Created}); err != nil {
			log.Warn().Err(err).Str("env", rec.Name).Msg("forget the values generated for an environment removed")
		}
	}
}
