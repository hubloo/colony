// Package inprocess assembles the repositories, the environments and the cleanup of the root in
// the process of a command, with the technologies of this Mac: git by its command line, folders
// cloned by APFS (copied on a volume that cannot clone), the registry in files, the identity and
// credentials of the user, and the services of the workspaces on the engine of containers of the
// Mac.
package inprocess

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/rs/zerolog"

	"github.com/hubloo/colony/internal/cloner"
	"github.com/hubloo/colony/internal/cloner/apfs"
	copycloner "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/gc"
	"github.com/hubloo/colony/internal/git"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/user"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/services"
	"github.com/hubloo/colony/internal/services/compose"
	"github.com/hubloo/colony/pkg/kit/config"
	"github.com/hubloo/colony/pkg/kit/logger"
)

// Environments opens the repositories and environments of the root COLONY_ROOT names, logging the
// warnings to stderr.
func Environments(ctx context.Context, stderr io.Writer) (*env.Manager, error) {
	c, err := Collector(ctx, stderr)
	if err != nil {
		return nil, err
	}
	return c.Envs, nil
}

// Collector opens the cleanup of the root COLONY_ROOT names, and its environments, logging the
// warnings to stderr.
func Collector(_ context.Context, stderr io.Writer) (*gc.Collector, error) {
	paths, err := machine.LoadPaths()
	if err != nil {
		return nil, fmt.Errorf("the root of Colony: %w", err)
	}
	log, err := logger.New(stderr, "warn", true)
	if err != nil {
		return nil, err //nolint:wrapcheck // names what failed
	}
	return Open(paths, log)
}

// Open assembles the environments and the cleanup of root.
func Open(root machine.Paths, log zerolog.Logger) (*gc.Collector, error) {
	if err := os.MkdirAll(root.Root, 0o750); err != nil {
		return nil, fmt.Errorf("the root of Colony: %w", err)
	}
	m := env.NewManager(root, files.NewRegistry(root.Registry()), gitcli.New(), clonerOf(root, log), user.NewIdentity(), user.NewCredentials())
	m.Log = log
	// The home of the user is where the engines of containers keep their sockets; without one,
	// the socket of the system.
	home, _ := os.UserHomeDir()
	m.Services = services.New(services.Options{
		Paths:      root,
		Containers: compose.New(home, config.Environ()),
		Workspaces: MainFiles{Envs: m},
		Records:    m,
	})
	c := &gc.Collector{Paths: root, Envs: m, Disk: gc.DiskOf(root), Now: time.Now, Log: log}
	m.Room = c.Room
	return c, nil
}

// MainFiles gives the services of a workspace the colony.yaml of the default branch of each of its
// repositories, where the services a branch adds take effect once merged.
type MainFiles struct {
	Envs *env.Manager
}

// Files reads the colony.yaml of the default branch of each repository of a workspace, checked
// whole as colony validate checks it: a file with any problem, a key of a later version included,
// refuses the services of the workspace, saying which repository and why, rather than give its
// names to the containers and their folders. A default branch without one declares nothing.
func (f MainFiles) Files(ctx context.Context, workspace string) (map[string]*colonyfile.File, error) {
	repos, err := f.Envs.Repos(workspace)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the repository
	}
	files := make(map[string]*colonyfile.File, len(repos))
	for _, repo := range repos {
		file, err := f.mainFile(ctx, repo)
		if err != nil {
			return nil, err
		}
		files[repo.String()] = file
	}
	return files, nil
}

// mainFile reads and checks the colony.yaml of the default branch of a repository.
func (f MainFiles) mainFile(ctx context.Context, repo env.Repo) (*colonyfile.File, error) {
	paths, err := env.PathsOf(f.Envs.Paths, repo)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the repository
	}
	data, err := f.Envs.Git.ReadFile(ctx, paths.Git(), "refs/remotes/origin/HEAD", colonyfile.FileName)
	if errors.Is(err, git.ErrNoPath) {
		return &colonyfile.File{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the %s of the default branch of %s: %w", colonyfile.FileName, repo, err)
	}
	file, problems, err := colonyfile.Check(data)
	if err != nil {
		return nil, fmt.Errorf("%s: the %s of its default branch: %w", repo, colonyfile.FileName, err)
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%w: %s, the %s of its default branch: %s; the services of its workspace are refused until it is fixed",
			colonyfile.ErrProblems, repo, colonyfile.FileName, problems[0])
	}
	return file, nil
}

// clonerOf clones with APFS where the volume of the root can, and copies, slower, where it
// cannot, saying so.
func clonerOf(root machine.Paths, log zerolog.Logger) cloner.Cloner {
	if apfs.Supported(root.Root) {
		return apfs.New()
	}
	log.Warn().Str("root", root.Root).Msg("the volume of the root does not clone folders (not APFS): they are copied, slower")
	return copycloner.New()
}
