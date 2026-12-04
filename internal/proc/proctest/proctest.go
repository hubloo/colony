// Package proctest is the contract every proc.Environments passes.
package proctest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/proc"
)

// Environment is an environment the contract asks for: what an implementation keeps of it.
type Environment struct {
	Name string
	// Repo is its repository, owner/name.
	Repo  string
	Ports map[string]int
	// File is the colony.yaml of its worktree.
	File string
	// Dependencies are the repositories of its owner it holds a worktree of, by name.
	Dependencies map[string]Dependency
}

// Dependency is a repository an environment holds a worktree of.
type Dependency struct {
	// File is the colony.yaml of its worktree.
	File string
	// Ports are its ports, as it names them.
	Ports map[string]int
}

// Make returns the Environments that know envs, each with its worktree and those of its
// dependencies holding their colony.yaml.
type Make func(t *testing.T, envs ...Environment) proc.Environments

const appFile = `version: 1
ports: [http]
depends:
  api: { processes: [web] }
commands:
  lint: { run: "true", cpu: 1, memory: 1g }
  check: [lint]
`

const apiFile = `version: 1
ports: [http, admin]
processes:
  web: { run: "true", port: http, cpu: 1, memory: 1g }
commands:
  lint: { run: "true", cpu: 1, memory: 1g }
  check: [lint]
`

// Run runs the contract of what finds the environments of the processes against the Environments
// newEnvironments returns.
func Run(t *testing.T, newEnvironments Make) {
	t.Helper()
	app := Environment{
		Name: "task_1", Repo: "acme/app", File: appFile,
		Ports:        map[string]int{"http": 20000, "api.http": 20001, "api.admin": 20002},
		Dependencies: map[string]Dependency{"api": {File: apiFile, Ports: map[string]int{"http": 20001, "admin": 20002}}},
	}

	t.Run("an environment is found by its name, with its colony.yaml", func(t *testing.T) {
		e := newEnvironments(t, app)
		env, err := e.Environment(t.Context(), "task_1")
		require.NoError(t, err)
		assert.Equal(t, "task_1", env.Run.Name)
		assert.Equal(t, "acme/app", env.Run.Repo)
		assert.Equal(t, 20000, env.Run.Ports["http"])
		assert.False(t, env.Run.Trusted)
		assert.Equal(t, []string{"http"}, env.File.Ports)
		read, err := colonyfile.Load(filepath.Join(env.Run.Worktree, colonyfile.FileName))
		require.NoError(t, err, "its worktree holds the file")
		assert.Equal(t, env.File, read)
	})

	t.Run("an environment no one made is an error", func(t *testing.T) {
		e := newEnvironments(t, app)
		_, err := e.Environment(t.Context(), "task_2")
		require.Error(t, err)
	})

	t.Run("the dependencies are the worktrees it holds of the repositories it depends on", func(t *testing.T) {
		e := newEnvironments(t, app)
		env, err := e.Environment(t.Context(), "task_1")
		require.NoError(t, err)
		deps, err := e.Dependencies(t.Context(), "task_1", env.File)
		require.NoError(t, err)
		require.Len(t, deps, 1)
		d := deps[0]
		assert.Equal(t, "api", d.Name)
		assert.Equal(t, "task_1", d.Run.Name, "the environment, as the dependency sees it")
		assert.Equal(t, "acme/api", d.Run.Repo)
		assert.NotEqual(t, env.Run.Worktree, d.Run.Worktree)
		assert.Equal(t, map[string]int{"http": 20001, "admin": 20002}, d.Run.Ports, "its ports under their own names")
		assert.Contains(t, d.File.Processes, "web")
		_, err = os.Stat(filepath.Join(d.Run.Worktree, colonyfile.FileName))
		require.NoError(t, err, "its worktree holds its file")
	})

	t.Run("a dependency it holds no worktree of is an error", func(t *testing.T) {
		lone := app
		lone.Dependencies = nil
		e := newEnvironments(t, lone)
		env, err := e.Environment(t.Context(), "task_1")
		require.NoError(t, err)
		_, err = e.Dependencies(t.Context(), "task_1", env.File)
		require.Error(t, err)
		deps, err := e.Dependencies(t.Context(), "task_1", &colonyfile.File{})
		require.NoError(t, err)
		assert.Empty(t, deps, "none named")
	})
}
