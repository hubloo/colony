package app_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/hubloo/colony/internal/git/gittest"
	"github.com/hubloo/colony/internal/strays"
	"github.com/hubloo/colony/pkg/client"
)

// e2eFile is the colony.yaml of the repository of the end-to-end test: a quick test, a lint that
// fails.
const e2eFile = `version: 1
commands:
  test: { run: "echo tested $COLONY_ENV $*", cpu: 1, memory: 256m }
  lint: { run: "echo linted; exit 2", cpu: 1, memory: 256m }
  check: [test, lint]
`

// build builds colony into a folder short enough for the socket of a root, with the race detector
// when the tests run with it, so that it reuses the packages they built.
func build(t *testing.T) string {
	t.Helper()
	path := filepath.Join(shortRoot(t), "colony")
	args := []string{"build", "-o", path}
	if raceEnabled {
		args = append(args, "-race")
	}
	out, err := exec.CommandContext(t.Context(), "go", append(args, "github.com/hubloo/colony")...).CombinedOutput()
	require.NoError(t, err, string(out))
	return path
}

// session runs colony as a user does, on a root of its own.
type session struct {
	t      *testing.T
	colony string
	root   string
}

// run runs colony with args in dir and gives its output, both streams, and its exit code.
func (s session) run(dir string, args ...string) (string, int) {
	s.t.Helper()
	cmd := exec.CommandContext(s.t.Context(), s.colony, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "COLONY_ROOT="+s.root)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return out.String(), exit.ExitCode()
	}
	require.NoError(s.t, err)
	return out.String(), 0
}

// stop stops the service of the root as SIGTERM does, and waits until it let the root go.
func (s session) stop() {
	s.t.Helper()
	paths := client.Paths{Root: s.root}
	data, err := os.ReadFile(paths.Lock())
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	lock, err := os.OpenFile(paths.Lock(), os.O_RDWR, 0)
	require.NoError(s.t, err)
	defer func() { _ = lock.Close() }()
	released := make(chan error, 1)
	go func() { released <- unix.Flock(int(lock.Fd()), unix.LOCK_EX) }()
	select {
	case err := <-released:
		require.NoError(s.t, err)
	case <-time.After(30 * time.Second):
		_ = syscall.Kill(pid, syscall.SIGKILL)
		s.t.Error("the service did not stop on SIGTERM")
	}
}

func TestAnAgentWorksInAnEnvironmentThroughColony(t *testing.T) {
	src := t.TempDir()
	gittest.Exec(t, src, "init", "--quiet", "--initial-branch", "main")
	gittest.Write(t, filepath.Join(src, "colony.yaml"), e2eFile)
	gittest.Exec(t, src, "add", "-A")
	gittest.Commit(t, src, "first")
	origin := filepath.Join(t.TempDir(), "origin.git")
	gittest.Exec(t, src, "clone", "--quiet", "--bare", src, origin)
	s := session{t: t, colony: build(t), root: shortRoot(t)}
	t.Cleanup(s.stop)
	home := t.TempDir()

	out, code := s.run(home, "repo", "add", "acme/api", origin)
	require.Equal(t, 0, code, out)
	assert.Equal(t, "acme/api added\n", out)

	out, code = s.run(home, "env", "new", "--repo", "acme/api", "--name", "e2e")
	require.Equal(t, 0, code, out)
	worktree := filepath.Join(s.root, "repos", "acme", "api", "envs", "e2e")
	assert.Contains(t, out, "env e2e ready in")
	assert.Contains(t, out, worktree)

	out, code = s.run(worktree, "test", "--", "one")
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "tested e2e one\n")
	assert.Contains(t, out, "test: ok (")

	out, code = s.run(worktree, "test", "--", "one")
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "tested e2e one\n", "the output of the run it repeats")
	assert.Contains(t, out, "test: ok, cached (the same files passed in ")

	out, code = s.run(worktree, "check")
	assert.Equal(t, 1, code, out)
	assert.Contains(t, out, "lint: failed (exit 2)")

	out, code = s.run(home, "test")
	assert.Equal(t, 2, code, "refused outside an environment: %s", out)

	out, code = s.run(home, "queue")
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "budget: 0.0 of ")
	assert.Contains(t, out, "nothing runs nor waits\n")

	out, code = s.run(home, "env", "rm", "e2e")
	require.Equal(t, 0, code, out)
	assert.Equal(t, "env e2e removed\n", out)
	assert.NoDirExists(t, worktree)

	s.stop()
	assert.Zero(t, strays.CountScope(strays.Scope(s.root)), "nothing the runs started is left")
	_, err := os.Stat(client.Paths{Root: s.root}.Socket())
	require.ErrorIs(t, err, os.ErrNotExist, "the service stopped")
}
