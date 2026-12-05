// Package jobs runs the commands of the environments for the service (docs/commands.md): the
// environment of a request is the one whose worktree holds the folder of its caller; the
// environment is set up first (its install, cloned from base/ or run); the command then runs in
// its turn in the queue of the Mac, outliving the request that asked it, and a wait follows it
// again. It tells the subscribers of the service how the runs and the queue go, and stops the
// runs of an environment that goes.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
)

// DefaultWait is how long a request follows its command before it answers that the command goes
// on: under the two minutes the shell of an agent gives a command, so that a wait never costs the
// command its place.
const DefaultWait = 90 * time.Second

// KeepEnded is how long a job that ended is kept after its end, for a wait to give it.
const KeepEnded = 15 * time.Minute

// Errors of the jobs.
var (
	// ErrNothingRunning is returned when a wait names a command the environment does not run.
	ErrNothingRunning = errors.New("NOTHING_RUNNING")
	// ErrNotInEnvironment is returned for a folder that is not in the worktree of an environment,
	// as its real path says.
	ErrNotInEnvironment = errors.New("NOT_IN_ENVIRONMENT")
	// ErrNotReady is returned for an environment being made or removed.
	ErrNotReady = errors.New("ENV_NOT_READY")
	// ErrStopped ends a run its environment stopped as it goes.
	ErrStopped = errors.New("RUN_STOPPED")
)

// Request asks for a command of the environment of a folder.
type Request struct {
	// Folder is the folder of the caller, in the worktree of its environment.
	Folder string
	// Command is the command of colony.yaml, or install, or install:update.
	Command string
	Args    []string
	NoCache bool
	// Passed are the values of the variables colony.yaml passes, from the environment of the
	// caller: in memory alone.
	Passed run.Passed
	// On is the profile of the device a command naming devices runs on; the first it names when
	// empty.
	On string
}

// Environments are the environments the jobs run in, as the jobs see them (env.Manager).
type Environments interface {
	// Find returns the environment whose worktree holds dir.
	Find(dir string) (env.Record, error)
	// Seed clones the install folders of base/ into a worktree when their install files are the
	// same, and returns the key it installed; "" when it could not.
	Seed(ctx context.Context, f *colonyfile.File, from, dir string) (string, error)
	// MarkInstalled records the key an environment was installed for.
	MarkInstalled(name, key string) error
}

// Jobs are the commands the service runs for the environments.
type Jobs struct {
	envs     Environments
	registry env.Registry
	runner   *run.Runner
	paths    machine.Paths
	queue    *queue.Queue
	// databases migrates the databases of the environments, and answers colony db; nil when the
	// service runs no services.
	databases database.Database
	// procs runs the processes of the environments; nil when the service runs none.
	procs *proc.Supervisor
	log   zerolog.Logger
	now   func() time.Time
	// devices lends the devices of the Mac to the environments; nil when it lends none.
	devices device.Devices
	// mocks answers the mocks of the environments; nil when the service answers none.
	mocks *mock.Listener
	// keepEnded is how long a job is kept after its end.
	keepEnded time.Duration

	// life is the life of the service: the commands outlive the requests that ask them.
	life     context.Context //nolint:containedctx // the life of the service, which every job runs within
	stopLife context.CancelFunc
	ids      *IDs

	mu  sync.Mutex
	all map[string]*Job
}

// Options are what New is given.
type Options struct {
	Envs     Environments
	Registry env.Registry
	Runner   *run.Runner
	// Paths is the layout of the root: base/ of each repository, which the install of an
	// environment clones from, and its home.
	Paths machine.Paths
	// Queue is the queue of the Mac, where a job that goes on is said to be; nil says it runs.
	Queue *queue.Queue
	// Databases migrates the database of an environment before its commands, and answers colony
	// db; nil declares none.
	Databases database.Database
	// Processes starts the processes a command needs before it runs, and answers colony start,
	// ps, logs and stop; nil runs none.
	Processes *proc.Supervisor
	Log       zerolog.Logger
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// KeepEnded is how long a job is kept after its end; KeepEnded when zero.
	KeepEnded time.Duration
	// IDs names the runs; those of a service starting now when nil.
	IDs *IDs
}

