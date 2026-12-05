package jobs

import (
	"context"
	"time"

	"github.com/rs/zerolog"
	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/event"
	"github.com/hubloo/colony/internal/generated"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/services"
	"github.com/hubloo/colony/internal/vars"
)

// Module provides the jobs of the service and the tracking of its runs, and plugs them into the
// run engine, the queue and the environments: the runs are told on the events, the environments
// see their changed files, their generated values and the URLs of their mocks, and an environment
// that goes stops its runs first, then leaves neither the calls of its mocks nor its own generated
// values. The jobs stop with the service. The devices build their apps and start what they reach
// through the jobs, which lend them in turn.
var Module = fx.Module("jobs",
	fx.Provide(newJobs, newTracking, newDatabaseRunner, func() *IDs { return NewIDs(time.Now()) }),
	fx.Provide((*Jobs).Apps, (*Jobs).AppProcesses),
	fx.Invoke(plug),
)

// newDatabaseRunner runs the migrations and the seeds of the databases through the run engine.
func newDatabaseRunner(runner *run.Runner, envs *env.Manager) database.Runner {
	return DatabaseRunner{Runner: runner, Registry: envs.Registry}
}

// jobsParams are what the jobs of the service are made of; the databases only when the service
// runs the services.
type jobsParams struct {
	fx.In
	Lifecycle fx.Lifecycle
	Envs      *env.Manager
	Runner    *run.Runner
	Queue     *queue.Queue
	Paths     machine.Paths
	Log       zerolog.Logger
	Databases database.Database `optional:"true"`
	Processes *proc.Supervisor  `optional:"true"`
	IDs       *IDs
}

func newJobs(p jobsParams) *Jobs {
	j := New(Options{
		Envs: p.Envs, Registry: p.Envs.Registry, Runner: p.Runner, Paths: p.Paths, Queue: p.Queue, Databases: p.Databases, Processes: p.Processes, IDs: p.IDs,
		Log: p.Log.With().Str("module", "jobs").Logger(),
	})
	lc := p.Lifecycle
	lc.Append(fx.StopHook(j.Close))
	return j
}

func newTracking(bus event.Bus, ids *IDs) *Tracking {
	return NewTracking(bus, ids)
}

// plugParams are what plug wires together.
type plugParams struct {
	fx.In

	Jobs      *Jobs
	Tracking  *Tracking
	Envs      *env.Manager
	Runner    *run.Runner
	Queue     *queue.Queue
	Generated generated.Store   `optional:"true"`
	Services  services.Services `optional:"true"`
	Processes *proc.Supervisor  `optional:"true"`
	Mocks     *mock.Listener    `optional:"true"`
	Log       zerolog.Logger
	Databases database.Database `optional:"true"`
	Devices   device.Devices    `optional:"true"`
}

func plug(p plugParams) {
	p.Envs.Runs = p.Jobs
	p.Envs.Created, p.Envs.Removed = p.Tracking.Created, p.Tracking.Removed
	p.Runner.Track = p.Tracking.Track
	p.Queue.Watch(p.Tracking.Watch)
	p.Runner.Changed = func(ctx context.Context, e run.Environment) ([]string, error) {
		return p.Envs.Changed(ctx, env.Checkout{Path: e.Worktree, Base: e.Base})
	}
	p.Runner.AtBase = func(ctx context.Context, e run.Environment, path string) ([]byte, error) {
		return p.Envs.AtBase(ctx, env.Checkout{Path: e.Worktree, Base: e.Base}, path)
	}
	p.Runner.Values = Values(p.Envs, p.Generated, p.Services, p.Processes)
	if p.Mocks != nil {
		p.Runner.Values = MockValues(p.Runner.Values, p.Envs.Registry, p.Mocks)
	}
	p.Envs.Removed = Forgetting(p.Envs.Removed, p.Mocks, p.Generated, p.Log.With().Str("module", "jobs").Logger())
	p.Runner.Fresh = Fresh(p.Envs.Registry, p.Databases, p.Processes)
	if p.Processes != nil {
		p.Envs.Processes = p.Processes
	}
	if p.Devices != nil {
		p.Jobs.SetDevices(p.Devices)
		p.Jobs.SetMocks(p.Mocks)
	}
}

// Values gives the commands of an environment the values Colony makes for its colony.yaml: those
// it asks to generate (generated:), of the workspace of its repository and its own; and, for an
// environment of the registry, its part of each service of its workspace it uses (${services.…}),
// made the first time; and the addresses of the processes of the repositories it depends on
// (${deps.…}). store, svc or procs nil gives none of theirs. MockValues adds the URLs of the
// mocks.
func Values(envs *env.Manager, store generated.Store, svc services.Services, procs *proc.Supervisor) func(ctx context.Context, e run.Environment, f *colonyfile.File) (vars.Values, error) {
	return func(ctx context.Context, e run.Environment, f *colonyfile.File) (vars.Values, error) {
		values := vars.Values{}
		if len(f.Depends) > 0 && procs != nil {
			deps, err := procs.DependencyValues(ctx, e, f)
			if err != nil {
				return nil, err //nolint:wrapcheck // names the dependency
			}
			values = values.With(deps)
		}
		if len(f.Generated) == 0 && (len(f.Services) == 0 || svc == nil) {
			return values, nil
		}
		repo, err := env.ParseRepo(e.Repo)
		if err != nil {
			return nil, err //nolint:wrapcheck // names what is invalid
		}
		config, err := envs.Config(repo)
		if err != nil {
			return nil, err //nolint:wrapcheck // names the repository
		}
		if e.Template != "" && len(f.Services) > 0 && svc != nil {
			// base/ building a template: its migrations and seeds reach the database of the template.
			share, err := svc.Share(ctx, config.Workspace, services.Environment{Name: e.Template, Repo: e.Repo}, f)
			if err != nil {
				return nil, err //nolint:wrapcheck // the services name what failed
			}
			values = values.With(share.Values)
		}
		rec, recErr := envs.Registry.Load(e.Name)
		if len(f.Generated) > 0 && store != nil {
			owner := generated.Environment{Name: e.Name}
			if recErr == nil {
				owner.Created = rec.Created
			}
			made, err := generated.Values(ctx, store, config.Workspace, owner, f.Generated)
			if err != nil {
				return nil, err //nolint:wrapcheck // names what failed
			}
			values = values.With(made)
		}
		if len(f.Services) > 0 && svc != nil && recErr == nil {
			share, err := svc.Share(ctx, rec.Workspace, services.Environment{Name: rec.Name, Repo: e.Repo, Redis: rec.Redis, Scenario: rec.Data, Fresh: e.Fresh}, f)
			if err != nil {
				return nil, err //nolint:wrapcheck // the services name what failed
			}
			values = values.With(share.Values)
		}
		return values, nil
	}
}
