package run_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/toolchain"
	"github.com/hubloo/colony/internal/vars"
)

func TestRunsInTheWorktreeWithItsVariables(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{
		"test": {Run: `echo "$PWD $PORT $MODE $COLONY_ENV cpu=${cpu} name=${env.name} $COLONY_CPU ${env.base} $LC_ALL"`, CPU: 4, Memory: gb},
	})
	results, out, err := f.run(t, "test")
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, 0, results[0].ExitCode)
	assert.True(t, results[0].Started)
	resolved, _ := filepath.EvalSymlinks(f.env.Worktree)
	assert.Contains(t, []string{f.env.Worktree, resolved}, strings.Fields(out)[0])
	assert.Contains(t, out, " 20000 test task_1 cpu=4 name=task_1 4 refs/remotes/origin/HEAD C\n", "the environment of the user too")
	assert.Equal(t, out, read(t, results[0].Log))
	assert.Equal(t, filepath.Join(f.paths.Root, "repos", "acme", "api", "logs", "task_1", "test.log"), results[0].Log)
	mode := func() os.FileMode {
		info, err := os.Stat(results[0].Log)
		require.NoError(t, err)
		return info.Mode().Perm()
	}
	assert.Equal(t, os.FileMode(0o600), mode(), "its owner's alone")
	require.NoError(t, os.Chmod(results[0].Log, 0o644))
	_, _, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), mode(), "a log written again too")
}

func TestArgumentsAreQuoted(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "printf '[%s]'", CPU: 1, Memory: gb}})
	_, out, err := f.run(t, "test", "a b", "it's", "$(rm -rf /)", ";ls")
	require.NoError(t, err)
	assert.Equal(t, "[a b][it's][$(rm -rf /)][;ls]", out)
}

func TestExitCodeOfAFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"lint": {Run: "echo bad >&2; exit 3", CPU: 1, Memory: gb}})
	results, out, err := f.run(t, "lint")
	require.NoError(t, err)
	assert.Equal(t, 3, results[0].ExitCode)
	assert.Equal(t, "bad\n", out)
}

func TestACommandReadsNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "cat; echo read", CPU: 1, Memory: gb}})
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "read\n", out, "no terminal, nothing to read")
}

func TestCheckRunsItsStepsUntilOneFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{
		"format": {Run: "echo format", CPU: 1, Memory: gb},
		"lint":   {Run: "echo lint; exit 1", CPU: 1, Memory: gb},
		"test":   {Run: "echo test", CPU: 1, Memory: gb},
		"check":  {Steps: []colonyfile.CheckStep{{Do: "format"}, {Do: "hello"}, {Do: "lint"}, {Do: "test"}}},
	})
	results, out, err := f.run(t, "check")
	require.NoError(t, err)
	require.Len(t, results, 3)
	assert.Equal(t, []string{"format", "hello", "lint"}, []string{results[0].Name, results[1].Name, results[2].Name})
	assert.Equal(t, 1, results[2].ExitCode)
	assert.Equal(t, "format\nhello\nlint\n", out)
}

func TestUnknownCommands(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"check": {Steps: []colonyfile.CheckStep{{Do: "nope"}}}, "lint": {Run: "true", CPU: 1, Memory: gb}})
	_, _, err := f.run(t, "deploy")
	require.ErrorIs(t, err, run.ErrUnknownCommand)
	assert.Contains(t, err.Error(), "this repository has check, hello, lint")
	_, _, err = f.run(t, "check")
	require.ErrorIs(t, err, run.ErrUnknownCommand)
}

