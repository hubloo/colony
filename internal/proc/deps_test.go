package proc_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/vars"
)

// apiFile serves its folder on its port http, telling which worktree it runs in.
const apiFile = `version: 1
ports: [http, admin]
processes:
  web: { run: 'pwd > served && ` + server + `', port: http, ready: /, cpu: 1, memory: 1g }
  jobs: { run: "exec sleep 30", cpu: 1, memory: 1g }
commands:
  lint: { run: "true", cpu: 1, memory: 1g }
  check: [lint]
`

// appFile reaches the API it depends on.
const appFile = `version: 1
ports: [http]
depends:
  api: { processes: [web, jobs] }
env:
  API_URL: ${deps.api.url}
processes:
  web: { run: "exec sleep 30", port: http, cpu: 1, memory: 1g }
  worker: { run: "exec sleep 30", start: manual, cpu: 1, memory: 1g }
commands:
  test: { run: 'echo "$API_URL" && curl -fsS "$API_URL/served"', cpu: 1, memory: 1g }
  lint: { run: "true", env: { API_URL: ~ }, cpu: 1, memory: 1g }
  build: { run: "true", processes: [worker], env: { API_URL: ~ }, cpu: 1, memory: 1g }
  check: [lint]
`

// withDependency is task_1 of acme/app, holding a worktree of acme/api it depends on, whose ports
// follow its own in its block.
func withDependency(t *testing.T) (fixture, proc.Dependency) {
	t.Helper()
	f := newFixture(t, nil)
	f.file = parse(t, appFile)
	f.env.Repo = "acme/app"
	f.env.Worktree = folder(f.paths, "app", "envs")
	require.NoError(t, os.MkdirAll(f.env.Worktree, 0o750))
	dep := proc.Dependency{Name: "api", Environment: proc.Environment{
		Run: run.Environment{
			Name: "task_1", Repo: "acme/api", Worktree: folder(f.paths, "api", "envs"),
			Ports: map[string]int{"http": freePort(t), "admin": freePort(t)},
		},
		File: parse(t, apiFile),
	}}
	f.env.Ports["api.http"], f.env.Ports["api.admin"] = dep.Run.Ports["http"], dep.Run.Ports["admin"]
	f.envs.add(f.env, f.file, dep)
	f.runner.Values = f.sup.DependencyValues
	return f, dep
}

func TestACommandReachesTheProcessOfItsDependency(t *testing.T) {
	t.Parallel()
	f, dep := withDependency(t)

	require.NoError(t, f.sup.StartNeeded(t.Context(), f.env, f.file, "test"))
	var out bytes.Buffer
	results, err := f.runner.Run(t.Context(), run.Job{Env: f.env, File: f.file, Name: "test", Out: &out})
	require.NoError(t, err, out.String())
	require.Len(t, results, 1)
	require.Zero(t, results[0].ExitCode, out.String())
	assert.Contains(t, out.String(), "http://127.0.0.1:"+strconv.Itoa(dep.Run.Ports["http"])+"\n", "deps.api.url: the port of its first process")
	assert.Contains(t, out.String(), dep.Run.Worktree, "the process runs in the worktree of the dependency")

	var names []string
	for _, st := range f.sup.Ps("task_1") {
		names = append(names, st.Name)
		assert.Equal(t, proc.Ready, st.State)
	}
	assert.Equal(t, []string{"api/jobs", "api/web"}, names, "known apart from the processes of the environment")
	logged, err := f.sup.Tail("task_1", "api/web", 20)
	require.NoError(t, err)
	assert.Contains(t, logged, "GET /served", "its log, as colony logs api/web reads it")
	assert.FileExists(t, filepath.Join(folder(f.paths, "api", "logs"), "api-web.log"))
}

