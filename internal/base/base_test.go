package base_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/base"
	copycloner "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/confinement/none"
	dbmocks "github.com/hubloo/colony/internal/database/mocks"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/fetcher"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/gittest"
	"github.com/hubloo/colony/internal/git/user"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/strays"
	"github.com/hubloo/colony/internal/toolchain/userpath"
	worktreegit "github.com/hubloo/colony/internal/worktree/gitcli"
)

// repo is the repository of the root of a fixture.
var repo = env.Repo{Owner: "acme", Name: "api"}

// userEnv is the environment of a user, the same at every call.
type userEnv []string

func (u userEnv) Environ(context.Context) []string { return u }

// fixture is a root holding repo, the run engine of its commands, and its keeper of base/.
type fixture struct {
	Paths  machine.Paths
	Envs   *env.Manager
	Runner *run.Runner
	Base   *base.Keeper
	Origin string
}

// newFixture makes a root holding repo, whose origin holds files on its default branch main.
func newFixture(t *testing.T, contents map[string]string) *fixture {
	t.Helper()
	paths := machine.Paths{Root: t.TempDir()}
	src := originOf(t, contents)
	envs := env.NewManager(paths, files.NewRegistry(paths.Registry()), gitcli.New(), copycloner.New(), user.NewIdentity(), user.NewCredentials())
	require.NoError(t, envs.AddRepo(t.Context(), repo, src, ""))
	runner := &run.Runner{
		Queue: queue.New(queue.Budget{CPU: 4, Memory: 8 << 30}, time.Now), Paths: paths,
		Environ: userEnv{"PATH=/usr/bin:/bin", "LC_ALL=C"}, Toolchains: userpath.New(), Confinement: none.New(),
		Files: worktreegit.New(), Strays: strays.NewMarks(paths.Root),
	}
	k := base.New(envs, runner, zerolog.Nop())
	t.Cleanup(func() { _ = k.Close(context.Background()) })
	return &fixture{Paths: paths, Envs: envs, Runner: runner, Base: k, Origin: src}
}

// originOf makes a repository holding contents on main.
func originOf(t *testing.T, contents map[string]string) string {
	t.Helper()
	src := t.TempDir()
	gittest.Exec(t, src, "init", "--quiet", "--initial-branch", "main")
	for name, content := range contents {
		gittest.Write(t, filepath.Join(src, name), content)
	}
	gittest.Exec(t, src, "add", "-A")
	gittest.Commit(t, src, "first")
	return src
}

const installFile = `version: 1
install:
  run: "echo $COLONY_ENV >> ../installs; mkdir -p deps; cat lock.txt > deps/version; exit $(cat fail 2>/dev/null || echo 0)"
  when: [lock.txt]
  clone: [deps]
commands:
  test: { run: "true", cpu: 1, memory: 1g }
  check: [test]
`

// push commits files in the origin of s, on its default branch.
func push(t *testing.T, s *fixture, files map[string]string) {
	t.Helper()
	for name, content := range files {
		gittest.Write(t, filepath.Join(s.Origin, name), content)
	}
	gittest.Exec(t, s.Origin, "add", "-A")
	gittest.Commit(t, s.Origin, "next")
}

func installs(t *testing.T, s *fixture) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.Paths.Root, "repos", "acme", "api", "envs", "installs"))
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(t, err)
	n := 0
	for _, b := range data {
		if b == '\n' {
			n++
		}
	}
	return n
}

func version(t *testing.T, s *fixture) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.Paths.Root, "repos", "acme", "api", "base", "deps", "version"))
	require.NoError(t, err)
	return string(data)
}

func TestBaseFollowsTheDefaultBranchAndClonesItsInstall(t *testing.T) {
	t.Parallel()
	s := newFixture(t, map[string]string{"colony.yaml": installFile, "lock.txt": "1\n"})
	ctx := t.Context()

	moved, err := s.Base.Update(ctx, repo)
	require.NoError(t, err)
	assert.True(t, moved)
	assert.Equal(t, "1\n", version(t, s))
	assert.Equal(t, 1, installs(t, s))

	moved, err = s.Base.Update(ctx, repo)
	require.NoError(t, err)
	assert.False(t, moved, "already on the last commit")

	push(t, s, map[string]string{"README.md": "readme\n"})
	s.Base.Refresh(ctx, repo)
	assert.Equal(t, 1, installs(t, s), "the same install files: cloned from the base/ before")
	assert.Equal(t, "1\n", version(t, s))

	push(t, s, map[string]string{"lock.txt": "2\n"})
	s.Base.Refresh(ctx, repo)
	assert.Equal(t, 2, installs(t, s), "other install files: installed")
	assert.Equal(t, "2\n", version(t, s))
}