func TestACommandNeverRunWholeAsksForItsArguments(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{
		"test:e2e":     {Run: "echo flows", CPU: 1, Memory: gb, Args: "required"},
		"test:package": {Run: "echo packages", CPU: 1, Memory: gb, Args: "required"},
	})
	results, _, err := f.run(t, "test:e2e")
	require.ErrorIs(t, err, run.ErrArgsRequired)
	assert.Empty(t, results)
	assert.Contains(t, err.Error(), "(colony test:e2e -- <what>)", "a word of the vocabulary runs by its name")
	_, out, err := f.run(t, "test:e2e", "login.yaml")
	require.NoError(t, err)
	assert.Equal(t, "flows login.yaml\n", out)

	_, _, err = f.run(t, "test:package")
	require.ErrorIs(t, err, run.ErrArgsRequired)
	assert.Contains(t, err.Error(), "(colony run test:package -- <what>)", "a command of extra runs through colony run")
}

func TestUnresolvedVariables(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "echo ${services.db.url}", CPU: 1, Memory: gb}})
	results, _, err := f.run(t, "test")
	require.ErrorIs(t, err, vars.ErrUnresolved)
	assert.Empty(t, results, "a command that never started has no result")

	f.file.Commands["test"] = colonyfile.Command{Run: "true", CPU: 1, Memory: gb}
	f.file.Env["DB"] = "${services.db.url}"
	_, _, err = f.run(t, "test")
	require.ErrorIs(t, err, vars.ErrUnresolved)
}

func TestValuesComeFromTheRunner(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "echo $DB", CPU: 1, Memory: gb}})
	f.file.Env["DB"] = "${services.db.url}"
	f.runner.Values = func(context.Context, run.Environment, *colonyfile.File) (vars.Values, error) {
		return vars.Values{"services.db.url": "postgres://db/task_1"}, nil
	}
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "postgres://db/task_1\n", out)

	f.runner.Values = func(context.Context, run.Environment, *colonyfile.File) (vars.Values, error) {
		return nil, errors.New("the containers are down")
	}
	_, _, err = f.run(t, "test")
	require.ErrorContains(t, err, "the containers are down")
}

func TestTimeoutStopsTheWholeGroup(t *testing.T) {
	t.Parallel()
	pids := filepath.Join(t.TempDir(), "pids")
	f := newFixture(t, map[string]colonyfile.Command{
		"test": {Run: "sleep 60 & echo $! > " + pids + "; sleep 60", CPU: 1, Memory: gb, Timeout: colonyfile.Duration(200 * time.Millisecond)},
	})
	results, _, err := f.run(t, "test")
	require.ErrorIs(t, err, run.ErrTimedOut)
	assert.Equal(t, -1, results[0].ExitCode)
	dead(t, pids)
}

// A child keeping the output of the command open once bash exits holds neither the command until
// its timeout nor its caller: the command ends with bash, its group and what it marked stopped.
func TestAChildKeepingTheOutputOpenDoesNotHoldTheCommand(t *testing.T) {
	t.Parallel()
	pids := filepath.Join(t.TempDir(), "pids")
	f := newFixture(t, map[string]colonyfile.Command{
		"test": {Run: "sleep 60 & echo $! > " + pids + "; echo done", CPU: 1, Memory: gb, Timeout: colonyfile.Duration(time.Hour)},
	})
	done := make(chan error, 1)
	var out string
	go func() {
		var err error
		_, out, err = f.run(t, "test")
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the command waits for the child holding its output")
	}
	assert.Equal(t, "done\n", out)
	dead(t, pids)
}

func TestWhatLeftTheGroupGoesByItsMark(t *testing.T) {
	t.Parallel()
	// set -m: the child runs in a process group of its own, out of the group of the command.
	f := newFixture(t, map[string]colonyfile.Command{
		"test": {Run: `set -m; sleep 60 & echo $! > "$STRAYS/${COLONY_RUN}"; echo done`, CPU: 1, Memory: gb},
	})
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "done\n", out)
	markers := f.strays.markers()
	require.Len(t, markers, 1, "what the run marked is looked for once it ended")
	dead(t, filepath.Join(f.strays.dir, strings.TrimPrefix(markers[0], "COLONY_RUN=")))
}

