package services

import (
	"context"
	"errors"
	"fmt"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/git"
)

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

// Workspaces lists the workspaces of the repositories of the root, each once, in order.
func (f MainFiles) Workspaces() ([]string, error) {
	repos, err := f.Envs.AllRepos()
	if err != nil {
		return nil, err //nolint:wrapcheck // names what failed
	}
	seen := map[string]bool{}
	var out []string
	for _, repo := range repos {
		c, err := f.Envs.Config(repo)
		if err != nil {
			return nil, err //nolint:wrapcheck // names the repository
		}
		if !seen[c.Workspace] {
			seen[c.Workspace] = true
			out = append(out, c.Workspace)
		}
	}
	return out, nil
}
