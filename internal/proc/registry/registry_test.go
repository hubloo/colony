package registry_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/proc/proctest"
	"github.com/hubloo/colony/internal/proc/registry"
	"github.com/hubloo/colony/internal/run"
)

// records keeps envs in a registry of files, their worktrees under root as Colony lays them out.
func records(t *testing.T, root string, envs ...proctest.Environment) env.Registry {
	t.Helper()
	r := files.NewRegistry(filepath.Join(root, "colony", "envs"))
	write := func(repo, name, file string) string {
		dir := filepath.Join(root, "repos", repo, "envs", name)
		require.NoError(t, os.MkdirAll(dir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, colonyfile.FileName), []byte(file), 0o600))
		return dir
	}
	for _, e := range envs {
		rec := env.Record{Name: e.Name, State: env.StateReady, Ports: e.Ports}
		rec.Checkouts = append(rec.Checkouts, env.Checkout{Repo: e.Repo, Path: write(e.Repo, e.Name, e.File), Branch: "colony/" + e.Name})
		owner, _, _ := strings.Cut(e.Repo, "/")
		for name, d := range e.Dependencies {
			repo := owner + "/" + name
			rec.Checkouts = append(rec.Checkouts, env.Checkout{Repo: repo, Path: write(repo, e.Name, d.File), ReadOnly: true})
		}
		require.NoError(t, r.Save(rec))
	}
	return r
}

func TestTheContractOfTheEnvironments(t *testing.T) {
	t.Parallel()
	proctest.Run(t, func(t *testing.T, envs ...proctest.Environment) proc.Environments {
		t.Helper()
		return registry.New(records(t, t.TempDir(), envs...))
	})
}

func TestAnEnvironmentTheRegistryCannotRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	r := records(t, root, proctest.Environment{Name: "task_1", Repo: "acme/app", File: "version: 1\nbogus: true\n"})
	e := registry.New(r)
	_, err := e.Environment(t.Context(), "task_1")
	require.ErrorIs(t, err, colonyfile.ErrInvalidFile)

	require.NoError(t, r.Save(env.Record{Name: "task_2", Checkouts: []env.Checkout{{Repo: "acme/api", Path: root, ReadOnly: true}}}))
	_, err = e.Environment(t.Context(), "task_2")
	require.ErrorIs(t, err, run.ErrInvalidEnvironment)

	f := &colonyfile.File{Depends: map[string]colonyfile.Dependency{"api": {Processes: []string{"web"}}}}
	_, err = e.Dependencies(t.Context(), "task_3", f)
	require.ErrorIs(t, err, env.ErrEnvNotFound)

	require.NoError(t, r.Save(env.Record{Name: "task_4", Checkouts: []env.Checkout{
		{Repo: "acme/app", Path: root},
		{Repo: "acme/api", Path: filepath.Join(root, "gone"), ReadOnly: true},
	}}))
	_, err = e.Dependencies(t.Context(), "task_4", f)
	require.ErrorContains(t, err, "the dependency api")
	assert.ErrorIs(t, err, os.ErrNotExist)
}