func TestARerunReplacesTheRunningCommand(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "sleep 60", CPU: 1, Memory: gb}})
	var wg sync.WaitGroup
	var firstErr error
	wg.Go(func() {
		_, _, firstErr = f.run(t, "test")
	})
	require.Eventually(t, func() bool { return len(f.runner.Queue.Snapshot().Running) == 1 }, 30*time.Second, 10*time.Millisecond)
	f.file.Commands["test"] = colonyfile.Command{Run: "true", CPU: 1, Memory: gb}
	_, _, err := f.run(t, "test")
	require.NoError(t, err)
	wg.Wait()
	require.ErrorIs(t, firstErr, run.ErrReplaced)

	// One waiting for its place is replaced the same way.
	hold, err := f.runner.Queue.Acquire(context.Background(), queue.Run{Env: "other", Name: "x", CPU: 8, Memory: gb})
	require.NoError(t, err)
	defer hold.Release()
	wg.Go(func() {
		_, _, firstErr = f.run(t, "test")
	})
	require.Eventually(t, func() bool { return len(f.runner.Queue.Snapshot().Waiting) == 1 }, 30*time.Second, 10*time.Millisecond)
	replacing := make(chan error, 1)
	go func() {
		_, err := f.runner.Run(context.Background(), run.Job{Env: f.env, File: f.file, Name: "test"})
		replacing <- err
	}()
	wg.Wait()
	require.ErrorIs(t, firstErr, run.ErrReplaced, "one code, whether it waited or ran")
	assert.Equal(t, "RUN_REPLACED", run.ErrReplaced.Error())
	hold.Release()
	require.NoError(t, <-replacing)
}

func TestCancelStopsTheCommand(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "sleep 60", CPU: 1, Memory: gb}})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := f.runner.Run(ctx, run.Job{Env: f.env, File: f.file, Name: "test"})
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestAWaitGivenUp(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "true", CPU: 1, Memory: gb}})
	f.runner.Queue = queue.NewWithWait(queue.Budget{CPU: 8, Memory: 16 * gb}, time.Now, 50*time.Millisecond)
	hold, err := f.runner.Queue.Acquire(context.Background(), queue.Run{Env: "other", Name: "x", CPU: 8, Memory: gb})
	require.NoError(t, err)
	defer hold.Release()
	_, _, err = f.run(t, "test")
	require.ErrorIs(t, err, queue.ErrWaitedTooLong)
}

func TestEnvironmentsColonyCannotRunIn(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "true", CPU: 1, Memory: gb}})
	for _, repo := range []string{"not a repo", "acme/", "../api", "acme/..", "acme/api/more"} {
		f.env.Repo = repo
		_, _, err := f.run(t, "test")
		require.ErrorIs(t, err, run.ErrInvalidEnvironment, repo)
	}
	f.env.Repo, f.env.Worktree = "acme/api", ""
	_, _, err := f.run(t, "test")
	require.ErrorIs(t, err, run.ErrInvalidEnvironment, "no worktree")
}

func TestFailuresToStart(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "true", CPU: 1, Memory: gb}})
	f.env.Worktree = filepath.Join(t.TempDir(), "gone")
	_, _, err := f.run(t, "test")
	require.ErrorContains(t, err, "start")

	blocked := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	f = newFixture(t, map[string]colonyfile.Command{"test": {Run: "true", CPU: 1, Memory: gb}})
	f.runner.Paths = machine.Paths{Root: blocked}
	_, _, err = f.run(t, "test")
	require.ErrorContains(t, err, "logs")

	f = newFixture(t, map[string]colonyfile.Command{"test": {Run: "true", CPU: 1, Memory: gb}})
	logs := filepath.Join(f.paths.Root, "repos", "acme", "api", "logs", "task_1", "test.log")
	require.NoError(t, os.MkdirAll(logs, 0o750))
	_, _, err = f.run(t, "test")
	require.ErrorContains(t, err, "log")
}

