package run_test

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/resultkey"
	"github.com/hubloo/colony/internal/results"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/vars"
	"github.com/hubloo/colony/internal/worktree"
	"github.com/hubloo/colony/internal/worktree/gitcli"
)

func runs(t *testing.T, counter string) int {
	t.Helper()
	data, err := os.ReadFile(counter) //nolint:gosec // the counter of the test
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(t, err)
	return strings.Count(string(data), "\n")
}

// kept are the successes a store keeps.
type kept struct{ dir string }

// keys lists the keys of the successes kept, by repository and command.
func (k kept) keys(t *testing.T) []string {
	t.Helper()
	var keys []string
	results, _ := filepath.Glob(filepath.Join(k.dir, "*", "*", "*", "*", "result.json"))
	for _, result := range results {
		rel, err := filepath.Rel(k.dir, filepath.Dir(result))
		require.NoError(t, err)
		keys = append(keys, rel)
	}
	return keys
}

// cachedFixture is a fixture whose worktree is a repository holding a.go, its successes kept.
func cachedFixture(t *testing.T, commands map[string]colonyfile.Command) (fixture, kept) {
	t.Helper()
	f := newFixture(t, commands)
	commit(t, f.env.Worktree, map[string]string{"a.go": "package a\n"})
	store := kept{dir: f.paths.Results()}
	f.runner.Results = &results.Store{Dir: store.dir}
	secret, err := resultkey.LoadSecret(f.paths.Colony())
	require.NoError(t, err)
	f.runner.Secret = secret
	return f, store
}

func (f fixture) ask(t *testing.T, j run.Job) (run.Result, string) {
	t.Helper()
	var out strings.Builder
	j.Out = &out
	res, err := f.runner.Run(context.Background(), j)
	require.NoError(t, err)
	require.Len(t, res, 1)
	return res[0], out.String()
}

// started runs a job in a goroutine of its own, and gives its result once it ended.
func (f fixture) started(j run.Job) <-chan run.Result {
	done := make(chan run.Result, 1)
	go func() {
		res, err := f.runner.Run(context.Background(), j)
		if err != nil || len(res) != 1 {
			done <- run.Result{Name: fmt.Sprintf("failed: %v, %d results", err, len(res))}
			return
		}
		done <- res[0]
	}()
	return done
}

func (f fixture) job(name string) run.Job {
	return run.Job{Env: f.env, File: f.file, FileData: []byte("version: 1\n"), Name: name}
}

func TestASuccessIsGivenAgainForTheSameFiles(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	off := false
	f, _ := cachedFixture(t, map[string]colonyfile.Command{
		"lint":      {Run: "echo run >> " + counter + "; echo linted", CPU: 1, Memory: gb},
		"typecheck": {Run: "echo run >> " + counter + "; exit 1", CPU: 1, Memory: gb},
		"test":      {Run: "echo run >> " + counter, CPU: 1, Memory: gb, Cache: &off},
		"build":     {Run: "echo run >> " + counter, CPU: 1, Memory: gb, Inputs: []string{"**/*.go"}},
	})

	first, out := f.ask(t, f.job("lint"))
	assert.False(t, first.Cached)
	assert.Equal(t, "linted\n", out)
	again, out := f.ask(t, f.job("lint"))
	assert.True(t, again.Cached, "the same files passed")
	assert.Contains(t, out, "the same files passed")
	assert.Contains(t, out, "linted\n", "its output given again")
	assert.Equal(t, 1, runs(t, counter))
	assert.Contains(t, read(t, again.Log), "linted", "in its log too")

	forced := f.job("lint")
	forced.NoCache = true
	res, _ := f.ask(t, forced)
	assert.False(t, res.Cached)
	assert.Equal(t, 2, runs(t, counter), "--no-cache runs it")

	require.NoError(t, os.WriteFile(filepath.Join(f.env.Worktree, "a.go"), []byte("package a\n\nvar X = 1\n"), 0o600))
	res, _ = f.ask(t, f.job("lint"))
	assert.False(t, res.Cached, "a file changed")
	assert.Equal(t, 3, runs(t, counter))

	f.ask(t, f.job("typecheck"))
	res, _ = f.ask(t, f.job("typecheck"))
	assert.False(t, res.Cached, "a failure runs again")
	assert.Equal(t, 1, res.ExitCode)
	assert.Equal(t, 5, runs(t, counter))

	f.ask(t, f.job("test"))
	f.ask(t, f.job("test"))
	assert.Equal(t, 7, runs(t, counter), "cache: false")

	f.ask(t, f.job("build"))
	require.NoError(t, os.WriteFile(filepath.Join(f.env.Worktree, "README.md"), []byte("not an input\n"), 0o600))
	res, _ = f.ask(t, f.job("build"))
	assert.True(t, res.Cached, "what changed is not one of its inputs")

	other := f.env
	other.Name = "task_2"
	other.Worktree = envOf(t, f.paths, "task_2")
	commit(t, other.Worktree, map[string]string{"a.go": "package a\n\nvar X = 1\n"})
	elsewhere := f.job("lint")
	elsewhere.Env = other
	res, _ = f.ask(t, elsewhere)
	assert.True(t, res.Cached, "another environment of the repository on the same files")

	withoutFile := f.job("lint")
	withoutFile.FileData = nil
	res, _ = f.ask(t, withoutFile)
	assert.False(t, res.Cached, "without its colony.yaml, nothing is kept")
}

