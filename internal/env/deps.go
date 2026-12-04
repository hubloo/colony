package env

import (
	"errors"
	"fmt"
	"strings"
)

// ErrDependency is returned for a dependency an environment cannot run.
var ErrDependency = errors.New("INVALID_DEPENDENCY")

// DependencyPort names the port of a dependency in the ports of an environment: <repo>.<port>.
func DependencyPort(dep, port string) string { return dep + "." + port }

// Dependency is the environment as a dependency of its repository (depends) sees it: its worktree
// of that repository, read only, first, as the one its processes run in; its ports, those named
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
