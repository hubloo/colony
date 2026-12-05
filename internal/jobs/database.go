package jobs

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/proc"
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

// Run runs a migration or a seed of an environment of the registry, on its own database or on the
// one of a run (database: fresh); or of a template being built on base/, as base/ runs its
// commands, its values naming the database of the template.
func (d DatabaseRunner) Run(ctx context.Context, job database.Job) (database.Result, error) {
	e, err := d.environment(job)
	if err != nil {
		return database.Result{}, err
	}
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

// environment is where a migration or a seed runs: base/ of its repository for a template, the
// worktree of its environment otherwise.
func (d DatabaseRunner) environment(job database.Job) (run.Environment, error) {
	if strings.HasPrefix(job.Env.Name, services.TemplatePrefix) {
		repo, err := env.ParseRepo(job.Env.Repo)
		if err != nil {
			return run.Environment{}, fmt.Errorf("%s of %s: %w", job.Name, job.Env.Name, err)
		}
		return run.Environment{Name: env.BaseName(repo), Repo: repo.String(), Worktree: job.Env.Dir, Trusted: true, Template: job.Env.Name}, nil
	}
	rec, err := d.Registry.Load(job.Env.Name)
	if err != nil {
		return run.Environment{}, fmt.Errorf("%s of %s: %w", job.Name, job.Env.Name, err)
	}
	c, ok := ownCheckout(rec)
	if !ok {
		return run.Environment{}, fmt.Errorf("%w: %s has no worktree of its own", env.ErrEnvNotFound, rec.Name)
	}
	e := environmentOf(rec, c, "")
	e.Worktree, e.Fresh = job.Env.Dir, job.Env.Fresh
	return e, nil
}

// Fresh gives the run of a command with database: fresh a database of its own (docs/services.md):
// a copy of the template of the scenario of its environment, migrated to its worktree, which the
// values of the run reach (run.Environment.Fresh), and the processes the command names started
// again on it. The end of the run puts the processes back, then drops the database. dbs nil runs
// it on the database of its environment; procs nil refuses a command naming processes.
func Fresh(registry env.Registry, dbs database.Database, procs *proc.Supervisor) func(ctx context.Context, e run.Environment, f *colonyfile.File, name string, out io.Writer) (run.Environment, func(), error) {
	return func(ctx context.Context, e run.Environment, f *colonyfile.File, name string, out io.Writer) (run.Environment, func(), error) {
		if dbs == nil || f.Database == nil {
			return e, func() {}, nil
		}
		if needs := processesOf(f, name); procs == nil && len(needs) > 0 {
			return e, nil, fmt.Errorf("%w: %s needs %s", ErrNoProcesses, name, needs[0])
		}
		rec, err := registry.Load(e.Name)
		if err != nil {
			return e, nil, err //nolint:wrapcheck // names the environment
		}
		c, ok := ownCheckout(rec)
		if !ok {
			return e, nil, fmt.Errorf("%w: %s has no worktree of its own", env.ErrEnvNotFound, rec.Name)
		}
		own := databaseOf(rec, c)
		own.Dir = e.Worktree
		fresh, drop, err := dbs.Fresh(ctx, own, f, name, out)
		if err != nil {
			return e, nil, err //nolint:wrapcheck // the databases name what failed
		}
		reached := e
		reached.Fresh = fresh.Fresh
		back := func() {}
		if procs != nil {
			if back, err = procs.StartFresh(ctx, reached, e, f, name); err != nil {
				drop()
				return e, nil, err //nolint:wrapcheck // names the process
			}
		}
		return reached, func() {
			back()
			drop()
		}, nil
	}
}

// processesOf are the processes a command of a file names.
func processesOf(f *colonyfile.File, name string) []string {
	if c, ok := f.Commands[name]; ok {
		return c.Processes
	}
	return f.Extra[name].Processes
}
