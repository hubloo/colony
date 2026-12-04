package env_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/git"
	"github.com/hubloo/colony/internal/git/gitcli"
)

// apiFile is the colony.yaml of an API another repository of its workspace runs.
const apiFile = `version: 1
ports: [http, admin]
processes:
  web: { run: pnpm start, port: http, ready: /health, cpu: 1, memory: 1g }
commands:
  lint: { run: pnpm lint, cpu: 1, memory: 1g }
  check: [lint]
`

// appFile is the colony.yaml of an app that runs the API.
const appFile = `version: 1
ports: [http]
depends:
  api: { processes: [web] }
env:
  API_URL: ${deps.api.url}
commands:
  lint: { run: pnpm lint, cpu: 1, memory: 1g }
  check: [lint]
`

var (
	app = env.Repo{Owner: "acme", Name: "app"}
	api = env.Repo{Owner: "acme", Name: "api"}
)

// originOf makes a repository whose colony.yaml is file, or none when file is empty.
func originOf(t *testing.T, file string) string {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "--quiet", "--initial-branch", "main")
	writeFile(t, filepath.Join(dir, "README.md"), "a repository\n")
	if file != "" {
		writeFile(t, filepath.Join(dir, "colony.yaml"), file)
	}
	commit(t, dir, "first")
	return dir
}

// withDependency is a manager of a root holding acme/app and the acme/api it depends on, in
// workspace apiWorkspace, the origin of acme/api returned with it.
func withDependency(t *testing.T, g git.Git, apiFile, apiWorkspace string) (*env.Manager, string) {
	t.Helper()
	m := manager(t, g)
	require.NoError(t, m.AddRepo(t.Context(), app, originOf(t, appFile), ""))
	src := originOf(t, apiFile)
	require.NoError(t, m.AddRepo(t.Context(), api, src, apiWorkspace))
	return m, src
}

func TestAnEnvironmentHoldsAWorktreeOfEachRepositoryItDependsOn(t *testing.T) {
	t.Parallel()
	m, src := withDependency(t, gitcli.New(), apiFile, "")
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: app})
	require.NoError(t, err)

	apiPaths := pathsOf(t, m.Paths, api)
	require.Len(t, rec.Checkouts, 2)
	dep := rec.Checkouts[1]
	assert.Equal(t, env.Checkout{Repo: "acme/api", Path: must(apiPaths.Env("task_1")), Start: gitIn(t, src, "rev-parse", "HEAD"), ReadOnly: true}, dep,
		"read only, on the head of its default branch")
	assert.Equal(t, gitIn(t, src, "rev-parse", "HEAD"), gitIn(t, dep.Path, "rev-parse", "HEAD"))
	_, err = gitcli.Run(t.Context(), dep.Path, nil, "symbolic-ref", "--quiet", "HEAD")
	require.Error(t, err, "detached: no branch of its own")
	assert.FileExists(t, filepath.Join(dep.Path, "colony.yaml"))
	assert.Contains(t, gitIn(t, apiPaths.Git(), "worktree", "list", "--porcelain"), "locked colony env task_1")
	assert.Equal(t, map[string]int{
		"http":     env.FirstPort,
		"api.http": env.FirstPort + 1, "api.admin": env.FirstPort + 2,
	}, rec.Ports, "its ports, then those of the dependency, in its block")

	seen, err := env.Dependency(rec, rec.RepoOwner(), "api")
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"http": env.FirstPort + 1, "admin": env.FirstPort + 2}, seen.Ports)

	found, err := m.Find(filepath.Join(dep.Path, "src"))
	require.NoError(t, err)
	assert.Equal(t, "task_1", found.Name)

	writeFile(t, filepath.Join(dep.Path, "scratch.txt"), "a change an agent made\n")
	require.NoError(t, m.Remove(t.Context(), "task_1", false), "the work of a dependency is never the environment's")
	assert.NoDirExists(t, dep.Path)
	assert.NotContains(t, gitIn(t, apiPaths.Git(), "worktree", "list"), "task_1")
	assert.Empty(t, gitIn(t, apiPaths.Git(), "for-each-ref", "refs/heads"), "no branch made in the dependency")
}