func TestTooLargeForTheMac(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: "true", CPU: 64, Memory: gb}})
	_, _, err := f.run(t, "test")
	require.ErrorIs(t, err, queue.ErrTooLarge)
}

func TestCheckRunsOnlyWhatTheChangesCallFor(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{
		"lint":   {Run: "echo lint ${changed.dirs}", CPU: 1, Memory: gb},
		"format": {Run: "echo format ${changed.files}", CPU: 1, Memory: gb},
		"test":   {Run: "echo test", CPU: 1, Memory: gb},
		"check": {Steps: []colonyfile.CheckStep{
			{Do: "lint", When: []string{"**/*.go"}},
			{Do: "format", When: []string{"**/*.{md,yaml}"}},
			{Do: "hello", When: []string{"apps/app/**"}, Unless: []string{"apps/app/**/*.md"}},
			{Do: "test"},
		}},
	})
	changed := []string{"pkg/a/a.go", "pkg/a/b.go", "main.go", "docs/it's.md", "apps/app/README.md"}
	for _, file := range changed {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(f.env.Worktree, file)), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(f.env.Worktree, file), nil, 0o600))
	}
	f.runner.Changed = func(_ context.Context, env run.Environment) ([]string, error) {
		assert.Equal(t, f.env, env)
		return changed, nil
	}
	results, out, err := f.run(t, "check")
	require.NoError(t, err)
	assert.Equal(t, "lint ./pkg/a .\nformat docs/it's.md apps/app/README.md\nhello: skipped, nothing it checks changed\ntest\n", out)
	require.Len(t, results, 3)

	f.runner.Changed = func(context.Context, run.Environment) ([]string, error) { return nil, errors.New("git down") }
	_, _, err = f.run(t, "check")
	require.ErrorContains(t, err, "git down")
	_, _, err = f.run(t, "lint")
	require.ErrorContains(t, err, "git down", "a command given the changed files lists them too")

	f.runner.Changed = nil
	_, out, err = f.run(t, "lint")
	require.NoError(t, err)
	assert.Equal(t, "lint\n", out, "without a way to list them, nothing changed")
}

// A file deleted is a change for when and unless: a test may fail of it. Only a step given the
// changed files, which can do nothing with one that is gone, leaves it out.
func TestADeletionIsAChangeButNoFileToGive(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{
		"test":   {Run: "echo test", CPU: 1, Memory: gb},
		"format": {Run: "echo format ${changed.files}", CPU: 1, Memory: gb},
		"lint":   {Run: "echo lint ${changed.files}", CPU: 1, Memory: gb},
		"vet":    {Run: "echo vet ${changed.dirs}", CPU: 1, Memory: gb},
		"check": {Steps: []colonyfile.CheckStep{
			{Do: "test", When: []string{"**/*.go"}},
			{Do: "format", When: []string{"**/*.go"}},
			{Do: "lint"},
			{Do: "vet", When: []string{"**/*.go"}},
		}},
	})
	require.NoError(t, os.Mkdir(filepath.Join(f.env.Worktree, "pkg"), 0o750))
	f.runner.Changed = func(context.Context, run.Environment) ([]string, error) {
		return []string{"pkg/gone.go", "cmd/gone.go"}, nil
	}
	_, out, err := f.run(t, "check")
	require.NoError(t, err)
	assert.Equal(t, "test\nformat: skipped, nothing it checks changed\nlint: skipped, nothing it checks changed\nvet ./pkg\n", out,
		"the folder of a file deleted, still there, changed")

	require.NoError(t, os.WriteFile(filepath.Join(f.env.Worktree, "kept.go"), nil, 0o600))
	f.runner.Changed = func(context.Context, run.Environment) ([]string, error) {
		return []string{"pkg/gone.go", "kept.go"}, nil
	}
	_, out, err = f.run(t, "check")
	require.NoError(t, err)
	assert.Equal(t, "test\nformat kept.go\nlint kept.go\nvet ./pkg .\n", out)
}