func TestTheBaseOfASharedRootFollowsWhatItsAccountsFetched(t *testing.T) {
	t.Parallel()
	s := newFixture(t, map[string]string{"colony.yaml": installFile, "lock.txt": "1\n"})
	s.Envs.Fetch = fetcher.New().Fetch
	ctx := t.Context()
	s.Base.Refresh(ctx, repo)
	assert.Equal(t, "1\n", version(t, s), "made from what the add fetched")

	push(t, s, map[string]string{"lock.txt": "2\n"})
	s.Base.Refresh(ctx, repo)
	assert.Equal(t, "1\n", version(t, s), "nothing is fetched on its own")

	require.NoError(t, gitcli.New().Fetch(ctx, filepath.Join(s.Paths.Root, "repos", "acme", "api", "git"), nil))
	s.Base.Refresh(ctx, repo)
	assert.Equal(t, "2\n", version(t, s))
}

func TestABrokenInstallKeepsBase(t *testing.T) {
	t.Parallel()
	s := newFixture(t, map[string]string{"colony.yaml": installFile, "lock.txt": "1\n"})
	ctx := t.Context()
	_, err := s.Base.Update(ctx, repo)
	require.NoError(t, err)
	before, err := s.Envs.ActiveBase(repo)
	require.NoError(t, err)

	push(t, s, map[string]string{"lock.txt": "2\n", "fail": "3\n"})
	require.NoError(t, s.Envs.Sync(ctx, repo))
	moved, err := s.Base.Update(ctx, repo)

	require.ErrorIs(t, err, base.ErrInstall)
	assert.False(t, moved)
	after, err := s.Envs.ActiveBase(repo)
	require.NoError(t, err)
	assert.Equal(t, before, after, "base/ stays where it was")
	assert.Equal(t, "1\n", version(t, s))
}

func TestBaseWithoutFileOrWithABrokenOne(t *testing.T) {
	t.Parallel()
	s := newFixture(t, map[string]string{"README.md": "no colony.yaml\n"})
	ctx := t.Context()

	moved, err := s.Base.Update(ctx, repo)
	require.NoError(t, err)
	assert.True(t, moved, "a repository without colony.yaml has a base/ all the same")

	push(t, s, map[string]string{"colony.yaml": "version: [\n"})
	require.NoError(t, s.Envs.Sync(ctx, repo))
	_, err = s.Base.Update(ctx, repo)
	require.ErrorContains(t, err, "stays where it was")
}

func TestKeepRefreshesEveryRepositoryUntilStopped(t *testing.T) {
	t.Parallel()
	s := newFixture(t, map[string]string{"colony.yaml": installFile, "lock.txt": "1\n"})
	k := base.New(s.Envs, s.Runner, zerolog.Nop())
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)
		k.Keep(ctx, time.Hour)
	}()
	require.Eventually(t, func() bool {
		active, err := s.Envs.ActiveBase(repo)
		return err == nil && active != ""
	}, 30*time.Second, 10*time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(30 * time.Second):
		require.Fail(t, "Keep did not stop")
	}
}

func TestMovedMovesBaseInTheBackground(t *testing.T) {
	t.Parallel()
	s := newFixture(t, map[string]string{"colony.yaml": installFile, "lock.txt": "1\n"})
	k := base.New(s.Envs, s.Runner, zerolog.Nop())

	k.Moved(repo)

	require.Eventually(t, func() bool {
		active, err := s.Envs.ActiveBase(repo)
		return err == nil && active != ""
	}, 30*time.Second, 10*time.Millisecond)
	require.NoError(t, k.Close(t.Context()))
}

func TestAFetchThatFailsKeepsBase(t *testing.T) {
	t.Parallel()
	s := newFixture(t, map[string]string{"colony.yaml": installFile, "lock.txt": "1\n"})
	unknown := env.Repo{Owner: "acme", Name: "unknown"}

	s.Base.Refresh(t.Context(), unknown)

	active, err := s.Envs.ActiveBase(unknown)
	require.NoError(t, err)
	assert.Empty(t, active)
}

