package prebuild_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx/fxtest"

	copycloner "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/confinement/none"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/env/files"
	gitcli "github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/gittest"
	"github.com/hubloo/colony/internal/git/user"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/prebuild"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/toolchain"
	worktreegit "github.com/hubloo/colony/internal/worktree/gitcli"
)

var repo = env.Repo{Owner: "acme", Name: "api"}

// wait bounds every wait of these tests: a busy Mac never reaches it.
const wait = 30 * time.Second

type userEnv []string

func (u userEnv) Environ(context.Context) []string { return u }

// toolchains finds every toolchain pinned, as the user has it.
type toolchains struct{}

func (toolchains) Find(_ context.Context, _ string, _ map[string]string, environ []string) (toolchain.Found, error) {
	return toolchain.Found{Environ: environ, Versions: map[string]string{}}, nil
}

// strays finds nothing a run left: the builds of these tests leave nothing.
type strays struct{}

func (strays) Marker() string  { return "COLONY_RUN=prebuild-test" }
func (strays) Kill(string) int { return 0 }

type fixture struct {
	manager *env.Manager
	runner  *run.Runner
	origin  string
	paths   machine.Paths
	built   chan env.Repo
	builds  *prebuild.Prebuilds
}

// newFixture is a Mac holding a repository whose colony.yaml is file, base/ on its first commit.
func newFixture(t *testing.T, file string) *fixture {
	t.Helper()
	paths := machine.Paths{Root: t.TempDir()}
	f := &fixture{
		manager: env.NewManager(paths, files.NewRegistry(paths.Registry()), gitcli.New(), copycloner.New(), user.NewIdentity(), user.NewCredentials()),
		runner: &run.Runner{
			Queue:       queue.New(queue.Budget{CPU: 8, Memory: 16 << 30}, time.Now),
			Paths:       paths,
			Environ:     userEnv{"PATH=/usr/bin:/bin", "LC_ALL=C"},
			Toolchains:  toolchains{},
			Confinement: none.New(),
			Files:       worktreegit.New(),
			Strays:      strays{},
			Cloner:      copycloner.New(),
		},
		origin: t.TempDir(),
		paths:  paths,
		built:  make(chan env.Repo, 16),
	}
	f.builds = prebuild.NewPrebuilds(f.runner, f.manager, zerolog.Nop(), func(r env.Repo) { f.built <- r })
	t.Cleanup(func() { require.NoError(t, f.builds.Stop(context.Background())) })
	gittest.Exec(t, f.origin, "init", "--quiet", "--initial-branch", "main")
	gittest.Write(t, filepath.Join(f.origin, "colony.yaml"), file)
	gittest.Write(t, filepath.Join(f.origin, "lock"), "lock: 1\n")
	gittest.Write(t, filepath.Join(f.origin, ".gitignore"), "bin\n")
	f.commit(t, "first")
	require.NoError(t, f.manager.AddRepo(t.Context(), repo, f.origin, ""))
	f.move(t)
	return f
}

func (f *fixture) repo(t *testing.T) machine.RepoPaths {
	t.Helper()
	paths, err := f.paths.Repo(repo.Owner, repo.Name)
	require.NoError(t, err)
	return paths
}

func otherBase(t *testing.T, root machine.Paths, other env.Repo) string {
	t.Helper()
	paths, err := root.Repo(other.Owner, other.Name)
	require.NoError(t, err)
	return paths.Base()
}

func (f *fixture) commit(t *testing.T, message string) {
	t.Helper()
	gittest.Exec(t, f.origin, "add", "-A")
	gittest.Commit(t, f.origin, message)
}

// move fetches the origin and moves base/ to its last commit, as the service does, returning the
// buffer base/ links to.
func (f *fixture) move(t *testing.T) string {
	t.Helper()
	require.NoError(t, f.manager.Sync(t.Context(), repo))
	dir, _, err := f.manager.PrepareBase(t.Context(), repo)
	require.NoError(t, err)
	require.NoError(t, f.manager.SwapBase(repo, dir))
	return dir
}

// ended waits for a pass of the repository to end.
func (f *fixture) ended(t *testing.T) {
	t.Helper()
	select {
	case r := <-f.built:
		assert.Equal(t, repo, r)
	case <-time.After(wait):
		t.Fatal("base/ built nothing")
	}
}

func (f *fixture) kept(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.repo(t).Builds(), "server"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	var keys []string
	for _, e := range entries {
		keys = append(keys, e.Name())
	}
	return keys
}

const withTarget = `version: 1
builds:
  server: { run: 'echo run >> ../../runs; mkdir -p bin && cat lock > "${output}"', inputs: [lock], output: bin/server, cpu: 1, memory: 1g }
commands:
  test: { run: cat bin/server, builds: [server], cpu: 1, memory: 1g }
  check: [test]
`

