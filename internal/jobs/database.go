package jobs

import (
	"context"
	"fmt"
	"io"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/services"
)

// Database runs an action an agent asks on the database of the environment of a folder (colony db,
// colony data) and gives what to print; what the migrations and the seeds it runs print goes to
// out.
func (j *Jobs) Database(ctx context.Context, folder, action, arg string, out io.Writer) (string, error) {
	rec, f, _, err := j.environment(folder)
	if err != nil {
		return "", err
	}
	if f.Database == nil || j.databases == nil {
		return "", fmt.Errorf("%w: the colony.yaml of %s declares no database", database.ErrNoDatabase, rec.Name)
	}
	c, _ := ownCheckout(rec)
	return j.databases.Do(ctx, databaseOf(rec, c), f, action, arg, out) //nolint:wrapcheck // the databases name what failed
}

// migrate brings the database of an environment to the migrations of its worktree, under the lock
// of its setup, after its install: its record read again, so that a command that waited for the
// migration of another finds it done.
func (j *Jobs) migrate(ctx context.Context, name string, c env.Checkout, f *colonyfile.File, out io.Writer) ([]run.Result, error) {
	if f.Database == nil || j.databases == nil {
		return nil, nil
	}
	rec, err := j.registry.Load(name)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the environment
	}
	return nil, j.databases.Migrate(ctx, databaseOf(rec, c), f, out, false) //nolint:wrapcheck // the databases name what failed
}

// databaseOf is what the databases know of an environment.
func databaseOf(rec env.Record, c env.Checkout) database.Environment {
	return database.Environment{Environment: servicesOf(rec, c), Workspace: rec.Workspace, Dir: c.Path, Migrated: rec.Migrated}
}

// servicesOf is what the services know of an environment.
func servicesOf(rec env.Record, c env.Checkout) services.Environment {
	return services.Environment{Name: rec.Name, Repo: c.Repo, Redis: rec.Redis, Scenario: rec.Data}
}

// DatabaseRunner runs the migrations and the seeds that are commands of an environment through the
// run engine, as its other commands run: in the queue, in its worktree, with its variables.
type DatabaseRunner struct {
	Runner   *run.Runner
	Registry env.Registry
}

// Run runs a migration or a seed of an environment of the registry.
func (d DatabaseRunner) Run(ctx context.Context, job database.Job) (database.Result, error) {
	rec, err := d.Registry.Load(job.Env.Name)
	if err != nil {
		return database.Result{}, fmt.Errorf("%s of %s: %w", job.Name, job.Env.Name, err)
	}
	c, ok := ownCheckout(rec)
	if !ok {
		return database.Result{}, fmt.Errorf("%w: %s has no worktree of its own", env.ErrEnvNotFound, rec.Name)
	}
	e := environmentOf(rec, c, "")
	e.Worktree = job.Env.Dir
	rj := run.Job{Env: e, File: job.File, Name: job.Name, Out: job.Out, Keep: job.Keep}
	if job.Low {
		rj.Priority = queue.Low
	}
	results, err := d.Runner.Run(ctx, rj)
	if err != nil {
		return database.Result{}, err //nolint:wrapcheck // the engine names what failed
	}
	if len(results) == 0 {
		return database.Result{}, nil
	}
	return database.Result{ExitCode: results[0].ExitCode, Log: results[0].Log}, nil
}