func TestACommandRunsWithItsOwnVariables(t *testing.T) {
	t.Parallel()
	mode, name := "unit", "${env.name}"
	f := newFixture(t, map[string]colonyfile.Command{
		"test": {Run: `echo "[$PORT][$MODE][$NAME]"`, CPU: 1, Memory: gb, Env: map[string]*string{"PORT": nil, "MODE": &mode, "NAME": &name}},
	})
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "[][unit][task_1]\n", out)
	_, out, err = f.run(t, "hello")
	require.NoError(t, err)
	assert.Equal(t, "hello\n", out, "the variables of one command reach no other")
}

func TestAChangeOfColonyYamlRunsTheStepsItReaches(t *testing.T) {
	t.Parallel()
	const head = `version: 1
env: { API_URL: http://localhost }
commands:
  lint: { run: echo lint, cpu: 1, memory: 1g }
  test: { run: echo test, cpu: 1, memory: 1g, env: { API_URL: ~ } }
  format: { run: 'echo format ${changed.files}', cpu: 1, memory: 1g }
  check:
    - { do: lint, when: ['**/*.go'] }
    - { do: test, when: ['src/**'] }
    - { do: format, when: ['**/*.md'] }
`
	file, err := colonyfile.Parse([]byte(head))
	require.NoError(t, err)
	f := newFixture(t, nil)
	f.file = file
	f.runner.Changed = func(context.Context, run.Environment) ([]string, error) { return []string{"colony.yaml"}, nil }
	base := strings.Replace(head, ", env: { API_URL: ~ }", "", 1)
	f.runner.AtBase = func(_ context.Context, env run.Environment, path string) ([]byte, error) {
		assert.Equal(t, f.env, env)
		assert.Equal(t, colonyfile.FileName, path)
		return []byte(base), nil
	}
	_, out, err := f.run(t, "check")
	require.NoError(t, err)
	assert.Equal(t, "lint: skipped, nothing it checks changed\n"+
		"test: runs, colony.yaml changed what it runs with\ntest\n"+
		"format: skipped, nothing it checks changed\n", out)

	all := "lint: runs, colony.yaml changed what it runs with\nlint\n" +
		"test: runs, colony.yaml changed what it runs with\ntest\n" +
		"format: skipped, nothing it checks changed\n"
	for name, read := range map[string]func(context.Context, run.Environment, string) ([]byte, error){
		"a base without colony.yaml": func(context.Context, run.Environment, string) ([]byte, error) { return nil, nil },
		"a base it cannot parse":     func(context.Context, run.Environment, string) ([]byte, error) { return []byte("version: [1"), nil },
		"a base it cannot read":      func(context.Context, run.Environment, string) ([]byte, error) { return nil, errors.New("git down") },
		"no way to read the base":    nil,
	} {
		f.runner.AtBase = read
		_, out, err := f.run(t, "check")
		require.NoError(t, err, name)
		assert.Equal(t, all, out, name)
	}

	f.runner.AtBase = func(context.Context, run.Environment, string) ([]byte, error) { return []byte(head), nil }
	f.runner.Changed = func(context.Context, run.Environment) ([]string, error) { return []string{"README.txt"}, nil }
	_, out, err = f.run(t, "check")
	require.NoError(t, err)
	assert.NotContains(t, out, "runs, colony.yaml", "colony.yaml unchanged")
}

func TestALineNamingItsArgumentsGetsThemAsParameters(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"migration": {Run: `echo "service=$1 name=$2 all=$@"`, CPU: 1, Memory: gb}})
	_, out, err := f.run(t, "migration", "tasks/tracker", "add x")
	require.NoError(t, err)
	assert.Equal(t, "service=tasks/tracker name=add x all=tasks/tracker add x\n", out)
}

