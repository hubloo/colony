package proc

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/vars"
)

// ErrNoEnvironments is returned when the processes need to know environments no one tells them
// of: the dependencies of one, or its colony.yaml.
var ErrNoEnvironments = errors.New("NO_ENVIRONMENTS")

// Environment is an environment as its processes run in it: where its commands run, and the
// colony.yaml of its worktree.
type Environment struct {
	Run  run.Environment
	File *colonyfile.File
}

// Dependency is a repository an environment depends on (depends of its colony.yaml), as its
// processes run there: the environment as the repository sees it, in the worktree the environment
// holds of it, on its ports, those named <name>.<port> in the environment, with the colony.yaml of
// that worktree.
type Dependency struct {
	// Name is the name of the repository, which its processes are known by: <name>/<process>.
	Name string
	Environment
}

// Environments finds the environments of the processes.
type Environments interface {
	// Environment gives an environment by name.
	Environment(ctx context.Context, name string) (Environment, error)
	// Dependencies gives each repository the colony.yaml f of the environment name depends on.
	Dependencies(ctx context.Context, name string, f *colonyfile.File) ([]Dependency, error)
}

// dependencies gives the dependencies of an environment, by name.
func (s *Supervisor) dependencies(ctx context.Context, env run.Environment, f *colonyfile.File) ([]Dependency, error) {
	if len(f.Depends) == 0 {
		return nil, nil
	}
	if s.Environments == nil {
		return nil, fmt.Errorf("%w: the dependencies of %s", ErrNoEnvironments, env.Name)
	}
	deps, err := s.Environments.Dependencies(ctx, env.Name, f)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the dependency already
	}
	slices.SortFunc(deps, func(a, b Dependency) int { return strings.Compare(a.Name, b.Name) })
	return deps, nil
}

// StartDependencies starts the processes of the dependencies of an environment (depends of f) and
// waits until they are ready, each known as <repo>/<process>.
func (s *Supervisor) StartDependencies(ctx context.Context, env run.Environment, f *colonyfile.File) error {
	deps, err := s.dependencies(ctx, env, f)
	if err != nil {
		return err
	}
	for _, d := range deps {
		for _, p := range f.Depends[d.Name].Processes {
			if err := s.StartAs(ctx, d.Run, asDependency(d.File), p, d.Name+"/"+p); err != nil {
				return fmt.Errorf("the dependency %s: %w", d.Name, err)
			}
		}
	}
	return nil
}

// asDependency is the colony.yaml of a dependency as its processes run in an environment: not
// transitive, what it depends on itself is no part of the environment, and the variables naming
// it are left out.
func asDependency(f *colonyfile.File) *colonyfile.File {
	if len(f.Depends) == 0 {
		return f
	}
	dep := *f
	dep.Depends = nil
	dep.Env = maps.Clone(f.Env)
	maps.DeleteFunc(dep.Env, func(_, value string) bool { return strings.Contains(value, "${deps.") })
	return &dep
}

// DependencyValues are the addresses of the dependencies of an environment: deps.<repo>.url, the
// address of the first process it runs (http://127.0.0.1:<its port>), and deps.<repo>.ports.<name>,
// each of its ports. base/ runs no dependency: a variable naming one is left out of its runs.
func (s *Supervisor) DependencyValues(ctx context.Context, env run.Environment, f *colonyfile.File) (vars.Values, error) {
	v := vars.Values{}
	if env.Trusted {
		return v, nil
	}
	deps, err := s.dependencies(ctx, env, f)
	if err != nil {
		return nil, err
	}
	for _, d := range deps {
		for port, number := range d.Run.Ports {
			v["deps."+d.Name+".ports."+port] = strconv.Itoa(number)
		}
		if procs := f.Depends[d.Name].Processes; len(procs) > 0 {
			if declared, ok := d.File.AllProcesses()[procs[0]]; ok && d.Run.Ports[declared.Port] > 0 {
				v["deps."+d.Name+".url"] = "http://127.0.0.1:" + strconv.Itoa(d.Run.Ports[declared.Port])
			}
		}
	}
	return v, nil
}

// StartNeeded starts what a command needs before it runs and waits until it is ready: the
// processes it names, and first those of the dependencies when they or the command reach them.
func (s *Supervisor) StartNeeded(ctx context.Context, env run.Environment, f *colonyfile.File, name string) error {
	needed := Needed(f, name)
	if len(needed) > 0 || ReachesDependencies(f, name) {
		if err := s.StartDependencies(ctx, env, f); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for _, p := range needed {
		if err := s.Start(ctx, env, f, p); err != nil {
			return fmt.Errorf("%s needs %s: %w", name, p, err)
		}
	}
	return nil
}

// StartProcesses is colony start: it starts a process of an environment, or all those of start:
// auto when name is empty, those of its dependencies first, waits until they are ready, and returns
// their status.
func (s *Supervisor) StartProcesses(ctx context.Context, env run.Environment, f *colonyfile.File, name string) ([]Status, error) {
	names := []string{name}
	if name == "" {
		names = AutoStarted(f)
	}
	if err := s.StartDependencies(ctx, env, f); err != nil {
		return nil, err
	}
	for _, n := range names {
		if err := s.Start(ctx, env, f, n); err != nil {
			return nil, err
		}
	}
	var started []Status
	for _, st := range s.Ps(env.Name) {
		if slices.Contains(names, st.Name) {
			started = append(started, st)
		}
	}
	return started, nil
}

// StartForApp starts what an app of an environment reaches once it opens on a device: the processes
// of the dependencies of the environment, then its metro, and returns once each is ready.
func (s *Supervisor) StartForApp(ctx context.Context, env run.Environment, f *colonyfile.File) error {
	if err := s.StartDependencies(ctx, env, f); err != nil {
		return err
	}
	if f.Metro == nil {
		return nil
	}
	return s.Start(ctx, env, f, colonyfile.MetroProcess)
}