// New returns the jobs of a service, which run until Close.
func New(o Options) *Jobs {
	life, stop := context.WithCancel(context.Background())
	j := &Jobs{
		envs: o.Envs, registry: o.Registry, runner: o.Runner, paths: o.Paths, queue: o.Queue, databases: o.Databases, procs: o.Processes,
		log: o.Log, now: o.Now,
		keepEnded: o.KeepEnded, life: life, stopLife: stop, all: map[string]*Job{},
	}
	if j.now == nil {
		j.now = time.Now
	}
	if j.keepEnded <= 0 {
		j.keepEnded = KeepEnded
	}
	if j.ids = o.IDs; j.ids == nil {
		j.ids = NewIDs(j.now())
	}
	return j
}

func jobKey(env, command string) string { return env + "\x00" + command }

// Run starts a command of the environment of the folder of req, which runs on its own until it
// ends: its install first when its install files changed. The same command running in the
// environment is replaced. It refuses, with an error, a folder in no environment, and an
// environment whose colony.yaml does not read.
func (j *Jobs) Run(req Request) (*Job, error) {
	rec, file, data, err := j.environment(req.Folder)
	if err != nil {
		return nil, err
	}
	j.log.Info().Str("env", rec.Name).Str("command", req.Command).Int("args", len(req.Args)).Msg("run")
	if j.procs != nil {
		j.procs.Touch(rec.Name)
	}
	return j.start(rec.Name, req.Command, func(ctx context.Context, id string, out io.Writer) ([]run.Result, error) {
		return j.execute(ctx, id, rec, file, data, req, out)
	}), nil
}

// Wait returns the job of a command of the environment of a folder, to follow it again: the one
// that runs, or the last that ended (ErrNothingRunning when none).
func (j *Jobs) Wait(folder, command string) (*Job, error) {
	rec, err := j.Find(folder)
	if err != nil {
		return nil, err
	}
	j.mu.Lock()
	job := j.all[jobKey(rec.Name, command)]
	j.mu.Unlock()
	if job == nil {
		return nil, fmt.Errorf("%w: %s runs no %s, run it: %s", ErrNothingRunning, rec.Name, command, run.Invocation(command))
	}
	return job, nil
}

// start runs work as the job of a command of an environment, for the life of the service: the
// request asking it may end, a wait follows it again. The same job asked again replaces it, which
// ends as replaced (RUN_REPLACED).
func (j *Jobs) start(envName, command string, work func(ctx context.Context, id string, out io.Writer) ([]run.Result, error)) *Job {
	ctx, cancel := context.WithCancelCause(j.life)
	job := newJob(j.ids.New(), envName, command, j.now(), cancel)
	key := jobKey(envName, command)
	j.mu.Lock()
	if previous := j.all[key]; previous != nil {
		previous.cancel(fmt.Errorf("%w: %s asked again in %s", run.ErrReplaced, command, envName))
	}
	j.all[key] = job
	j.mu.Unlock()
	go func() {
		defer close(job.finished)
		defer cancel(nil)
		results, err := work(ctx, job.ID, job)
		switch cause := context.Cause(ctx); {
		case err != nil && j.life.Err() != nil:
			// The service stops: the end of the command is the service's, not the command's.
			job.lose()
		case err != nil && cause != nil && !errors.Is(err, cause):
			// What stopped it says why: asked again, its environment going.
			job.finish(results, fmt.Errorf("%w: %w", cause, err))
		default:
			job.finish(results, err)
		}
		j.forgetLater(key, job)
	}()
	return job
}

// forgetLater drops a job that ended once KeepEnded passed, unless another replaced it.
func (j *Jobs) forgetLater(key string, job *Job) {
	time.AfterFunc(j.keepEnded, func() {
		j.mu.Lock()
		defer j.mu.Unlock()
		if j.all[key] == job {
			delete(j.all, key)
		}
	})
}

