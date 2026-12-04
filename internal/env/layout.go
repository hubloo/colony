// Package env keeps the repositories of a Mac and makes and removes their environments
// (docs/environments.md). A repository is a bare clone fetched from its origin, under
// <root>/repos/<owner>/<name>, and base/, the warm worktree of its default branch. An environment
// is the work of one agent: a worktree of the repository on its own branch, its block of ports,
// its install cloned from base/, recorded in the registry of Colony.
package env

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hubloo/colony/internal/machine"
)

// ErrInvalidRepo is returned for a repository not written owner/name.
var ErrInvalidRepo = errors.New("INVALID_REPOSITORY")

var segment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Repo is a repository of a forge, owner/name.
type Repo struct {
	Owner string
	Name  string
}

// ParseRepo reads owner/name.
func ParseRepo(s string) (Repo, error) {
	owner, name, ok := strings.Cut(s, "/")
	if !ok || !segment.MatchString(owner) || !segment.MatchString(name) || name == ".." || owner == ".." {
		return Repo{}, fmt.Errorf("%w: %q, write owner/name", ErrInvalidRepo, s)
	}
	return Repo{Owner: owner, Name: name}, nil
}

// String is the repository written owner/name.
func (r Repo) String() string { return r.Owner + "/" + r.Name }

// PathsOf returns the folders of a repository under the root; machine.ErrInvalidName for a
// repository whose name would leave its place.
func PathsOf(root machine.Paths, r Repo) (machine.RepoPaths, error) {
	return root.Repo(r.Owner, r.Name) //nolint:wrapcheck // names what is invalid
}

// ShimsOf is where Colony writes the shims of the tools of an environment (xcodebuild, swift),
// under the tools of the Mac, which the commands read and never write.
func ShimsOf(root machine.Paths, r Repo, name string) (string, error) {
	return root.Shims(r.Owner, r.Name, name) //nolint:wrapcheck // names what is invalid
}

// RegistryDir is the folder of the records of the environments.
func RegistryDir(root machine.Paths) string { return root.Registry() }

// BaseName is the name of the environment of base/ of a repository: no environment takes it, and
// the cleanup keeps what is named after it (its home, its shims).
func BaseName(r Repo) string { return "base-" + strings.ToLower(r.Owner+"-"+r.Name) }

// GradleReadOnlyCache is where the environments of a repository read the dependencies base/
// downloaded (GRADLE_RO_DEP_CACHE): the caches of the Gradle home of base/.
func GradleReadOnlyCache(p machine.RepoPaths, r Repo) (string, error) {
	home, err := p.Home(BaseName(r))
	if err != nil {
		return "", err //nolint:wrapcheck // names what is invalid
	}
	return filepath.Join(home, "gradle", "caches"), nil
}

// Trash is the folder what Colony removes goes through: moved there in one rename, then deleted,
// so that a removal cut short never leaves half a folder where it was, and so that the slow part
// of a removal holds no lock.
func Trash(root machine.Paths) string { return filepath.Join(root.Root, ".removing") }

// ConfigFile is the file Colony keeps beside the clone of a repository.
const ConfigFile = "colony.json"