// A dependency that depends on another repository itself runs in the environment all the same: what
// it depends on is no part of it, and the variables naming it are left out of its processes.
func TestADependencyDependingOnAnotherRunsWithoutIt(t *testing.T) {
	t.Parallel()
	f, dep := withDependency(t)
	dep.File = parse(t, strings.Replace(apiFile, "ports: [http, admin]", `ports: [http, admin]
depends:
  auth: { processes: [server] }
env:
  AUTH_URL: ${deps.auth.url}
  MODE: dependency`, 1))
	dep.File.Processes["web"] = colonyfile.Process{Run: `echo "auth:[$AUTH_URL] mode:[$MODE]"; ` + server, Port: "http", Ready: "/", CPU: 1, Memory: gb}
	f.envs.add(f.env, f.file, dep)

	require.NoError(t, f.sup.StartDependencies(t.Context(), f.env, f.file))
	logged, err := f.sup.Tail("task_1", "api/web", 20)
	require.NoError(t, err)
	assert.Contains(t, logged, "auth:[] mode:[dependency]")
	v, err := f.sup.DependencyValues(t.Context(), dep.Run, dep.File)
	require.ErrorContains(t, err, "INVALID_DEPENDENCY", "asked for its own file as an environment would, it reaches what it lacks")
	assert.Nil(t, v)
}

func TestTheAddressesOfTheDependencies(t *testing.T) {
	t.Parallel()
	f, dep := withDependency(t)
	v, err := f.sup.DependencyValues(t.Context(), f.env, f.file)
	require.NoError(t, err)
	assert.Equal(t, vars.Values{
		"deps.api.url":         "http://127.0.0.1:" + strconv.Itoa(dep.Run.Ports["http"]),
		"deps.api.ports.http":  strconv.Itoa(dep.Run.Ports["http"]),
		"deps.api.ports.admin": strconv.Itoa(dep.Run.Ports["admin"]),
	}, v)

	base := f.env
	base.Trusted = true
	v, err = f.sup.DependencyValues(t.Context(), base, f.file)
	require.NoError(t, err)
	assert.Empty(t, v, "base/ holds no worktree of a dependency")

	v, err = f.sup.DependencyValues(t.Context(), f.env, &colonyfile.File{})
	require.NoError(t, err)
	assert.Empty(t, v, "no dependency")

	portless := parse(t, appFile)
	portless.Depends["api"] = colonyfile.Dependency{Processes: []string{"jobs"}}
	v, err = f.sup.DependencyValues(t.Context(), f.env, portless)
	require.NoError(t, err)
	assert.NotContains(t, v, "deps.api.url", "its first process has no port")
	assert.Contains(t, v, "deps.api.ports.http")
}

func TestDependenciesNoOneTellsOf(t *testing.T) {
	t.Parallel()
	f, _ := withDependency(t)
	f.envs.err = errors.New("INVALID_DEPENDENCY: task_1 holds no worktree of acme/api")
	_, err := f.sup.DependencyValues(t.Context(), f.env, f.file)
	require.ErrorContains(t, err, "INVALID_DEPENDENCY")
	require.ErrorContains(t, f.sup.StartNeeded(t.Context(), f.env, f.file, "test"), "test: INVALID_DEPENDENCY")

	f.sup.Environments = nil
	_, err = f.sup.DependencyValues(t.Context(), f.env, f.file)
	require.ErrorIs(t, err, proc.ErrNoEnvironments)
}

func TestColonyStartStartsTheDependenciesFirst(t *testing.T) {
	t.Parallel()
	f, _ := withDependency(t)

	started, err := f.sup.StartProcesses(t.Context(), f.env, f.file, "")
	require.NoError(t, err)
	require.Len(t, started, 1, "start: manual waits to be named")
	assert.Equal(t, "web", started[0].Name)
	assert.Equal(t, f.env.Ports["http"], started[0].Port)
	assert.Len(t, f.sup.Ps("task_1"), 3, "web, and api/web and api/jobs of the dependency")

	started, err = f.sup.StartProcesses(t.Context(), f.env, f.file, "worker")
	require.NoError(t, err)
	require.Len(t, started, 1)
	assert.Equal(t, "worker", started[0].Name)

	_, err = f.sup.StartProcesses(t.Context(), f.env, f.file, "nope")
	require.ErrorIs(t, err, proc.ErrUnknownProcess)
}