// Stop stops every job of an environment, running or waiting for its place, and returns once
// their work returned, or ctx ended.
func (j *Jobs) Stop(ctx context.Context, envName string) error {
	j.mu.Lock()
	var stopping []*Job
	for key, job := range j.all {
		if job.Env == envName {
			job.cancel(fmt.Errorf("%w: %s goes", ErrStopped, envName))
			stopping = append(stopping, job)
			delete(j.all, key)
		}
	}
	j.mu.Unlock()
	for _, job := range stopping {
		select {
		case <-job.finished:
		case <-ctx.Done():
			return fmt.Errorf("stop the runs of %s: %w", envName, ctx.Err())
		}
	}
	j.runner.Forget(envName)
	return nil
}

// OnRemove runs the commands of cleanup.on_remove of an environment about to go, one after the
// other, each bounded: a failure is logged, and keeps nothing.
func (j *Jobs) OnRemove(ctx context.Context, rec env.Record) {
	c, ok := ownCheckout(rec)
	if !ok {
		return
	}
	f, err := colonyfile.Load(filepath.Join(c.Path, colonyfile.FileName))
	if err != nil || f.Cleanup == nil {
		return
	}
	for i := range f.Cleanup.OnRemove {
		name := run.OnRemove + strconv.Itoa(i)
		results, err := j.runner.Run(ctx, run.Job{Env: environmentOf(rec, c, ""), File: f, Name: name, Out: io.Discard})
		if err != nil || failed(results) {
			j.log.Warn().Err(err).Str("env", rec.Name).Int("on_remove", i).Msg("a command of cleanup.on_remove failed")
		}
	}
}

// Close stops every job, and returns once their work returned or ctx ended: their followers are
// told nothing, as from a service gone, and run them again.
func (j *Jobs) Close(ctx context.Context) error {
	j.stopLife()
	j.mu.Lock()
	running := make([]*Job, 0, len(j.all))
	for _, job := range j.all {
		running = append(running, job)
	}
	j.mu.Unlock()
	for _, job := range running {
		select {
		case <-job.finished:
		case <-ctx.Done():
			return fmt.Errorf("stop the runs: %w", ctx.Err())
		}
	}
	return nil
}

// State says where a job that goes on is, and its place in the queue (0 when it runs): waiting
// for a place, and which, or running.
func (j *Jobs) State(job *Job) (string, int) {
	if j.queue != nil {
		snap := j.queue.Snapshot()
		for i, e := range snap.Waiting {
			if e.Run.Env == job.Env {
				return fmt.Sprintf("waiting for a place: %s is %s in the queue of the Mac, it keeps its place", e.Run.Name, ordinal(i+1)), i + 1
			}
		}
		for _, e := range snap.Running {
			if e.Run.Env == job.Env {
				return fmt.Sprintf("running %s for %s", e.Run.Name, j.now().Sub(e.Since).Round(time.Second)), 0
			}
		}
	}
	return fmt.Sprintf("running for %s", j.now().Sub(job.Started).Round(time.Second)), 0
}

func ordinal(n int) string {
	switch {
	case n%100 >= 11 && n%100 <= 13:
		return strconv.Itoa(n) + "th"
	case n%10 == 1:
		return strconv.Itoa(n) + "st"
	case n%10 == 2:
		return strconv.Itoa(n) + "nd"
	case n%10 == 3:
		return strconv.Itoa(n) + "rd"
	default:
		return strconv.Itoa(n) + "th"
	}
}

// Find returns the environment whose worktree holds folder, by its real path too: a link in one
// worktree leading into another is not that environment.
func (j *Jobs) Find(folder string) (env.Record, error) {
	if !filepath.IsAbs(folder) {
		return env.Record{}, fmt.Errorf("%w: %q is not an absolute path", ErrNotInEnvironment, folder)
	}
	rec, err := j.envs.Find(folder)
	if err != nil {
		return env.Record{}, err //nolint:wrapcheck // ENV_NOT_FOUND, naming the folder
	}
	c, ok := ownCheckout(rec)
	if !ok {
		return env.Record{}, fmt.Errorf("%w: %s has no worktree of its own", env.ErrEnvNotFound, rec.Name)
	}
	if !within(c.Path, folder) {
		return env.Record{}, fmt.Errorf("%w: %s is not in the worktree of %s", ErrNotInEnvironment, folder, rec.Name)
	}
	return rec, nil
}

