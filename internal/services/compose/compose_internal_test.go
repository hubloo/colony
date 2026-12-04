package compose

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/services"
)

func project(folder string) services.Project {
	return services.Project{Workspace: "shop", Folder: folder, Containers: []services.Container{
		{
			Name: "db", Image: "postgres:18.1-alpine",
			Env:     map[string]string{"POSTGRES_USER": "colony", "PASSWORD": "pa$word${HOME}"},
			Command: []string{"postgres", "-c", "max_connections=1000", "-c", "note=${USER}"},
			Ports:   []services.Published{{Host: 30001, Container: 5432}},
			Memory:  2 << 30, Shm: 256 << 20,
			Mounts: []services.Mount{
				{Source: folder + "/data/db", Target: "/var/lib/postgresql"},
				{Source: folder + "/garage.toml", Target: "/etc/garage.toml", ReadOnly: true},
			},
			Ready:  []string{"pg_isready", "-h", "127.0.0.1", "-U", "colony"},
			Labels: map[string]string{services.LabelColony: "true", services.LabelRepos: "acme/api"},
		},
		{Name: "search", Image: "getmeili/meilisearch:v1.20.0", Command: []string{"--x"}},
	}}
}

func TestRender(t *testing.T) {
	t.Parallel()
	out, err := Render(project("/tmp/root/workspaces/shop"))
	require.NoError(t, err)
	compose := string(out)
	for _, want := range []string{
		"name: colony-shop",
		"container_name: colony-shop.db",
		"POSTGRES_USER: colony",
		"max_connections=1000",
		"127.0.0.1:30001:5432",
		"mem_limit: 2048m",
		"shm_size: 256m",
		"/tmp/root/workspaces/shop/data/db:/var/lib/postgresql",
		"/tmp/root/workspaces/shop/garage.toml:/etc/garage.toml:ro",
		"restart: unless-stopped",
		"colony.repos: acme/api",
		"- pg_isready",
		"start_interval: 500ms",
		"container_name: colony-shop.search",
		"- --x",
		"PASSWORD: pa$$word$${HOME}",
		"note=$${USER}",
	} {
		assert.Contains(t, compose, want)
	}
	assert.NotContains(t, strings.ReplaceAll(compose, "$$", ""), "$", "every $ of a value escaped: compose reads none of them")
	_, search, found := strings.Cut(compose, "search:")
	require.True(t, found)
	assert.NotContains(t, search, "healthcheck", "ready once it runs")
	assert.NotContains(t, search, "mem_limit", "no memory, no bound")
}

func TestEngineNamesItsSocket(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	_, socket := Engine(home)
	assert.Equal(t, "/var/run/docker.sock", socket, "the socket of the system without another")

	desktop := filepath.Join(home, ".docker", "run", "docker.sock")
	require.NoError(t, os.MkdirAll(filepath.Dir(desktop), 0o750))
	require.NoError(t, os.WriteFile(desktop, nil, 0o600))
	_, socket = Engine(home)
	assert.Equal(t, desktop, socket)

	orbStack := filepath.Join(home, ".orbstack", "run", "docker.sock")
	require.NoError(t, os.MkdirAll(filepath.Dir(orbStack), 0o750))
	require.NoError(t, os.WriteFile(orbStack, nil, 0o600))
	program, socket := Engine(home)
	assert.Equal(t, orbStack, socket, "OrbStack first")
	assert.Equal(t, "docker", filepath.Base(program))
}

// fakeDocker writes a docker that logs its arguments, a line per call, lists the containers db and
// old of the workspace shop and those of compose restarting, bad and worse, and fails, saying
// why, when an argument holds "fail".
func fakeDocker(t *testing.T) (*compose, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := filepath.Join(dir, "docker")
	require.NoError(t, os.WriteFile(script, []byte(`#!/bin/sh
echo "$PATH|${SECRET_TOKEN:-}${DOCKER_HOST:-}|$*" >> "`+log+`"
for a in "$@"; do
  case "$a" in *fail*) echo "no such container" >&2; exit 1 ;; esac
done
case "$*" in
  *"ps --all"*) echo "colony-shop.db"; echo "colony-shop.old" ;;
  *"ps --status"*) echo "bad"; echo "worse" ;;
esac
`), 0o700)) //nolint:gosec // a program of the test
	environ := []string{"PATH=/usr/bin:/bin", "HOME=/nowhere", "SECRET_TOKEN=s3cr3t", "DOCKER_HOST=tcp://elsewhere:2375"}
	return &compose{docker: script, socket: "/tmp/engine.sock", environ: withPathFirst(dockerEnv(environ), dir)}, log
}