func TestACommandStartsTheProcessesItNeeds(t *testing.T) {
	t.Parallel()
	f, _ := withDependency(t)
	require.NoError(t, f.sup.StartNeeded(t.Context(), f.env, f.file, "lint"))
	assert.Empty(t, f.sup.Ps("task_1"), "lint needs nothing")

	require.NoError(t, f.sup.StartNeeded(t.Context(), f.env, f.file, "build"))
	var names []string
	for _, st := range f.sup.Ps("task_1") {
		names = append(names, st.Name)
	}
	assert.Equal(t, []string{"api/jobs", "api/web", "worker"}, names, "its process, and the dependencies its processes may reach")

	broken := parse(t, appFile)
	broken.Processes["worker"] = colonyfile.Process{Run: "exit 1", Ready: `log "up"`, CPU: 1, Memory: gb}
	f.sup.Stop("task_1", "worker")
	err := f.sup.StartNeeded(t.Context(), f.env, broken, "build")
	require.ErrorIs(t, err, proc.ErrCrashed)
	assert.Contains(t, err.Error(), "build needs worker")
}

func TestADependencyThatCannotStart(t *testing.T) {
	t.Parallel()
	f, dep := withDependency(t)
	dep.File = parse(t, apiFile)
	dep.File.Processes["web"] = colonyfile.Process{Run: "exit 1", Port: "http", Ready: "/", CPU: 1, Memory: gb}
	f.envs.add(f.env, f.file, dep)
	_, err := f.sup.StartProcesses(context.WithoutCancel(t.Context()), f.env, f.file, "")
	require.ErrorIs(t, err, proc.ErrCrashed)
	assert.Contains(t, err.Error(), "the dependency api")
	assert.Equal(t, proc.Crashed, f.state("api/web"))
	assert.Empty(t, f.state("web"), "the environment's own wait for its dependencies")
}

// fakePnpm answers as metro would: /status on the port given, noting the folder of its transform
// cache and whether it tells anything home.
const fakePnpm = `#!/bin/sh
port=""
while [ $# -gt 0 ]; do [ "$1" = "--port" ] && port="$2"; shift; done
printf '%s\n' "$TMPDIR" "$EXPO_NO_TELEMETRY" > "$NOTE"
mkdir -p "$TMPDIR/www" && printf 'packager-status:running' > "$TMPDIR/www/status"
cd "$TMPDIR/www" && ` + serveVariable + `="127.0.0.1:$port" exec "$SERVER"
`

func TestAnAppReachesTheProcessesOfItsDependenciesAndItsMetro(t *testing.T) {
	t.Parallel()
	f, _ := withDependency(t)
	bin, note := t.TempDir(), filepath.Join(t.TempDir(), "note")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "pnpm"), []byte(fakePnpm), 0o700)) //nolint:gosec // a script the test runs
	env := f.runner.Environ.(userEnv)
	f.runner.Environ = append(userEnv{"PATH=" + bin + ":/usr/bin:/bin", "NOTE=" + note}, env[1:]...)
	f.file.Metro = &colonyfile.Metro{Framework: "expo", CPU: 1, Memory: gb}
	f.file.Ports = append(f.file.Ports, colonyfile.MetroProcess)
	f.env.Ports[colonyfile.MetroProcess] = freePort(t)

	require.NoError(t, f.sup.StartForApp(t.Context(), f.env, f.file))
	var names []string
	for _, st := range f.sup.Ps("task_1") {
		names = append(names, st.Name)
		assert.Equal(t, proc.Ready, st.State, st.Name)
	}
	assert.Equal(t, []string{"api/jobs", "api/web", "metro"}, names)
	data, err := os.ReadFile(note) //nolint:gosec // the note of the fake
	require.NoError(t, err)
	cache := filepath.Join(f.paths.Repos(), "acme", "app", "cache", "metro")
	assert.Equal(t, cache+"\n1\n", string(data), "its transform cache is the repository's, shared by its environments")

	without := parse(t, apiFile)
	require.NoError(t, f.sup.StartForApp(t.Context(), f.env, without), "no metro, no dependency: nothing to start")
	f.envs.err = errors.New("INVALID_DEPENDENCY: task_1 holds no worktree of acme/api")
	require.ErrorContains(t, f.sup.StartForApp(t.Context(), f.env, f.file), "INVALID_DEPENDENCY")
}