// ready is Find, refusing an environment being made or removed.
func (j *Jobs) ready(folder string) (env.Record, error) {
	rec, err := j.Find(folder)
	if err == nil && rec.State != env.StateReady {
		return env.Record{}, fmt.Errorf("%w: %s is %s", ErrNotReady, rec.Name, rec.State)
	}
	return rec, err
}

// within says whether the real path of folder is the real path of worktree or under it.
func within(worktree, folder string) bool {
	root, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, realPath(folder))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// realPath is path with the links of its longest part that exists resolved: the rest may not
// exist (a folder a command is about to make).
func realPath(path string) string {
	rest := ""
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(resolved, rest)
		}
		if filepath.Dir(p) == p {
			return path
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// environment finds the environment of a folder and reads the colony.yaml of its worktree, as it
// is: refused when it does not read or has problems.
func (j *Jobs) environment(folder string) (env.Record, *colonyfile.File, []byte, error) {
	rec, err := j.ready(folder)
	if err != nil {
		return env.Record{}, nil, nil, err
	}
	c, _ := ownCheckout(rec)
	path := filepath.Join(c.Path, colonyfile.FileName)
	data, err := os.ReadFile(path) //nolint:gosec // the colony.yaml of the worktree of an environment
	if errors.Is(err, fs.ErrNotExist) {
		return env.Record{}, nil, nil, fmt.Errorf("%w: %s has no %s", colonyfile.ErrNoFile, rec.Name, colonyfile.FileName)
	}
	if err != nil {
		return env.Record{}, nil, nil, fmt.Errorf("read the %s of %s: %w", colonyfile.FileName, rec.Name, err)
	}
	f, problems, err := colonyfile.Check(data)
	if err != nil {
		return env.Record{}, nil, nil, err //nolint:wrapcheck // INVALID_COLONY_FILE, naming the line
	}
	if len(problems) > 0 {
		return env.Record{}, nil, nil, fmt.Errorf("%w: %s, see colony validate", colonyfile.ErrProblems, problems[0])
	}
	return rec, f, data, nil
}

// ownCheckout is the worktree of an environment it works in: its first one not read only.
func ownCheckout(rec env.Record) (env.Checkout, bool) {
	i := slices.IndexFunc(rec.Checkouts, func(c env.Checkout) bool { return !c.ReadOnly })
	if i < 0 {
		return env.Checkout{}, false
	}
	return rec.Checkouts[i], true
}

// environmentOf is the environment of the run engine of a record and its own worktree; baseHome
// is the home of base/ of its repository.
func environmentOf(rec env.Record, c env.Checkout, baseHome string) run.Environment {
	return run.Environment{
		Name: rec.Name, Repo: c.Repo, Worktree: c.Path, Base: c.Base, Ports: rec.Ports, BaseHome: baseHome,
	}
}

// execute sets the environment up, then runs the command, its output going to out.
func (j *Jobs) execute(ctx context.Context, id string, rec env.Record, f *colonyfile.File, data []byte, req Request, out io.Writer) ([]run.Result, error) {
	c, _ := ownCheckout(rec)
	e, paths, err := j.runEnvironment(rec)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(req.Command, run.OnStop) || strings.HasPrefix(req.Command, run.OnRemove) {
		// A command of the repository on the way out: nothing to install first.
		return j.runner.Run(ctx, run.Job{ID: id, Env: e, File: f, Name: req.Command, Out: out}) //nolint:wrapcheck // the engine names what failed
	}
	installing := req.Command == run.Install || req.Command == run.InstallUpdate
	setup, err := j.runner.SetUp(ctx, e, run.Setup{
		Install: func(ctx context.Context) ([]run.Result, error) {
			return j.install(ctx, id, rec.Name, e, f, paths.Base(), out, installing, req.Command == run.InstallUpdate)
		},
		Migrate: func(ctx context.Context) ([]run.Result, error) {
			if installing {
				return nil, nil
			}
			return j.migrate(ctx, rec.Name, c, f, out)
		},
	})
	if err != nil || installing || failed(setup) {
		return setup, err //nolint:wrapcheck // the engine names what failed
	}
	if j.procs != nil {
		// The processes the command names, and those of the dependencies it reaches, ready first.
		if err := j.procs.StartNeeded(ctx, e, f, req.Command); err != nil {
			return setup, err //nolint:wrapcheck // names the process
		}
	}
	results, err := j.runOn(ctx, rec, f, run.Job{
		ID: id, Env: e, File: f, FileData: data, Name: req.Command, Args: req.Args, Passed: req.Passed, NoCache: req.NoCache, Out: out,
	}, req.On)
	for _, res := range results {
		j.log.Info().Str("env", rec.Name).Str("command", res.Name).Int("exit", res.ExitCode).Bool("cached", res.Cached).
			Dur("duration", res.Duration).Dur("waited", res.Waited).Msg("ran")
	}
	return append(setup, results...), err //nolint:wrapcheck // the engine names what failed
}

// runEnvironment is the environment of the run engine of a record, and the folders of its
// repository.
func (j *Jobs) runEnvironment(rec env.Record) (run.Environment, machine.RepoPaths, error) {
	c, _ := ownCheckout(rec)
	repo, err := env.ParseRepo(c.Repo)
	if err != nil {
		return run.Environment{}, machine.RepoPaths{}, err //nolint:wrapcheck // names what is invalid
	}
	paths, err := env.PathsOf(j.paths, repo)
	if err != nil {
		return run.Environment{}, machine.RepoPaths{}, err //nolint:wrapcheck // names what is invalid
	}
	baseHome, err := paths.Home(env.BaseName(repo))
	if err != nil {
		return run.Environment{}, machine.RepoPaths{}, err //nolint:wrapcheck // names what is invalid
	}
	return environmentOf(rec, c, baseHome), paths, nil
}

// install brings the install of an environment in line with its install files: cloned from base/
// when its files are the same, installed otherwise. It does nothing when they did not change since
// its last install, unless asked (force: colony install), and reads that last install from the
// registry, under the lock of the setup: a command that waited for the install of another finds it
// done.
func (j *Jobs) install(ctx context.Context, id, name string, e run.Environment, f *colonyfile.File, base string, out io.Writer, force, update bool) ([]run.Result, error) {
	if f.Install == nil {
		if force {
			_, _ = io.WriteString(out, "nothing to install: colony.yaml has no install\n")
		}
		return nil, nil
	}
	key, err := env.Key(e.Worktree, f.Install.When)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the file
	}
	rec, err := j.registry.Load(name)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the environment
	}
	if !force && key == rec.Installed {
		return nil, nil
	}
	if !update {
		seeded, err := j.envs.Seed(ctx, f, base, e.Worktree)
		if err != nil {
			return nil, err //nolint:wrapcheck // names what failed
		}
		if seeded != "" {
			_, _ = io.WriteString(out, "install: cloned from base/\n")
			return nil, j.envs.MarkInstalled(name, seeded) //nolint:wrapcheck // names the environment
		}
	}
	if !force {
		_, _ = io.WriteString(out, "install: the install files changed since the last install, installing first\n")
	}
	command := run.Install
	if update {
		command = run.InstallUpdate
	}
	results, err := j.runner.Run(ctx, run.Job{ID: id, Env: e, File: f, Name: command, Out: out})
	if err != nil || failed(results) {
		return results, err //nolint:wrapcheck // the engine names what failed
	}
	installed, err := env.Key(e.Worktree, f.Install.When)
	if err != nil {
		return results, err //nolint:wrapcheck // names the file
	}
	return results, j.envs.MarkInstalled(name, installed) //nolint:wrapcheck // names the environment
}

func failed(results []run.Result) bool {
	return slices.ContainsFunc(results, func(res run.Result) bool { return res.ExitCode != 0 })
}