func TestBaseBuildsTheTargetsTheEnvironmentsReuse(t *testing.T) {
	t.Parallel()
	f := newFixture(t, withTarget)
	require.NoError(t, f.builds.Start(repo))
	f.ended(t)
	assert.Len(t, f.kept(t), 1)

	rec, err := f.manager.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	file, err := f.manager.MainFile(t.Context(), repo)
	require.NoError(t, err)
	var out bytes.Buffer
	results, err := f.runner.Run(t.Context(), run.Job{
		Env:  run.Environment{Name: rec.Name, Repo: repo.String(), Worktree: rec.Checkouts[0].Path},
		File: file, Name: "test", Out: &out,
	})
	require.NoError(t, err)
	require.Len(t, results, 2)
	assert.True(t, results[0].Cached)
	assert.Contains(t, out.String(), "bin/server reused, base/ built it")
	assert.Contains(t, out.String(), "lock: 1\n")

	// base/ again on the same commit: the key kept is not built again.
	require.NoError(t, f.builds.Start(repo))
	f.ended(t)
	assert.Equal(t, 1, runs(t, f), "built once")
}

func runs(t *testing.T, f *fixture) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.repo(t).Envs(), "..", "runs"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	require.NoError(t, err)
	return strings.Count(string(data), "\n")
}

// gated is a target whose build waits, once it started, until the file gate of the root of the
// repository is gone.
const gated = `version: 1
builds:
  server:
    run: 'touch ../../started; while [ -f ../../gate ]; do sleep 0.01; done; mkdir -p bin && cat lock > "${output}"'
    inputs: [lock]
    output: bin/server
    cpu: 1
    memory: 1g
commands:
  check: [server]
`

func TestAPassOfBaseHoldsItsBuffer(t *testing.T) {
	t.Parallel()
	f := newFixture(t, gated)
	root := f.repo(t).Root
	gate, started := filepath.Join(root, "gate"), filepath.Join(root, "started")
	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	a, err := f.manager.ActiveBase(repo)
	require.NoError(t, err)
	require.NoError(t, f.builds.Start(repo))
	require.Eventually(t, func() bool { _, err := os.Stat(started); return err == nil }, wait, 10*time.Millisecond)
	require.NoError(t, f.builds.Start(repo), "a pass on the same buffer is not started twice")

	// base/ moves on to the other buffer, then to a again, while the pass builds in a.
	gittest.Write(t, filepath.Join(f.origin, "lock"), "lock: 2\n")
	f.commit(t, "second")
	b := f.move(t)
	require.NotEqual(t, a, b)
	gittest.Write(t, filepath.Join(f.origin, "lock"), "lock: 3\n")
	f.commit(t, "third")
	require.NoError(t, f.manager.Sync(t.Context(), repo))
	prepared := make(chan error, 1)
	go func() {
		_, _, err := f.manager.PrepareBase(context.Background(), repo)
		prepared <- err
	}()
	select {
	case err := <-prepared:
		t.Fatalf("a was prepared while a pass built in it: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	// The pass of b stops the one of a, whose commit is gone: a is prepared once it let go of it.
	require.NoError(t, os.Remove(started))
	require.NoError(t, f.builds.Start(repo))
	select {
	case err := <-prepared:
		require.NoError(t, err)
	case <-time.After(wait):
		t.Fatal("the pass of a never let go of it")
	}
	f.ended(t)
	require.Eventually(t, func() bool { _, err := os.Stat(started); return err == nil }, wait, 10*time.Millisecond,
		"the pass of b starts once the one of a ended")
	require.NoError(t, os.Remove(gate))
	f.ended(t)
	keys := f.kept(t)
	require.Len(t, keys, 1, "only the build of b, whole")
	data, err := os.ReadFile(filepath.Join(f.repo(t).Builds(), "server", keys[0], "output"))
	require.NoError(t, err)
	assert.Equal(t, "lock: 2\n", string(data))
}

func TestAPassOfABufferBaseLeftStopsWhateverComesNext(t *testing.T) {
	t.Parallel()
	for name, next := range map[string]string{
		"a broken colony.yaml": "version: [\n",
		"problems":             "version: 1\nprocesses: { api: { run: x } }\ncommands:\n  lint: { run: 'true', cpu: 1, memory: 1g }\n  check: [lint]\n",
		"no target":            "version: 1\ncommands:\n  lint: { run: 'true', cpu: 1, memory: 1g }\n  check: [lint]\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, gated)
			root := f.repo(t).Root
			require.NoError(t, os.WriteFile(filepath.Join(root, "gate"), nil, 0o600))
			require.NoError(t, f.builds.Start(repo))
			require.Eventually(t, func() bool { _, err := os.Stat(filepath.Join(root, "started")); return err == nil }, wait, 10*time.Millisecond)

			gittest.Write(t, filepath.Join(f.origin, "colony.yaml"), next)
			f.commit(t, "next")
			f.move(t)
			_ = f.builds.Start(repo)
			f.ended(t)
			assert.Empty(t, f.kept(t), "stopped before it built")
		})
	}
}

