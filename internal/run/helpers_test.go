package run_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/confinement"
	"github.com/hubloo/colony/internal/confinement/none"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/run/runtest"
	"github.com/hubloo/colony/internal/toolchain"
	"github.com/hubloo/colony/internal/worktree/gitcli"
	"github.com/hubloo/colony/internal/worktree/worktreetest"
)

const gb = colonyfile.Memory(1 << 30)

// userEnv is the environment of a user, the same at every call.
type userEnv []string

func (u userEnv) Environ(context.Context) []string { return u }

// toolchains is a Mac running the toolchains of versions (name and version), each found as a
// variable FOUND_<name> of the environment of the commands.
type toolchains struct {
	versions map[string]string
	// asked are the folders the toolchains were looked for in.
	mu    sync.Mutex
	asked []string
}

func (tc *toolchains) Find(_ context.Context, dir string, pinned map[string]string, environ []string) (toolchain.Found, error) {
	tc.mu.Lock()
	tc.asked = append(tc.asked, dir)
	tc.mu.Unlock()
	found := toolchain.Found{Environ: append([]string{}, environ...), Versions: map[string]string{}}
	var missing []string
	for name, version := range pinned {
		if tc.versions[name] != version {
			missing = append(missing, name+" "+version)
			continue
		}
		found.Versions[name] = version
		found.Environ = append(found.Environ, "FOUND_"+name+"="+version)
	}
	if len(missing) > 0 {
		return toolchain.Found{}, fmt.Errorf("%w: %s", toolchain.ErrMissingToolchain, strings.Join(missing, ", "))
	}
	return found, nil
}

func (tc *toolchains) lookups() int {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return len(tc.asked)
}

// strays finds the processes a run left by the file of their mark, in which a command writes
// the pids of what it detaches.
type strays struct {
	dir    string
	mu     sync.Mutex
	killed []string
}

func (s *strays) Marker() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "COLONY_RUN=" + hex.EncodeToString(b)
}

func (s *strays) Kill(marker string) int {
	s.mu.Lock()
	s.killed = append(s.killed, marker)
	s.mu.Unlock()
	data, err := os.ReadFile(filepath.Join(s.dir, strings.TrimPrefix(marker, "COLONY_RUN="))) //nolint:gosec // a file of the test
	if err != nil {
		return 0
	}
	n := 0
	for field := range strings.FieldsSeq(string(data)) {
		if pid, err := strconv.Atoi(field); err == nil && syscall.Kill(pid, syscall.SIGKILL) == nil {
			n++
		}
	}
	return n
}

func (s *strays) markers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.killed...)
}

// sandbox is a confinement in which the tools must turn their own sandboxes off; it wraps nothing.
type sandbox struct{ confinement.Confinement }

func (sandbox) Sandboxed() bool { return true }

type fixture struct {
	runner     *run.Runner
	env        run.Environment
	file       *colonyfile.File
	paths      machine.Paths
	strays     *strays
	toolchains *toolchains
}

func newFixture(t *testing.T, commands map[string]colonyfile.Command) fixture {
	t.Helper()
	paths := machine.Paths{Root: t.TempDir()}
	worktree := envOf(t, paths, "task_1")
	s := &strays{dir: t.TempDir()}
	tc := &toolchains{versions: map[string]string{}}
	return fixture{
		runner: &run.Runner{
			Queue:       queue.New(queue.Budget{CPU: 8, Memory: 16 * gb}, time.Now),
			Paths:       paths,
			Environ:     userEnv{"PATH=/usr/bin:/bin", "LC_ALL=C", "STRAYS=" + s.dir},
			Toolchains:  tc,
			Confinement: none.New(),
			Files:       gitcli.New(),
			Strays:      s,
			Now:         time.Now,
		},
		env: run.Environment{
			Name:     "task_1",
			Repo:     "acme/api",
			Worktree: worktree,
			Ports:    map[string]int{"http": 20000},
		},
		file: &colonyfile.File{
			Env:      map[string]string{"PORT": "${ports.http}", "MODE": "test"},
			Commands: commands,
			Extra:    map[string]colonyfile.Command{"hello": {Run: "echo hello", CPU: 1, Memory: gb}},
		},
		paths:      paths,
		strays:     s,
		toolchains: tc,
	}
}

func (f fixture) run(t *testing.T, name string, args ...string) ([]run.Result, string, error) {
	t.Helper()
	var out bytes.Buffer
	results, err := f.runner.Run(context.Background(), run.Job{Env: f.env, File: f.file, Name: name, Args: args, Out: &out})
	return results, out.String(), err
}

// envOf makes the worktree of an environment of acme/api under the root of paths.
func envOf(t *testing.T, paths machine.Paths, name string) string {
	t.Helper()
	repo, err := paths.Repo("acme", "api")
	require.NoError(t, err)
	worktree, err := repo.Env(name)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(worktree, 0o750))
	return worktree
}

// commit makes the worktree of the fixture a repository holding files.
func commit(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	worktreetest.Git(t, dir, "init", "--quiet")
	for name, content := range files {
		worktreetest.Write(t, dir, name, content)
	}
	worktreetest.Git(t, dir, "add", "-A")
	worktreetest.Git(t, dir, "commit", "--quiet", "--allow-empty", "-m", "first")
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // a file of the test
	require.NoError(t, err)
	return string(data)
}

// dead waits for the process written in the file pids (one pid per line) to be gone, under a
// bound a busy Mac never reaches.
func dead(t *testing.T, pids string) {
	t.Helper()
	require.Eventually(t, func() bool { _, err := os.Stat(pids); return err == nil }, 30*time.Second, 10*time.Millisecond)
	for field := range strings.FieldsSeq(read(t, pids)) {
		pid, err := strconv.Atoi(field)
		require.NoError(t, err)
		require.Eventually(t, func() bool { return syscall.Kill(pid, 0) != nil }, 30*time.Second, 10*time.Millisecond,
			"process %d outlived its command", pid)
	}
}

func TestTheFakeStraysKeepTheContract(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runtest.Strays(t, func(*testing.T) run.Strays { return &strays{dir: dir} }, func(t *testing.T, marker string) <-chan struct{} {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), "/bin/sleep", "60")
		require.NoError(t, cmd.Start())
		require.NoError(t, os.WriteFile(filepath.Join(dir, strings.TrimPrefix(marker, "COLONY_RUN=")),
			[]byte(strconv.Itoa(cmd.Process.Pid)), 0o600))
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			<-done
		})
		return done
	})
}
