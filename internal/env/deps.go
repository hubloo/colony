package env

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/git"
)

// ErrDependency is returned for a dependency an environment cannot run.
var ErrDependency = errors.New("INVALID_DEPENDENCY")

// DependencyPort names the port of a dependency in the ports of an environment: <repo>.<port>.
func DependencyPort(dep, port string) string { return dep + "." + port }

// Dependency is the environment as a dependency of its repository (depends) sees it: its worktree
// of that repository, first, as the one its processes run in; its ports, those named
// <repo>.<port> in the environment, under their own names. Its name, block, Redis and data are the
// environment's: the dependency works on the database of the environment, of its template.
func Dependency(rec Record, owner, repo string) (Record, error) {
	full := owner + "/" + repo
	for _, c := range rec.Checkouts {
		if c.Repo != full || !c.ReadOnly {
			continue
		}
		dep := rec
		c.ReadOnly = false
		dep.Checkouts = []Checkout{c}
		dep.Ports = map[string]int{}
		for name, port := range rec.Ports {
			if own, ok := strings.CutPrefix(name, repo+"."); ok {
				dep.Ports[own] = port
			}
		}
		return dep, nil
	}
	return Record{}, fmt.Errorf("%w: %s holds no worktree of %s (made again, it would: colony env rm, then colony env new)", ErrDependency, rec.Name, full)
}

// RepoOwner is the owner of the repository of the environment (its first worktree).
func (r Record) RepoOwner() string {
	if len(r.Checkouts) == 0 {
		return ""
	}
	owner, _, _ := strings.Cut(r.Checkouts[0].Repo, "/")
	return owner
}

// dependency is a repository an environment depends on, its worktree planned.
type dependency struct {
	repo     Repo
	file     *colonyfile.File
	checkout Checkout
}

// dependencies plans the worktrees of the repositories file depends on (depends), each of the same
// owner and workspace as req.Repo, detached on the head of its default branch, for the agents to
// read, its ports named <repo>.<port> after those of the environment in its block (filled in
// named). Not transitive: what a dependency depends on is not made.
func (m *Manager) dependencies(ctx context.Context, req Request, workspace string, file *colonyfile.File, block int, named map[string]int) ([]dependency, error) {
	next := block + len(file.Ports)
	var deps []dependency
	for _, name := range slices.Sorted(maps.Keys(file.Depends)) {
		if name == req.Repo.Name {
			return nil, fmt.Errorf("%w: %s depends on itself: its own processes run in its environment", ErrDependency, req.Repo)
		}
		dep := Repo{Owner: req.Repo.Owner, Name: name}
		config, err := m.Config(dep)
		if err != nil {
			return nil, fmt.Errorf("%w: %s depends on %s, which this Mac does not hold (colony repo add %s)", ErrDependency, req.Repo, dep, dep)
		}
		if config.Workspace != workspace {
			return nil, fmt.Errorf("%w: %s is of the workspace %s, %s of %s: a dependency shares the services of its workspace",
				ErrDependency, dep, config.Workspace, req.Repo, workspace)
		}
		if err := m.fresh(ctx, dep); err != nil {
			return nil, fmt.Errorf("the dependency %s: %w", dep, err)
		}
		paths, err := PathsOf(m.Paths, dep)
		if err != nil {
			return nil, err
		}
		head, err := m.Git.Resolve(ctx, paths.Git(), "refs/remotes/origin/HEAD")
		if err != nil {
			return nil, fmt.Errorf("default branch of %s: %w", dep, err)
		}
		depFile, err := m.fileAt(ctx, paths.Git(), head)
		if err != nil {
			return nil, fmt.Errorf("the dependency %s: %w", dep, err)
		}
		for _, p := range file.Depends[name].Processes {
			if _, ok := depFile.AllProcesses()[p]; !ok {
				return nil, fmt.Errorf("%w: %s declares no process %s on its default branch", ErrDependency, dep, p)
			}
		}
		for _, port := range depFile.Ports {
			if next >= block+BlockSize {
				return nil, fmt.Errorf("%w: %s and its dependencies name more than %d ports", ErrNoPorts, req.Repo, BlockSize)
			}
			named[DependencyPort(name, port)] = next
			next++
		}
		dir, err := paths.Env(req.Name)
		if err != nil {
			return nil, err //nolint:wrapcheck // names what is invalid
		}
		deps = append(deps, dependency{repo: dep, file: depFile, checkout: Checkout{Repo: dep.String(), Path: dir, Start: head, ReadOnly: true}})
	}
	return deps, nil
}

// makeDependencies records the worktrees of the dependencies of the environment name being made,
// so that the cleanup never takes one for a folder no environment records, then makes each, its
// install cloned from its base/; it returns those it made.
func (m *Manager) makeDependencies(ctx context.Context, name string, deps []dependency) ([]dependency, error) {
	if len(deps) == 0 {
		return nil, nil
	}
	err := m.update(name, func(r *Record) {
		for _, d := range deps {
			r.Checkouts = append(r.Checkouts, d.checkout)
		}
	})
	if err != nil {
		return nil, err
	}
	var made []dependency
	for _, d := range deps {
		w := git.Worktree{Dir: d.checkout.Path, Start: d.checkout.Start, Lock: "colony env " + name}
		if err := m.addWorktree(ctx, d.repo, w); err != nil {
			return made, fmt.Errorf("the dependency %s: %w", d.repo, err)
		}
		made = append(made, d)
		paths, err := PathsOf(m.Paths, d.repo)
		if err != nil {
			return made, err
		}
		if _, err := m.Seed(ctx, d.file, paths.Base(), d.checkout.Path); err != nil {
			return made, fmt.Errorf("the dependency %s: %w", d.repo, err)
		}
	}
	return made, nil
}

// undoDependencies takes back the worktrees of dependencies a New that failed made.
func (m *Manager) undoDependencies(ctx context.Context, name string, made []dependency) {
	for _, d := range made {
		if err := m.discardWorktree(ctx, d.repo, d.checkout.Path); err != nil {
			m.Log.Warn().Err(err).Str("env", name).Str("dependency", d.repo.String()).Msg("the worktree of a dependency of an environment that failed to be made is left")
		}
	}
	m.emptyTrash()
}