// clock is a time the test moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestACommandRunsOnTheToolchainsItsRepositoryPins(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{"test": {Run: `echo "$FOUND_go $FOUND_node"`, CPU: 1, Memory: gb}})
	at := &clock{now: time.Now()}
	f.runner.Now = at.Now
	f.file.Toolchain = map[string]string{"go": "1.27.1", "node": "24.11.0"}
	f.toolchains.versions = map[string]string{"go": "1.27.1", "node": "24.11.0"}
	_, out, err := f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "1.27.1 24.11.0\n", out, "with the environment the toolchains found give")
	assert.Equal(t, []string{f.env.Worktree}, f.toolchains.asked, "looked for as the command runs them, in its worktree")
	_, out, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, "1.27.1 24.11.0\n", out, "what they give kept with them")

	f.toolchains.versions["go"] = "1.26.3"
	at.add(time.Minute)
	results, out, err := f.run(t, "test")
	require.ErrorIs(t, err, toolchain.ErrMissingToolchain, "never on another version")
	assert.Contains(t, err.Error(), "test: ")
	assert.Empty(t, results, "refused before it starts")
	assert.Empty(t, out)
	assert.Empty(t, f.runner.Queue.Snapshot().Running)
	_, _, err = f.run(t, "test")
	require.ErrorIs(t, err, toolchain.ErrMissingToolchain, "a toolchain missing is looked for again at once")
	assert.Len(t, f.toolchains.asked, 3)
}

func TestTheToolchainsFoundForAWorktreeServeItsNextCommandsAWhile(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{
		"lint":  {Run: "true", CPU: 1, Memory: gb, Pass: []string{"PAYMENTS_TEST_KEY"}},
		"test":  {Run: "true", CPU: 1, Memory: gb},
		"check": {Steps: []colonyfile.CheckStep{{Do: "lint"}, {Do: "test"}}},
	})
	at := &clock{now: time.Now()}
	f.runner.Now = at.Now
	f.file.Toolchain = map[string]string{"go": "1.27.1", "rust": "1.91.0"}
	f.toolchains.versions = map[string]string{"go": "1.27.1", "rust": "1.91.0"}
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "sccache"), []byte("#!/bin/sh\necho 'sccache 0.19.0'\n"), 0o700)) //nolint:gosec // a fake sccache
	f.runner.Environ = userEnv{"PATH=" + bin + ":/usr/bin:/bin"}
	_, _, err := f.run(t, "check")
	require.NoError(t, err)
	_, err = f.runner.Run(context.Background(), run.Job{Env: f.env, File: f.file, Name: "lint", Passed: run.Passed{"PAYMENTS_TEST_KEY": "fake-key-other"}})
	require.NoError(t, err)
	assert.Equal(t, 1, f.toolchains.lookups(), "the same worktree and toolchains: the socket of a run and the values passed are none of it")

	other := f.env
	other.Name, other.Worktree = "task_2", envOf(t, f.paths, "task_2")
	_, err = f.runner.Run(context.Background(), run.Job{Env: other, File: f.file, Name: "test"})
	require.NoError(t, err)
	assert.Equal(t, 2, f.toolchains.lookups(), "another worktree")
	f.file.Toolchain = map[string]string{"go": "1.27.1"}
	_, _, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, 3, f.toolchains.lookups(), "other toolchains")
	at.add(time.Minute)
	_, _, err = f.run(t, "test")
	require.NoError(t, err)
	assert.Equal(t, 4, f.toolchains.lookups(), "looked for again once a while passed")
}

