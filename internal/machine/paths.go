// Package machine holds the layout of the root of Colony, what the user wants of the Mac
// (machine.yaml), what it has (machine.state.yaml, measured through a Machine), and the budget it
// leaves to the runs.
package machine

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/pkg/client"
)

// ErrInvalidName is returned for a name of a folder under the root that would leave its place:
// empty, "." or "..", or holding a slash or a NUL.
var ErrInvalidName = errors.New("INVALID_NAME")

// LoadPaths gives the folders of the root the configuration of Colony names (config.Load:
// COLONY_ROOT, ~/.colony when it is empty, refused when the service cannot live in it).
func LoadPaths() (Paths, error) {
	cfg, err := config.Load()
	if err != nil {
		return Paths{}, err //nolint:wrapcheck // already says what failed
	}
	return NewPaths(cfg.Root)
}

// NewPaths gives the folders of root, refusing a root the service cannot live in
// (client.CheckRoot, client.ErrInvalidRoot).
func NewPaths(root string) (Paths, error) {
	if err := client.CheckRoot(root); err != nil {
		return Paths{}, err //nolint:wrapcheck // already says what failed
	}
	return Paths{Root: root}, nil
}

// File names, in the folder of the state of Colony.
const (
	WantedFile = "machine.yaml"
	StateFile  = "machine.state.yaml"
)

// Paths are the folders of the root. The worktrees, base/ and the builds are cloned from one
// another, which APFS does only within a volume: they all live under the root.
type Paths struct {
	// Root is the root of Colony, absolute.
	Root string
}

// Service gives the files of the service under the root: its socket, its lock and its log.
func (p Paths) Service() client.Paths { return client.Paths{Root: p.Root} }

// Colony is the folder of the state of Colony: the files of the service (Service), the registry
// of the environments, machine.yaml and what Colony measured.
func (p Paths) Colony() string { return p.Service().Dir() }

// Tools is the folder of the toolchains and tools Colony installs, which the commands read and
// never write.
func (p Paths) Tools() string { return filepath.Join(p.Root, "tools") }

// AndroidSDK is the Android SDK of the root, which colony doctor --fix installs and every command
// reaches (ANDROID_HOME).
func (p Paths) AndroidSDK() string { return filepath.Join(p.Tools(), "android-sdk") }

// Wanted is the path of machine.yaml.
func (p Paths) Wanted() string { return filepath.Join(p.Colony(), WantedFile) }

// State is the path of machine.state.yaml.
func (p Paths) State() string { return filepath.Join(p.Colony(), StateFile) }

// Registry is the folder of the records of the environments.
func (p Paths) Registry() string { return filepath.Join(p.Colony(), "envs") }

// Results is the folder of the successes the cache of results keeps, by repository.
func (p Paths) Results() string { return filepath.Join(p.Colony(), "results") }

// Generated is the folder of the values Colony generates for the environments.
func (p Paths) Generated() string { return filepath.Join(p.Colony(), "generated") }

// Devices is the file of the simulators and emulators lent to the environments.
func (p Paths) Devices() string { return filepath.Join(p.Colony(), "devices.json") }

// AVD is the folder of the Android virtual devices Colony makes.
func (p Paths) AVD() string { return filepath.Join(p.Colony(), "avd") }

// Temp is the private folder of the temporary files of the service.
func (p Paths) Temp() string { return filepath.Join(p.Colony(), "tmp") }

// Cache holds the caches of the tools shared by the environments of every repository.
func (p Paths) Cache() string { return filepath.Join(p.Root, "cache") }

// TrustedCache holds the caches of the tools only the base/ of each repository writes.
func (p Paths) TrustedCache() string { return filepath.Join(p.Root, "cache-trusted") }

// Shims is where Colony writes the shims of the tools of the environment env of the repository
// owner/name (xcodebuild, swift), under the tools.
func (p Paths) Shims(owner, name, env string) (string, error) {
	if err := CheckNames("shims", owner, name, env); err != nil {
		return "", err
	}
	return filepath.Join(p.Tools(), "shims", owner, name, env), nil
}

// Workspaces holds the folders of the workspaces, which share their services.
func (p Paths) Workspaces() string { return filepath.Join(p.Root, "workspaces") }

// Workspace is the folder of a workspace: its services, their data and their templates.
func (p Paths) Workspace(name string) (string, error) {
	if err := CheckNames("workspace", name); err != nil {
		return "", err
	}
	return filepath.Join(p.Workspaces(), name), nil
}

// Repos holds the folders of the repositories, as repos/<owner>/<name>.
func (p Paths) Repos() string { return filepath.Join(p.Root, "repos") }

// Repo gives the folders of the repository owner/name.
func (p Paths) Repo(owner, name string) (RepoPaths, error) {
	if err := CheckNames("repository", owner, name); err != nil {
		return RepoPaths{}, err
	}
	return RepoPaths{Root: filepath.Join(p.Repos(), owner, name)}, nil
}

// RepoPaths are the folders of a repository under the root.
type RepoPaths struct {
	// Root is the folder of the repository, repos/<owner>/<name> under the root of Colony.
	Root string
}

// Git is the bare clone, shared by base/ and every environment.
func (p RepoPaths) Git() string { return filepath.Join(p.Root, "git") }

// Base is the warm worktree of the default branch.
func (p RepoPaths) Base() string { return filepath.Join(p.Root, "base") }

// Envs holds the worktrees of the environments.
func (p RepoPaths) Envs() string { return filepath.Join(p.Root, "envs") }

// Env is the worktree of an environment.
func (p RepoPaths) Env(name string) (string, error) { return p.of("envs", name) }

// Cache holds the build caches of the repository.
func (p RepoPaths) Cache() string { return filepath.Join(p.Root, "cache") }

// TrustedCache is the cache of the repository for base/ alone.
func (p RepoPaths) TrustedCache() string { return filepath.Join(p.Root, "cache-trusted") }

// Builds holds the outputs base/ built, by target and key: the environments read them, never
// write them.
func (p RepoPaths) Builds() string { return filepath.Join(p.Root, "builds") }

// Artifacts holds what an environment produced to keep.
func (p RepoPaths) Artifacts(name string) (string, error) { return p.of("artifacts", name) }

// Home is the home of the tools of an environment, its own alone: what Apple's tools, Expo and
// Maestro keep (their caches, their settings, the token of an account), never shared.
func (p RepoPaths) Home(name string) (string, error) { return p.of("homes", name) }

// Logs holds the output of the commands of an environment.
func (p RepoPaths) Logs(name string) (string, error) { return p.of("logs", name) }

// of is the folder of the environment name in the folder kind of the repository.
func (p RepoPaths) of(kind, name string) (string, error) {
	if err := CheckNames("environment", name); err != nil {
		return "", err
	}
	return filepath.Join(p.Root, kind, name), nil
}

// CheckNames refuses a name, of a what, that would take a folder out of its place under the root
// (ErrInvalidName).
func CheckNames(what string, names ...string) error {
	for _, name := range names {
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
			return fmt.Errorf("%w: %q, as the name of a %s", ErrInvalidName, name, what)
		}
	}
	return nil
}