func calls(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	require.NoError(t, err)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestTheCommandsOfDocker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c, log := fakeDocker(t)
	p := project(filepath.Join(t.TempDir(), "workspaces", "shop"))
	file := filepath.Join(p.Folder, FileName)

	require.NoError(t, c.Up(ctx, p))
	written, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Contains(t, string(written), "name: colony-shop", "the compose file in the folder of the workspace")
	restarting, err := c.Restarting(ctx, p)
	require.NoError(t, err)
	assert.Equal(t, []string{"bad", "worse"}, restarting)
	require.NoError(t, c.Renew(ctx, p, []string{"db"}))
	out, err := c.Exec(ctx, "shop", "db", "psql", "-c", "select 1")
	require.NoError(t, err)
	assert.Empty(t, out)
	require.NoError(t, c.Copy(ctx, "shop", "db", "/tmp/a.sql", "/tmp/b.sql"))
	require.NoError(t, c.Down(ctx, "shop"))

	path := filepath.Dir(c.docker) + ":/usr/bin:/bin|"
	host := "--host unix:///tmp/engine.sock "
	assert.Equal(t, []string{
		path + "|" + host + "ps --all --filter label=com.docker.compose.project=colony-shop --format {{.Names}}",
		path + "|" + host + "rm --force --volumes colony-shop.old",
		path + "|" + host + "compose -p colony-shop -f " + file + " up --detach --wait --remove-orphans",
		path + "|" + host + "compose -p colony-shop -f " + file + " ps --status restarting --services",
		path + "|" + host + "compose -p colony-shop -f " + file + " rm --stop --force --volumes db",
		path + "|" + host + "compose -p colony-shop -f " + file + " up --detach --wait db",
		path + "|" + host + "exec colony-shop.db psql -c select 1",
		path + "|" + host + "cp /tmp/a.sql colony-shop.db:/tmp/b.sql",
		path + "|" + host + "ps --all --filter label=com.docker.compose.project=colony-shop --format {{.Names}}",
		path + "|" + host + "rm --force --volumes colony-shop.db colony-shop.old",
		path + "|" + host + "compose -p colony-shop down --volumes --remove-orphans",
	}, calls(t, log), "the socket of the engine named on every call, its folder first on the PATH, no other variable; "+
		"a container removed with its volumes, never left to compose, which leaves them")

	_, err = c.Exec(ctx, "shop", "db", "fail")
	require.ErrorContains(t, err, "docker exec colony-shop.db fail: exit status 1: no such container")
	_, err = c.Restarting(ctx, services.Project{Workspace: "fail", Folder: p.Folder})
	require.Error(t, err)
	for _, failing := range []string{"fail", "shop-fail"} {
		require.Error(t, c.Up(ctx, services.Project{Workspace: failing, Folder: p.Folder}), failing)
		require.Error(t, c.Down(ctx, failing), failing)
		require.Error(t, c.Renew(ctx, services.Project{Workspace: failing, Folder: p.Folder}, []string{"db"}), failing)
	}

	blocked := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	require.Error(t, c.Up(ctx, services.Project{Workspace: "shop", Folder: filepath.Join(blocked, "shop")}), "no folder for the compose file")
	taken := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(taken, FileName), 0o750))
	require.Error(t, c.Up(ctx, services.Project{Workspace: "shop", Folder: taken}), "a folder where the compose file goes")
}

func TestTwoWorkspacesNeverShareAContainer(t *testing.T) {
	t.Parallel()
	assert.NotEqual(t, Name("shop-api", "db"), Name("shop", "api-db"))
	assert.Equal(t, "colony-shop.db", Name("shop", "db"))

	c, log := fakeDocker(t)
	for _, names := range [][2]string{{"shop", "api.db"}, {"shop.api", "db"}, {"Shop", "db"}, {"shop", ""}, {"../shop", "db"}} {
		_, err := c.Exec(t.Context(), names[0], names[1], "true")
		require.ErrorIs(t, err, ErrInvalidName, names)
		require.ErrorIs(t, c.Copy(t.Context(), names[0], names[1], "/tmp/a", "/tmp/b"), ErrInvalidName, names)
		if names[0] != "shop" {
			_, err = c.Restarting(t.Context(), services.Project{Workspace: names[0]})
			require.ErrorIs(t, err, ErrInvalidName, names)
			require.ErrorIs(t, c.Down(t.Context(), names[0]), ErrInvalidName, names)
		}
		require.ErrorIs(t, c.Up(t.Context(), services.Project{Workspace: names[0], Containers: []services.Container{{Name: names[1]}}}), ErrInvalidName, names)
		require.ErrorIs(t, c.Renew(t.Context(), services.Project{Workspace: names[0]}, []string{names[1]}), ErrInvalidName, names)
	}
	assert.NoFileExists(t, log, "a name refused reaches no docker")
}

func TestNewRunsDockerWithItsFolderFirstOnThePath(t *testing.T) {
	t.Parallel()
	c, ok := New(t.TempDir(), []string{"HOME=/nowhere", "COMPOSE_FILE=/elsewhere.yaml", "API_KEY=k"}).(*compose)
	require.True(t, ok)
	assert.Equal(t, "/var/run/docker.sock", c.socket)
	assert.Equal(t, []string{"HOME=/nowhere", "PATH=" + filepath.Dir(c.docker)}, c.environ, "a PATH even without one, and nothing else")
}