func TestWhatIsNeverCached(t *testing.T) {
	t.Parallel()
	assert.True(t, colonyfile.Command{Run: "x"}.Cached())
	assert.False(t, colonyfile.Command{Run: "x", Processes: []string{"api"}}.Cached(), "it reads what runs")
	assert.False(t, colonyfile.Command{Run: "x", Devices: []string{"iphone"}}.Cached())
	assert.False(t, colonyfile.Command{Run: "x", Database: colonyfile.FreshDatabase}.Cached(), "its database comes from base/")

	counter := filepath.Join(t.TempDir(), "runs")
	f, kept := cachedFixture(t, nil)
	f.file.Install = &colonyfile.Install{Run: "echo run >> " + counter}
	f.file.Cleanup = &colonyfile.Cleanup{OnRemove: []string{"echo run >> " + counter}}
	for _, name := range []string{run.Install, run.Install, run.InstallUpdate, run.OnRemove + "0", run.OnRemove + "0"} {
		res, _ := f.ask(t, f.job(name))
		assert.False(t, res.Cached, name)
	}
	assert.Equal(t, 5, runs(t, counter), "the commands of Colony itself always run")
	assert.Empty(t, kept.keys(t))
}

func TestACommandReachingADependencyIsNeverCached(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	f, kept := cachedFixture(t, map[string]colonyfile.Command{
		"test:e2e": {Run: "echo run >> " + counter + "; echo $API_URL", CPU: 1, Memory: gb},
		"lint":     {Run: "echo run >> " + counter, Env: map[string]*string{"API_URL": nil}, CPU: 1, Memory: gb},
	})
	f.file.Env["API_URL"] = "${deps.api.url}"
	f.runner.Values = func(context.Context, run.Environment, *colonyfile.File) (vars.Values, error) {
		return vars.Values{"deps.api.url": "http://127.0.0.1:20001"}, nil
	}
	for range 2 {
		res, out := f.ask(t, f.job("test:e2e"))
		assert.False(t, res.Cached, "what the API answers is no file of the worktree")
		assert.Contains(t, out, "http://127.0.0.1:20001")
	}
	f.ask(t, f.job("lint"))
	res, _ := f.ask(t, f.job("lint"))
	assert.True(t, res.Cached, "a command that takes the dependency off its variables is cached")
	assert.Equal(t, 3, runs(t, counter))
	assert.Len(t, kept.keys(t), 1)
}

func TestAResultOfTheChangedFilesIsKeptForThoseOnly(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	f, _ := cachedFixture(t, map[string]colonyfile.Command{
		"lint": {Run: "echo run >> " + counter + "; echo ${changed.files}", CPU: 1, Memory: gb},
	})
	changed := []string{"a.go"}
	f.runner.Changed = func(context.Context, run.Environment) ([]string, error) { return changed, nil }
	res, _ := f.ask(t, f.job("lint"))
	assert.False(t, res.Cached)
	res, _ = f.ask(t, f.job("lint"))
	assert.True(t, res.Cached)
	changed = []string{"a.go", "b.go"}
	res, _ = f.ask(t, f.job("lint"))
	assert.False(t, res.Cached, "the same files, another set of them changed since the base")
	assert.Equal(t, 2, runs(t, counter))
}

func TestTheToolchainsFoundArePartOfTheKey(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	f, _ := cachedFixture(t, map[string]colonyfile.Command{"lint": {Run: "echo run >> " + counter, CPU: 1, Memory: gb}})
	f.file.Toolchain = map[string]string{"go": "1.27.1"}
	f.toolchains.versions = map[string]string{"go": "1.27.1"}
	f.ask(t, f.job("lint"))
	res, _ := f.ask(t, f.job("lint"))
	assert.True(t, res.Cached)

	f.file.Toolchain = map[string]string{"go": "1.27.2"}
	f.toolchains.versions = map[string]string{"go": "1.27.2"}
	res, _ = f.ask(t, f.job("lint"))
	assert.False(t, res.Cached, "another version found, with the same colony.yaml: never the success of another toolchain")
	assert.Equal(t, 2, runs(t, counter))
}