func TestTheVariablesACallerPassesReachTheCommandsNamingThem(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{
		"test": {Run: `echo "[${PAYMENTS_TEST_KEY-unset}][${ERRORS_DSN-unset}][${OTHER-unset}]"`, CPU: 1, Memory: gb, Pass: []string{"ERRORS_DSN"}},
		"lint": {Run: `echo "[${PAYMENTS_TEST_KEY-unset}][${ERRORS_DSN-unset}]"`, CPU: 1, Memory: gb},
	})
	f.file.Pass = []string{"PAYMENTS_TEST_KEY"}
	passed := run.Passed{"PAYMENTS_TEST_KEY": "fake-key-value", "ERRORS_DSN": "errors.example.com/1", "OTHER": "never"}
	ask := func(name string, passed run.Passed) string {
		t.Helper()
		var out strings.Builder
		_, err := f.runner.Run(context.Background(), run.Job{Env: f.env, File: f.file, Name: name, Passed: passed, Out: &out})
		require.NoError(t, err)
		return out.String()
	}
	assert.Equal(t, "[fake-key-value][errors.example.com/1][unset]\n", ask("test", passed), "those its file and itself pass, no other")
	assert.Equal(t, "[fake-key-value][unset]\n", ask("lint", passed), "the variables a command passes reach no other")
	assert.Equal(t, "[unset][unset]\n", ask("lint", nil), "one the caller has not stays unset")

	f.runner.Environ = userEnv{"PATH=/usr/bin:/bin", "PAYMENTS_TEST_KEY=of-the-user", "ERRORS_DSN=of-the-user", "OTHER=of-the-user"}
	assert.Equal(t, "[unset][unset][of-the-user]\n", ask("test", nil),
		"a variable passed is the caller's alone, even when the environment of the user has it")
	assert.Equal(t, "[1 passed variables]", run.Passed{"KEY": "value"}.String())
	assert.NotContains(t, (&run.Job{Passed: passed}).Passed.GoString(), "fake-key-value")
}

func TestNewGivesTheRunnerItsParts(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	r := run.New(run.Params{
		Queue: f.runner.Queue, Paths: f.runner.Paths, Environ: f.runner.Environ, Toolchains: f.runner.Toolchains,
		Confinement: f.runner.Confinement, Files: f.runner.Files, Strays: f.runner.Strays,
	})
	assert.Equal(t, f.runner.Paths, r.Paths)
	assert.Nil(t, r.Results, "a Mac keeping no results")
	assert.True(t, r.Secret.IsZero())
	f.runner = r
	_, out, err := f.run(t, "hello")
	require.NoError(t, err)
	assert.Equal(t, "hello\n", out)
}

func TestALineIsPreparedForAProcessAsForACommand(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.file.Toolchain = map[string]string{"node": "24.11.0"}
	f.toolchains.versions = map[string]string{"node": "24.11.0"}
	p, err := f.runner.Prepare(context.Background(), f.env, f.file, "api", colonyfile.Command{Run: "node server.js --port ${ports.http}", CPU: 1})
	require.NoError(t, err)
	assert.Equal(t, "node server.js --port 20000", p.Line)
	assert.Equal(t, f.env.Worktree, p.Dir)
	assert.Equal(t, "acme/api", p.Repo)
	assert.Equal(t, "1", p.CPU)
	assert.Equal(t, filepath.Join(f.paths.Root, "repos", "acme", "api", "logs", "task_1", "api.log"), p.Log)
	assert.Equal(t, map[string]string{"node": "24.11.0"}, p.Toolchains)
	assert.Contains(t, p.Environ, "PORT=20000")
	assert.Contains(t, p.Environ, "COLONY_ENV=task_1")
	assert.Contains(t, p.Environ, "FOUND_node=24.11.0")
}

func TestTheColonyCommandOfAJob(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"test":           "colony test",
		"test:e2e":       "colony test:e2e",
		"check":          "colony check",
		"install":        "colony install",
		"install:update": "colony install --update",
		"build:server":   "colony build server",
		"test:package":   "colony run test:package",
		"seed-demo":      "colony run seed-demo",
	} {
		assert.Equal(t, want, run.Invocation(name), name)
	}
}