func TestTheWorktreeOfADependencyIsRecordedBeforeItIsMade(t *testing.T) {
	t.Parallel()
	r := &recorder{}
	m, _ := withDependency(t, r.git(), apiFile, "")
	dir := must(pathsOf(t, m.Paths, api).Env("task_1"))
	var recorded []env.Checkout
	r.before = func(line string) {
		if strings.HasPrefix(line, "worktree add") && strings.Contains(line, dir) {
			rec, err := m.Registry.Load("task_1")
			if err == nil {
				recorded = rec.Checkouts
			}
			lockFree(t, m.Registry)
		}
	}
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: app})
	require.NoError(t, err)
	require.Len(t, recorded, 2, "the cleanup knows its folder before it exists")
	assert.Equal(t, dir, recorded[1].Path)
}

func TestNewRefusesADependencyItCannotRun(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		apiFile, workspace string
		err                error
		says               string
	}{
		"another workspace":         {apiFile, "other", env.ErrDependency, "a dependency shares the services of its workspace"},
		"no such process":           {strings.Replace(apiFile, "web:", "jobs:", 1), "", env.ErrDependency, "declares no process web"},
		"too many ports":            {strings.Replace(apiFile, "[http, admin]", "[http, admin, a, b, c, d, e, f, g, h]", 1), "", env.ErrNoPorts, "more than 10 ports"},
		"a key of a later version":  {apiFile + "builds:\n  b: { run: x, inputs: [x], output: o, cpu: 1, memory: 1g }\n", "", env.ErrNotYetSupported, "the dependency acme/api"},
		"a colony.yaml that breaks": {"version: 1\nbogus: true\n", "", nil, `unknown field "bogus"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, _ := withDependency(t, gitcli.New(), c.apiFile, c.workspace)
			_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: app})
			if c.err != nil {
				require.ErrorIs(t, err, c.err)
			}
			require.ErrorContains(t, err, c.says)
			_, err = m.Registry.Load("task_1")
			require.ErrorIs(t, err, env.ErrEnvNotFound, "nothing left of it")
			assert.NoDirExists(t, must(pathsOf(t, m.Paths, app).Env("task_1")))
			assert.NoDirExists(t, must(pathsOf(t, m.Paths, api).Env("task_1")))
		})
	}
}

func TestNewRefusesADependencyTheMacDoesNotHold(t *testing.T) {
	t.Parallel()
	m := manager(t, gitcli.New())
	require.NoError(t, m.AddRepo(t.Context(), app, originOf(t, appFile), ""))
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: app})
	require.ErrorIs(t, err, env.ErrDependency)
	assert.Contains(t, err.Error(), "colony repo add acme/api")
	_, err = m.Registry.Load("task_1")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
}

func TestNewRefusesADependencyWithoutAColonyFile(t *testing.T) {
	t.Parallel()
	m := manager(t, gitcli.New())
	require.NoError(t, m.AddRepo(t.Context(), app, originOf(t, appFile), ""))
	require.NoError(t, m.AddRepo(t.Context(), api, originOf(t, ""), ""))
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: app})
	require.ErrorIs(t, err, colonyfile.ErrNoFile)
	assert.Contains(t, err.Error(), "the dependency acme/api")
	assert.NoDirExists(t, must(pathsOf(t, m.Paths, app).Env("task_1")))
}

func TestARepositoryNeverDependsOnItself(t *testing.T) {
	t.Parallel()
	m := manager(t, gitcli.New())
	require.NoError(t, m.AddRepo(t.Context(), api, originOf(t, apiFile+"depends:\n  api: { processes: [web] }\n"), ""))
	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: api})
	require.ErrorIs(t, err, env.ErrDependency)
	assert.Contains(t, err.Error(), "depends on itself")
	_, err = m.Registry.Load("task_1")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
}

func TestNewUndoesTheWorktreesOfTheDependenciesWhenItFails(t *testing.T) {
	t.Parallel()
	installed := apiFile + "install:\n  run: pnpm install\n  when: [pnpm-lock.yaml]\n  clone: [node_modules]\n"
	m := manager(t, gitcli.New())
	require.NoError(t, m.AddRepo(t.Context(), app, originOf(t, appFile), ""))
	src := originOf(t, installed)
	writeFile(t, filepath.Join(src, "pnpm-lock.yaml"), "lock: 1\n")
	commit(t, src, "lock")
	require.NoError(t, m.AddRepo(t.Context(), api, src, ""))
	base := pathsOf(t, m.Paths, api).Base()
	writeFile(t, filepath.Join(base, "pnpm-lock.yaml"), "lock: 1\n")
	writeFile(t, filepath.Join(base, "node_modules", "x"), "x")
	m.Cloner = cloneFunc(func(context.Context, string, string) error { return errors.New("disk full") })

	_, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: app})
	require.ErrorContains(t, err, "disk full")
	assert.Contains(t, err.Error(), "the dependency acme/api")
	_, err = m.Registry.Load("task_1")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
	assert.NoDirExists(t, must(pathsOf(t, m.Paths, app).Env("task_1")))
	assert.NoDirExists(t, must(pathsOf(t, m.Paths, api).Env("task_1")), "the worktree of the dependency it made")
	assert.NotContains(t, gitIn(t, pathsOf(t, m.Paths, api).Git(), "worktree", "list"), "task_1")
	entries, err := os.ReadDir(env.Trash(m.Paths))
	require.NoError(t, err)
	assert.Empty(t, entries)

	m.Cloner = cloneFunc(func(context.Context, string, string) error { return nil })
	_, err = m.New(t.Context(), env.Request{Name: "task_1", Repo: app})
	require.NoError(t, err, "made again under its name")
}

// processes records what removing an environment stops, how many stops of its runs came first, and
// when the environment may start processes again: whether its worktree was still there then.
type processes struct {
	runs     *runs
	worktree string
	stopped  []string
	before   int
	lifted   []bool
}

func (p *processes) Release(env string) func() {
	p.stopped = append(p.stopped, env)
	p.runs.mu.Lock()
	p.before = len(p.runs.stopped)
	p.runs.mu.Unlock()
	return func() {
		_, err := os.Stat(p.worktree)
		p.lifted = append(p.lifted, err == nil)
	}
}

func TestRemovingAnEnvironmentStopsItsProcessesAfterItsRuns(t *testing.T) {
	t.Parallel()
	m, _ := withDependency(t, gitcli.New(), apiFile, "")
	r := &runs{}
	p := &processes{runs: r}
	m.Runs, m.Processes = r, p
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: app})
	require.NoError(t, err)
	p.worktree = rec.Checkouts[0].Path
	writeFile(t, filepath.Join(rec.Checkouts[0].Path, "work.txt"), "work\n")
	require.ErrorIs(t, m.Remove(t.Context(), "task_1", false), env.ErrUncommitted)
	assert.Equal(t, []string{"task_1"}, p.stopped, "stopped as its runs are, before its work is looked at")
	assert.Equal(t, 1, p.before, "after its runs: none starts one again")
	assert.Equal(t, []bool{true}, p.lifted, "kept: its processes may start again once it is")

	require.NoError(t, m.Remove(t.Context(), "task_1", true))
	assert.Equal(t, []string{"task_1", "task_1"}, p.stopped, "every process of it, those of its dependencies too")
	assert.Equal(t, 2, p.before)
	assert.Equal(t, []string{"task_1", "task_1"}, r.stopped)
	assert.Equal(t, []bool{true, false}, p.lifted, "none starts until its worktree is gone")
}

// An agent may commit in the worktree of a dependency, which nothing keeps it from on a Mac whose
// agents are trusted: removing the environment keeps it while origin lacks those commits.
func TestACommitInTheWorktreeOfADependencyKeepsTheEnvironment(t *testing.T) {
	t.Parallel()
	m, _ := withDependency(t, gitcli.New(), apiFile, "")
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: app})
	require.NoError(t, err)
	dep := rec.Checkouts[1].Path
	writeFile(t, filepath.Join(dep, "served"), "what a process of the dependency wrote\n")
	require.NoError(t, m.Remove(t.Context(), "task_1", false), "the changes of a dependency are its processes'")

	rec, err = m.New(t.Context(), env.Request{Name: "task_1", Repo: app})
	require.NoError(t, err)
	dep = rec.Checkouts[1].Path
	writeFile(t, filepath.Join(dep, "fix.txt"), "a fix\n")
	commit(t, dep, "a fix of the api")
	err = m.Remove(t.Context(), "task_1", false)
	require.ErrorIs(t, err, env.ErrUnpushed)
	assert.Contains(t, err.Error(), dep)
	assert.DirExists(t, dep)
	again, err := m.Registry.Load("task_1")
	require.NoError(t, err)
	assert.Equal(t, env.StateReady, again.State, "ready again")

	require.NoError(t, m.Remove(t.Context(), "task_1", true), "--discard removes it all the same")
	assert.NoDirExists(t, dep)
}