func TestTheVariablesPassedArePartOfTheKeyAsFingerprintsOnly(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	f, kept := cachedFixture(t, map[string]colonyfile.Command{"test": {Run: "echo run >> " + counter + "; echo tested", CPU: 1, Memory: gb}})
	f.file.Pass = []string{"PAYMENTS_TEST_KEY"}
	job := func(value string) run.Job {
		j := f.job("test")
		j.Passed = run.Passed{"PAYMENTS_TEST_KEY": value, "UNRELATED": "anything"}
		return j
	}
	f.ask(t, job("fake-key-first"))
	res, _ := f.ask(t, job("fake-key-first"))
	assert.True(t, res.Cached, "the same value")
	other := job("fake-key-first")
	other.Passed["UNRELATED"] = "else"
	res, _ = f.ask(t, other)
	assert.True(t, res.Cached, "a variable the command does not pass is no part of it")
	res, _ = f.ask(t, job("fake-key-second"))
	assert.False(t, res.Cached, "another value")
	res, _ = f.ask(t, f.job("test"))
	assert.False(t, res.Cached, "none given")
	assert.Equal(t, 3, runs(t, counter))
	for _, key := range kept.keys(t) {
		assert.NotContains(t, key, "fake-key")
	}
	require.NoError(t, filepath.WalkDir(f.paths.Root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		assert.NotContains(t, read(t, path), "fake-key", "never written: %s", path)
		return nil
	}))

	f.runner.Secret = resultkey.Secret{}
	f.ask(t, job("fake-key-first"))
	res, _ = f.ask(t, job("fake-key-first"))
	assert.False(t, res.Cached, "without a secret to fingerprint them, nothing is kept")
}

// The key is the one of the files the command runs on: computed once it has its place, not when
// it was asked, and checked again once it ended.
func TestTheKeyIsTheOneOfTheFilesTheCommandRunsOn(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	f, kept := cachedFixture(t, map[string]colonyfile.Command{"lint": {Run: "echo run >> " + counter + "; cat a.go", CPU: 8, Memory: gb}})
	hold, err := f.runner.Queue.Acquire(context.Background(), queue.Run{Env: "other", Name: "x", CPU: 8, Memory: gb})
	require.NoError(t, err)
	done := f.started(f.job("lint"))
	require.Eventually(t, func() bool { return len(f.runner.Queue.Snapshot().Waiting) == 1 }, 30*time.Second, 10*time.Millisecond)
	require.NoError(t, os.WriteFile(filepath.Join(f.env.Worktree, "a.go"), []byte("package a\n\nvar X = 1\n"), 0o600))
	hold.Release()
	first := <-done
	require.Equal(t, "lint", first.Name)
	assert.False(t, first.Cached)
	res, out := f.ask(t, f.job("lint"))
	assert.True(t, res.Cached, "kept for the files it ran on, changed while it waited")
	assert.Contains(t, out, "var X = 1")

	require.NoError(t, os.WriteFile(filepath.Join(f.env.Worktree, "a.go"), []byte("package a\n"), 0o600))
	res, _ = f.ask(t, f.job("lint"))
	assert.False(t, res.Cached, "never kept for the files it was asked on, which it did not run on")
	assert.Equal(t, 2, runs(t, counter))

	f.file.Commands["lint"] = colonyfile.Command{Run: "echo run >> " + counter + "; echo more >> a.go", CPU: 1, Memory: gb}
	before := kept.keys(t)
	writes := f.job("lint")
	writes.FileData = []byte("version: 1\n# the lint writes a.go\n")
	res, out = f.ask(t, writes)
	assert.False(t, res.Cached)
	assert.Contains(t, out, "not kept in the cache of results: files changed while it ran")
	assert.Contains(t, read(t, res.Log), "not kept in the cache of results")
	assert.Equal(t, before, kept.keys(t), "a file changed while it ran: its success is none of the files it started on")
}

