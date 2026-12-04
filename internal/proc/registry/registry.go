// Package registry finds the environments of the processes in the registry of the environments of
// the root: an environment as its record has it, its colony.yaml read in its worktree, and the
// worktrees it holds of the repositories it depends on.
package registry

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/run"
)

// Module provides the Environments of the processes from the registry of the environments.
var Module = fx.Module("procregistry", fx.Provide(New))

type environments struct {
	records env.Registry
}

// New returns the Environments the records of the registry describe.
func New(records env.Registry) proc.Environments {
	return environments{records: records}
}

func (e environments) Environment(_ context.Context, name string) (proc.Environment, error) {
	rec, err := e.records.Load(name)
	if err != nil {
		return proc.Environment{}, err //nolint:wrapcheck // names the environment
	}
	i := slices.IndexFunc(rec.Checkouts, func(c env.Checkout) bool { return !c.ReadOnly })
	if i < 0 {
		return proc.Environment{}, fmt.Errorf("%w: %s has no worktree of its own", run.ErrInvalidEnvironment, name)
	}
	own := rec.Checkouts[i]
	f, err := load(own.Path)
	if err != nil {
		return proc.Environment{}, err
	}
	return proc.Environment{
		Run:  run.Environment{Name: rec.Name, Repo: own.Repo, Worktree: own.Path, Base: own.Base, Ports: rec.Ports},
		File: f,
	}, nil
}

func (e environments) Dependencies(_ context.Context, name string, f *colonyfile.File) ([]proc.Dependency, error) {
	if len(f.Depends) == 0 {
		return nil, nil
	}
	rec, err := e.records.Load(name)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the environment
	}
	var deps []proc.Dependency
	for _, repo := range slices.Sorted(maps.Keys(f.Depends)) {
		seen, err := env.Dependency(rec, rec.RepoOwner(), repo)
		if err != nil {
			return nil, err //nolint:wrapcheck // names the dependency
		}
		c := seen.Checkouts[0]
		file, err := load(c.Path)
		if err != nil {
			return nil, fmt.Errorf("the dependency %s: %w", repo, err)
		}
		deps = append(deps, proc.Dependency{Name: repo, Environment: proc.Environment{
			Run:  run.Environment{Name: rec.Name, Repo: c.Repo, Worktree: c.Path, Ports: seen.Ports},
			File: file,
		}})
	}
	return deps, nil
}

// load reads the colony.yaml of a worktree.
func load(worktree string) (*colonyfile.File, error) {
	f, err := colonyfile.Load(filepath.Join(worktree, colonyfile.FileName))
	if err != nil {
		return nil, fmt.Errorf("the %s of %s: %w", colonyfile.FileName, worktree, err)
	}
	return f, nil
}
