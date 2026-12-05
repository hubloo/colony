package jobs

import (
	"context"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strconv"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/internal/run"
)

// SetDevices gives the jobs the devices of the Mac, for colony device and the commands naming
// devices; without them, both are refused (NO_DEVICES). The devices build their apps through the
// jobs (Apps), which they are given once both are made, before the service serves.
func (j *Jobs) SetDevices(d device.Devices) {
	j.devices = d
}

// SetMocks gives the jobs the listener of the mocks of the Mac, whose port an app on a device
// reaches at the same port of its loopback, as on the Mac.
func (j *Jobs) SetMocks(l *mock.Listener) {
	j.mocks = l
}

// mocksPort is the port the service answers the mocks on; 0 when it answers none.
func (j *Jobs) mocksPort() int {
	if j.mocks == nil {
		return 0
	}
	_, port, err := net.SplitHostPort(j.mocks.Addr())
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(port)
	return n
}

// leaser is what leases the device of a run; none when the jobs have no devices.
func (j *Jobs) leaser() device.Leaser {
	if j.devices == nil {
		return nil
	}
	return j.devices
}

// Device runs an action of colony device for the environment of the folder of req and gives what
// it says, what it tells meanwhile going to out; accepted is told the environment once found. ls
// and release act on what the environment holds, whatever its colony.yaml says now; the others
// read it, refused when it does not read.
func (j *Jobs) Device(ctx context.Context, req device.Request, accepted func(env string), out io.Writer) (string, error) {
	if j.devices == nil {
		return "", fmt.Errorf("%w: this service lends no devices", device.ErrNoDevices)
	}
	var (
		rec env.Record
		f   *colonyfile.File
		err error
	)
	if req.Action == device.ActionList || req.Action == device.ActionRelease {
		rec, err = j.Find(req.Dir)
	} else {
		rec, f, _, err = j.environment(req.Dir)
	}
	if err != nil {
		return "", err
	}
	if j.procs != nil {
		j.procs.Touch(rec.Name)
	}
	e, err := j.deviceEnvironment(rec, f)
	if err != nil {
		return "", err
	}
	accepted(rec.Name)
	return j.devices.Do(ctx, e, f, req, out) //nolint:wrapcheck // the devices say what failed
}

// deviceEnvironment is what the devices know of an environment: its worktree and its ports, the
// port the service answers the mocks on when its colony.yaml declares some, and the exclude file of the
// clone of its repository, where git is told to ignore what Colony writes in the worktree.
func (j *Jobs) deviceEnvironment(rec env.Record, f *colonyfile.File) (device.Environment, error) {
	c, _ := ownCheckout(rec)
	repo, err := env.ParseRepo(c.Repo)
	if err != nil {
		return device.Environment{}, err //nolint:wrapcheck // names what is invalid
	}
	paths, err := env.PathsOf(j.paths, repo)
	if err != nil {
		return device.Environment{}, err //nolint:wrapcheck // names what is invalid
	}
	e := device.Environment{
		Name: rec.Name, Repo: c.Repo, Worktree: c.Path, Ports: rec.Ports, Exclude: filepath.Join(paths.Git(), "info", "exclude"),
	}
	if f != nil && hasMocks(f) {
		e.Mocks = j.mocksPort()
	}
	return e, nil
}

// runOn runs the job of a command, on a device of its environment when the command names devices:
// of the profile on names, else the first it names. The device is leased (or the one the
// environment holds taken), its app installed and opened on the metro of the environment, the
// variables naming it given to the command, and what it showed and logged kept when the run fails.
// A command naming no device runs as it is, and refuses on.
func (j *Jobs) runOn(ctx context.Context, rec env.Record, f *colonyfile.File, job run.Job, on string) ([]run.Result, error) {
	c, ok := lookupCommand(f, job.Name)
	if !ok || (len(c.Devices) == 0 && on == "") || (c.Args == "required" && len(job.Args) == 0) {
		// The engine says what it refuses before a device is leased for nothing.
		return j.runner.Run(ctx, job) //nolint:wrapcheck // the engine names what failed
	}
	e, err := j.deviceEnvironment(rec, f)
	if err != nil {
		return nil, err
	}
	var results []run.Result
	err = device.OnDevice(ctx, j.leaser(), e, f, job.Out, job.Name, c, on, func(environ []string) (bool, error) {
		job.Environ = append(job.Environ, environ...)
		var err error
		results, err = j.runner.Run(ctx, job)
		return failed(results), err //nolint:wrapcheck // the engine names what failed
	})
	return results, err //nolint:wrapcheck // names the command and its device
}

// lookupCommand is a command of colony.yaml, of the vocabulary or of extra.
func lookupCommand(f *colonyfile.File, name string) (colonyfile.Command, bool) {
	if c, ok := f.Commands[name]; ok {
		return c, true
	}
	c, ok := f.Extra[name]
	return c, ok
}

// Apps builds the apps of the environments for their devices, as the jobs run their commands.
func (j *Jobs) Apps() device.Apps { return apps{j} }

type apps struct{ j *Jobs }

// Build sets an environment up as before any of its commands (its install, then its migrations),
// then builds the target of the app of a platform in its turn in the queue, or clones the one
// base/ built for the same key.
func (a apps) Build(ctx context.Context, de device.Environment, f *colonyfile.File, target string, out io.Writer) error {
	rec, err := a.j.registry.Load(de.Name)
	if err != nil {
		return err //nolint:wrapcheck // names the environment
	}
	e, paths, err := a.j.runEnvironment(rec)
	if err != nil {
		return err
	}
	c, _ := ownCheckout(rec)
	id := a.j.ids.New()
	setup, err := a.j.runner.SetUp(ctx, e, run.Setup{
		Install: func(ctx context.Context) ([]run.Result, error) {
			return a.j.install(ctx, id, rec.Name, e, f, paths.Base(), out, false, false)
		},
		Migrate: func(ctx context.Context) ([]run.Result, error) {
			return a.j.migrate(ctx, rec.Name, c, f, out)
		},
	})
	if err != nil {
		return err //nolint:wrapcheck // the engine names what failed
	}
	results, err := setup, nil
	if !failed(setup) {
		results, err = a.j.runner.Run(ctx, run.Job{ID: id, Env: e, File: f, Name: run.BuildPrefix + target, Out: out})
		if err != nil {
			return err //nolint:wrapcheck // the engine names what failed
		}
	}
	for _, res := range results {
		if res.ExitCode != 0 {
			return fmt.Errorf("%w: %s exited %d, its log: %s", run.ErrBuildFailed, res.Name, res.ExitCode, res.Log)
		}
	}
	return nil
}

// AppProcesses starts what the apps of the environments reach once open, as the processes of their
// commands start; nil when the service runs no processes.
func (j *Jobs) AppProcesses() device.Processes {
	if j.procs == nil {
		return nil
	}
	return appProcesses{j}
}

type appProcesses struct{ j *Jobs }

// StartForApp starts the processes of the dependencies of an environment, then its metro, and
// returns once each is ready.
func (p appProcesses) StartForApp(ctx context.Context, de device.Environment, f *colonyfile.File) error {
	rec, err := p.j.registry.Load(de.Name)
	if err != nil {
		return err //nolint:wrapcheck // names the environment
	}
	e, _, err := p.j.runEnvironment(rec)
	if err != nil {
		return err
	}
	return p.j.procs.StartForApp(ctx, e, f) //nolint:wrapcheck // names the process
}