func TestStopEndsThePasses(t *testing.T) {
	t.Parallel()
	f := newFixture(t, gated)
	root := f.repo(t).Root
	require.NoError(t, os.WriteFile(filepath.Join(root, "gate"), nil, 0o600))
	require.NoError(t, f.builds.Start(repo))
	require.Eventually(t, func() bool { _, err := os.Stat(filepath.Join(root, "started")); return err == nil }, wait, 10*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	require.NoError(t, f.builds.Stop(ctx))
	f.ended(t)
	assert.Empty(t, f.kept(t))
	require.NoError(t, f.builds.Start(repo), "a stopped service starts nothing")
	select {
	case <-f.built:
		t.Fatal("a pass started after the stop")
	default:
	}
}

func TestAStopGivesUpOnAPassThatGoesOn(t *testing.T) {
	t.Parallel()
	f := newFixture(t, gated)
	root := f.repo(t).Root
	require.NoError(t, os.WriteFile(filepath.Join(root, "gate"), nil, 0o600))
	require.NoError(t, f.builds.Start(repo))
	require.Eventually(t, func() bool { _, err := os.Stat(filepath.Join(root, "started")); return err == nil }, wait, 10*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, f.builds.Stop(ctx), context.Canceled)
}

func TestAPassWithoutTargets(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "version: 1\ncommands:\n  lint: { run: 'true', cpu: 1, memory: 1g }\n  check: [lint]\n")
	require.NoError(t, f.builds.Start(repo))
	select {
	case <-f.built:
		t.Fatal("nothing to build, no pass")
	default:
	}

	require.NoError(t, os.Remove(filepath.Join(f.origin, "colony.yaml")))
	f.commit(t, "no colony.yaml")
	f.move(t)
	require.NoError(t, f.builds.Start(repo), "base/ without colony.yaml builds nothing")

	gittest.Write(t, filepath.Join(f.origin, "colony.yaml"), "version: [\n")
	f.commit(t, "broken")
	f.move(t)
	require.ErrorIs(t, f.builds.Start(repo), colonyfile.ErrInvalidFile)

	gittest.Write(t, filepath.Join(f.origin, "colony.yaml"), strings.Replace(withTarget, `cat lock`, `echo ${env.path}`, 1))
	f.commit(t, "a build of the environment")
	f.move(t)
	err := f.builds.Start(repo)
	require.ErrorIs(t, err, colonyfile.ErrProblems, "base/ reads its colony.yaml as an environment does")
	assert.Contains(t, err.Error(), "${env.path}: the environment's own")
	select {
	case <-f.built:
		t.Fatal("a file with problems builds nothing")
	default:
	}
}

func TestAPassOfARepositoryWithoutBase(t *testing.T) {
	t.Parallel()
	f := newFixture(t, withTarget)
	other := env.Repo{Owner: "acme", Name: "web"}
	require.NoError(t, f.builds.Start(other), "no base/ yet: nothing to build")
	base := otherBase(t, f.paths, other)
	require.NoError(t, os.MkdirAll(filepath.Dir(base), 0o750))
	require.NoError(t, os.Symlink("base", base))
	require.Error(t, f.builds.Start(other), "base/ that leads nowhere")
	require.NoError(t, os.Remove(base))
	require.NoError(t, os.WriteFile(base, nil, 0o600))
	require.Error(t, f.builds.Start(other), "base/ that is no folder")
}

func TestAFailedTargetIsLogged(t *testing.T) {
	t.Parallel()
	f := newFixture(t, strings.Replace(withTarget, `cat lock > "${output}"`, `exit 3`, 1))
	var logs bytes.Buffer
	f.builds = prebuild.NewPrebuilds(f.runner, f.manager, zerolog.New(&logs), func(r env.Repo) { f.built <- r })
	t.Cleanup(func() { require.NoError(t, f.builds.Stop(context.Background())) })
	require.NoError(t, f.builds.Start(repo))
	f.ended(t)
	assert.Contains(t, logs.String(), "base/ did not build it")
	assert.Contains(t, logs.String(), `"target":"server"`)
	assert.Contains(t, logs.String(), "colony-build-server.log")
	assert.Empty(t, f.kept(t))
}

func TestTheModuleStopsThePassesWithTheService(t *testing.T) {
	t.Parallel()
	f := newFixture(t, gated)
	lc := fxtest.NewLifecycle(t)
	builds := prebuild.New(prebuild.Params{Runner: f.runner, Bases: f.manager, Log: zerolog.Nop(), Lifecycle: lc})
	root := f.repo(t).Root
	require.NoError(t, os.WriteFile(filepath.Join(root, "gate"), nil, 0o600))
	lc.RequireStart()
	require.NoError(t, builds.Start(repo))
	require.Eventually(t, func() bool { _, err := os.Stat(filepath.Join(root, "started")); return err == nil }, wait, 10*time.Millisecond)
	lc.RequireStop()
	assert.Empty(t, f.kept(t))
}