func TestCloseGivesUpOnAPassThatGoesOn(t *testing.T) {
	t.Parallel()
	s := newFixture(t, map[string]string{"colony.yaml": installFile, "lock.txt": "1\n"})
	k := base.New(s.Envs, s.Runner, zerolog.Nop())
	unlock, err := s.Envs.LockBase(repo)
	require.NoError(t, err)
	k.Moved(repo)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.ErrorIs(t, k.Close(ctx), context.Canceled)

	// The pass goes on once it has the lock: it ends before its root is removed.
	unlock()
	require.NoError(t, k.Close(t.Context()))
}

func TestTheBuildsAreToldEachPassOfBase(t *testing.T) {
	t.Parallel()
	s := newFixture(t, map[string]string{"colony.yaml": installFile, "lock.txt": "1\n"})
	k := base.New(s.Envs, s.Runner, zerolog.Nop())
	told := make(chan env.Repo, 4)
	k.Prebuild = func(repo env.Repo) { told <- repo }

	k.Refresh(t.Context(), repo)
	k.Refresh(t.Context(), repo)
	k.Refresh(t.Context(), env.Repo{Owner: "acme", Name: "unknown"})

	require.Len(t, told, 2, "told after each pass, moved or not; never after one that failed")
	assert.Equal(t, repo, <-told)
}

func TestARepositoryWaitingForItsBaseHoldsNoOther(t *testing.T) {
	t.Parallel()
	s := newFixture(t, map[string]string{"colony.yaml": installFile, "lock.txt": "1\n"})
	web := env.Repo{Owner: "acme", Name: "web"}
	require.NoError(t, s.Envs.AddRepo(t.Context(), web, originOf(t, map[string]string{"README.md": "web\n"}), ""))
	unlock, err := s.Envs.LockBase(repo)
	require.NoError(t, err)
	k := base.New(s.Envs, s.Runner, zerolog.Nop())
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		unlock()
		<-done
	})

	go func() {
		defer close(done)
		k.Keep(ctx, time.Hour)
	}()

	require.Eventually(t, func() bool {
		active, err := s.Envs.ActiveBase(web)
		return err == nil && active != ""
	}, 30*time.Second, 10*time.Millisecond, "acme/web moves while acme/api waits")
	active, err := s.Envs.ActiveBase(repo)
	require.NoError(t, err)
	assert.Empty(t, active, "acme/api still waits for its pass")
}

func TestTheTemplatesOfTheDatabasesAreBuiltAfterEachPassOfBase(t *testing.T) {
	t.Parallel()
	s := newFixture(t, map[string]string{"colony.yaml": installFile, "lock.txt": "1\n"})
	var logs strings.Builder
	k := base.New(s.Envs, s.Runner, zerolog.New(&logs))
	dbs := dbmocks.NewDatabase(t)
	k.Databases = dbs
	built := 0
	dbs.EXPECT().BuildTemplates(mock.Anything, "acme/api", "default", mock.Anything).
		RunAndReturn(func(_ context.Context, _, _, dir string) error {
			active, err := s.Envs.ActiveBase(repo)
			require.NoError(t, err)
			active, err = filepath.EvalSymlinks(active)
			require.NoError(t, err)
			assert.Equal(t, active, dir, "on base/ once installed")
			if built++; built == 3 {
				return errors.New("the seed wrote no account")
			}
			return nil
		}).Times(3)

	k.Refresh(t.Context(), repo)
	k.Refresh(t.Context(), repo)
	k.Refresh(t.Context(), env.Repo{Owner: "acme", Name: "unknown"})
	require.Equal(t, 2, built, "after each pass, moved or not; never after one that failed")
	assert.NotContains(t, logs.String(), "templates")

	k.Refresh(t.Context(), repo)
	assert.Contains(t, logs.String(), "the templates of the databases not built on base/: the previous ones kept")
	assert.Contains(t, logs.String(), "the seed wrote no account")
}

func TestAServiceWithoutServicesBuildsNoTemplate(t *testing.T) {
	t.Parallel()
	s := newFixture(t, map[string]string{"colony.yaml": installFile, "lock.txt": "1\n"})
	var logs strings.Builder
	k := base.New(s.Envs, s.Runner, zerolog.New(&logs))

	k.Refresh(t.Context(), repo)

	assert.NotContains(t, logs.String(), "templates")
}