func TestASuccessKeptMeanwhileIsGivenToARunThatWaited(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	release := filepath.Join(t.TempDir(), "release")
	f, _ := cachedFixture(t, map[string]colonyfile.Command{
		"lint": {Run: "echo run >> " + counter + "; while [ ! -e " + release + " ]; do sleep 0.01; done; echo linted", CPU: 1, Memory: gb, Concurrency: 1},
	})
	other := f.env
	other.Name = "task_2"
	other.Worktree = envOf(t, f.paths, "task_2")
	commit(t, other.Worktree, map[string]string{"a.go": "package a\n"})
	first := f.started(f.job("lint"))
	require.Eventually(t, func() bool { return runs(t, counter) == 1 }, 30*time.Second, 10*time.Millisecond)
	j := f.job("lint")
	j.Env = other
	second := f.started(j)
	require.Eventually(t, func() bool { return len(f.runner.Queue.Snapshot().Waiting) == 1 }, 30*time.Second, 10*time.Millisecond,
		"one lint at a time in the repository")
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	firstResult, secondResult := <-first, <-second
	require.Equal(t, "lint", firstResult.Name)
	require.Equal(t, "lint", secondResult.Name)
	assert.False(t, firstResult.Cached)
	assert.True(t, secondResult.Cached, "the same files passed while it waited")
	assert.Equal(t, 1, runs(t, counter))
}

// filesWith reads the files of the worktrees as git does, but those of a worktree with a
// submodule that has changes.
type filesWith struct {
	worktree.Files
	modified string
}

func (f filesWith) Contents(ctx context.Context, dir string) (map[string]string, error) {
	if dir == f.modified {
		return nil, worktree.ErrModifiedSubmodule
	}
	return f.Files.Contents(ctx, dir)
}

func TestAModifiedSubmoduleKeepsNothing(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	f, kept := cachedFixture(t, map[string]colonyfile.Command{"lint": {Run: "echo run >> " + counter, CPU: 1, Memory: gb}})
	f.runner.Files = filesWith{Files: gitcli.New(), modified: f.env.Worktree}
	f.ask(t, f.job("lint"))
	res, _ := f.ask(t, f.job("lint"))
	assert.False(t, res.Cached)
	assert.Equal(t, 2, runs(t, counter))
	assert.Empty(t, kept.keys(t))
}

func TestAReplayThatCannotWriteItsLogFails(t *testing.T) {
	t.Parallel()
	f, _ := cachedFixture(t, map[string]colonyfile.Command{"lint": {Run: "true", CPU: 1, Memory: gb}})
	res, _ := f.ask(t, f.job("lint"))
	require.NoError(t, os.Remove(res.Log))
	require.NoError(t, os.Mkdir(res.Log, 0o750))
	_, err := f.runner.Run(context.Background(), f.job("lint"))
	require.ErrorContains(t, err, "log")
}

func TestBaseAndTheEnvironmentsAreNeverGivenTheResultsOfOneAnother(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	f, _ := cachedFixture(t, map[string]colonyfile.Command{"lint": {Run: "echo run >> " + counter, CPU: 1, Memory: gb}})
	base := f.env
	base.Name, base.Trusted = "base", true
	base.Worktree = envOf(t, f.paths, "base")
	commit(t, base.Worktree, map[string]string{"a.go": "package a\n"})
	inBase := f.job("lint")
	inBase.Env = base

	f.ask(t, f.job("lint"))
	res, _ := f.ask(t, inBase)
	assert.False(t, res.Cached, "what an environment ran never reaches what base/ gives the others")
	res, _ = f.ask(t, inBase)
	assert.True(t, res.Cached, "base/ is given its own")
	other := f.env
	other.Name, other.Worktree = "task_2", envOf(t, f.paths, "task_2")
	commit(t, other.Worktree, map[string]string{"a.go": "package a\n"})
	elsewhere := f.job("lint")
	elsewhere.Env = other
	res, _ = f.ask(t, elsewhere)
	assert.True(t, res.Cached, "an environment is given the one of an environment")
	assert.Equal(t, 2, runs(t, counter))
}

// A success kept is given at once, without a place: a run asking it never waits behind the runs
// of the Mac.
func TestASuccessKeptIsGivenWithoutWaitingForAPlace(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	f, _ := cachedFixture(t, map[string]colonyfile.Command{"lint": {Run: "echo run >> " + counter + "; echo linted", CPU: 1, Memory: gb}})
	first, _ := f.ask(t, f.job("lint"))
	require.False(t, first.Cached)
	hold, err := f.runner.Queue.Acquire(context.Background(), queue.Run{Env: "other", Name: "build", CPU: 8, Memory: gb})
	require.NoError(t, err)
	defer hold.Release()

	done := f.started(f.job("lint"))
	select {
	case res := <-done:
		require.Equal(t, "lint", res.Name)
		assert.True(t, res.Cached, "given again")
	case <-time.After(30 * time.Second):
		t.Fatal("a success kept waits for a place")
	}
	assert.Empty(t, f.runner.Queue.Snapshot().Waiting, "it never asked for one")
	assert.Equal(t, 1, runs(t, counter))
}
