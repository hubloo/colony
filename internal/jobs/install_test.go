package jobs_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/base"
	"github.com/hubloo/colony/internal/jobs"
)

// installFile installs by counting its installs in the file installs beside the worktree, and
// making deps/, which base/ gives the environments.
const installFile = `version: 1
install:
  run: "echo $COLONY_ENV >> ../installs; mkdir -p deps; cat lock.txt > deps/version"
  when: [lock.txt]
  clone: [deps]
commands:
  test: { run: "cat deps/version", cpu: 1, memory: 1g }
  lint: { run: "cat deps/version", cpu: 1, memory: 1g }
  check: [test]
`

func installs(t *testing.T, worktree string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(worktree), "installs"))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	return strings.Fields(string(data))
}

func names(f followed) []string {
	var out []string
	for _, res := range f.end.Results {
		out = append(out, res.Name)
	}
	return out
}

func TestACommandInstallsFirstWhenItsFilesChanged(t *testing.T) {
	t.Parallel()
	s := newStack(t, installFile, map[string]string{"lock.txt": "1\n"})
	dir := s.env(t, "task_1")

	f := s.runToEnd(t, dir, "test")
	assert.Contains(t, f.out, "install: the install files changed since the last install, installing first\n")
	assert.Equal(t, []string{"install", "test"}, names(f))
	assert.Contains(t, f.out, "1\n")

	f = s.runToEnd(t, dir, "test")
	assert.Equal(t, []string{"test"}, names(f), "installed for these files already")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "lock.txt"), []byte("2\n"), 0o600))
	f = s.runToEnd(t, dir, "test")
	assert.Equal(t, []string{"install", "test"}, names(f))
	assert.Equal(t, []string{"task_1", "task_1"}, installs(t, dir))
}

func TestColonyInstallInstallsWhatever(t *testing.T) {
	t.Parallel()
	s := newStack(t, installFile, map[string]string{"lock.txt": "1\n"})
	dir := s.env(t, "task_1")
	s.runToEnd(t, dir, "test")

	f := s.runToEnd(t, dir, "install")
	assert.Equal(t, []string{"install"}, names(f), "asked: it installs, and runs nothing else")
	f = s.runToEnd(t, dir, "install:update")
	assert.Equal(t, []string{"install:update"}, names(f))
	assert.Len(t, installs(t, dir), 3)
}

func TestColonyInstallWithoutInstall(t *testing.T) {
	t.Parallel()
	s := newStack(t, file, nil)
	dir := s.env(t, "task_1")

	f := s.runToEnd(t, dir, "install")

	assert.Equal(t, "nothing to install: colony.yaml has no install\n", f.out)
	assert.Empty(t, f.end.Results)
}

func TestAFailedInstallStopsTheCommand(t *testing.T) {
	t.Parallel()
	s := newStack(t, strings.Replace(installFile, `run: "echo $COLONY_ENV`, `run: "exit 7; echo $COLONY_ENV`, 1), map[string]string{"lock.txt": "1\n"})
	dir := s.env(t, "task_1")

	f := s.runToEnd(t, dir, "test")

	require.NoError(t, f.end.Err)
	assert.Equal(t, []string{"install"}, names(f), "the command does not run on a broken install")
	assert.Equal(t, 7, f.end.Results[0].ExitCode)
}

func TestAnEnvironmentClonesTheInstallOfBase(t *testing.T) {
	t.Parallel()
	s := newStack(t, installFile, map[string]string{"lock.txt": "1\n"})
	keeper := base.New(s.envs, s.runner, zerolog.Nop())
	moved, err := keeper.Update(t.Context(), repo)
	require.NoError(t, err)
	require.True(t, moved)

	dir := s.env(t, "task_1")
	f := s.runToEnd(t, dir, "test")

	assert.Equal(t, []string{"test"}, names(f), "the install came from base/")
	assert.Equal(t, "1\n", f.out)
	assert.Equal(t, []string{"base-acme-api"}, installs(t, dir), "base/ installed, the environment did not")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "lock.txt"), []byte("2\n"), 0o600))
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "deps")))
	f = s.runToEnd(t, dir, "test")
	assert.Equal(t, []string{"install", "test"}, names(f), "other files than base/: it installs itself")
}

func TestRunsAskedAtOnceWaitForTheSameInstall(t *testing.T) {
	t.Parallel()
	s := newStack(t, installFile, map[string]string{"lock.txt": "1\n"})
	dir := s.env(t, "task_1")

	var wg sync.WaitGroup
	ended := make([]followed, 2)
	for i, command := range []string{"test", "lint"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			job, err := s.jobs.Run(jobs.Request{Folder: dir, Command: command})
			if err == nil {
				ended[i] = follow(t, job, 60*time.Second)
			}
		}()
	}
	wg.Wait()

	assert.Equal(t, []string{"task_1"}, installs(t, dir), "one install, which both waited for")
	for _, f := range ended {
		require.Equal(t, jobs.Ended, f.how)
		require.NoError(t, f.end.Err)
		assert.Equal(t, "1\n", f.out[len(f.out)-2:])
	}
}
