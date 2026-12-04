package proc_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/confinement/none"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/toolchain"
)

const gb = colonyfile.Memory(1 << 30)

// serveVariable makes the test binary an HTTP server on the address it holds, as the process of a
// repository would be: it serves the files of its folder and logs each request it answers.
const serveVariable = "PROC_TEST_SERVE"

func TestMain(m *testing.M) {
	if addr := os.Getenv(serveVariable); addr != "" {
		serve(addr)
		return
	}
	os.Exit(m.Run())
}

func serve(addr string) {
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
	if err != nil {
		fmt.Println("listen:", err)
		os.Exit(1)
	}
	files := http.FileServer(http.Dir("."))
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Println(r.Method, r.URL.Path)
		files.ServeHTTP(w, r)
	})}
	fmt.Println("listening on", addr)
	_ = srv.Serve(l)
}

// server is the line of a process serving its folder on its port http.
const server = `` + serveVariable + `=127.0.0.1:${ports.http} exec "$SERVER"`

func freePort(t *testing.T) int {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())
	return port
}

// userEnv is the environment of a user, the same at every call.
type userEnv []string

func (u userEnv) Environ(context.Context) []string { return u }

// toolchains is a Mac with no toolchain pinned: the commands run with the environment they have.
type toolchains struct{}

func (toolchains) Find(_ context.Context, _ string, _ map[string]string, environ []string) (toolchain.Found, error) {
	return toolchain.Found{Environ: slices.Clone(environ), Versions: map[string]string{}}, nil
}

// files is a worktree of no git: nothing tracked to put back.
type files struct{}

func (files) Contents(context.Context, string) (map[string]string, error) {
	return nil, errors.New("no git")
}

func (files) Modified(context.Context, string) ([]string, error) { return nil, errors.New("no git") }

func (files) Restore(context.Context, string, []string) error { return errors.New("no git") }

func (files) Save(context.Context, string, []string) (map[string]string, error) {
	return nil, errors.New("no git")
}

// strays finds what a run left by the file of its mark, in which a line writes the pids of what it
// takes out of its group, and notes every mark it gives and every one it is asked to kill. A pid
// written ~pid escapes the first kill that finds it, as a process forked while it ran.
type strays struct {
	dir    string
	mu     sync.Mutex
	events []string
	// found counts the kills that found each pid; killed are the pids it killed.
	found  map[int]int
	killed map[int]bool
}

func (s *strays) Marker() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	marker := "COLONY_RUN=" + hex.EncodeToString(b)
	s.note("mark " + marker)
	return marker
}

// Kill kills what carries marker, and says how many it found: none once all were killed.
func (s *strays) Kill(marker string) int {
	s.note("kill " + marker)
	data, _ := os.ReadFile(filepath.Join(s.dir, strings.TrimPrefix(marker, "COLONY_RUN="))) //nolint:gosec // a file of the test
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.found == nil {
		s.found, s.killed = map[int]int{}, map[int]bool{}
	}
	n := 0
	for field := range strings.FieldsSeq(string(data)) {
		escapes := strings.HasPrefix(field, "~")
		pid, err := strconv.Atoi(strings.TrimPrefix(field, "~"))
		if err != nil || s.killed[pid] {
			continue
		}
		n++
		if s.found[pid]++; escapes && s.found[pid] == 1 {
			continue
		}
		s.killed[pid] = true
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	return n
}

func (s *strays) note(event string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

// noted are the marks given and killed, in order.
func (s *strays) noted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

// markers are the marks given, in order.
func (s *strays) markers() []string {
	var markers []string
	for _, e := range s.noted() {
		if marker, ok := strings.CutPrefix(e, "mark "); ok {
			markers = append(markers, marker)
		}
	}
	return markers
}

// stray is the line that takes a process out of the group of its run, found by its mark alone;
// escaping, one that escapes the first kill finding it.
const (
	stray    = `set -m; sleep 300 & echo $! >> "$STRAYS/$COLONY_RUN"; set +m; `
	escaping = `set -m; sleep 300 & echo "~$!" >> "$STRAYS/$COLONY_RUN"; set +m; `
)

// strayPids are the processes the runs left out of their group, by their marks.
func (s *strays) strayPids() []int {
	entries, _ := os.ReadDir(s.dir)
	var all []int
	for _, e := range entries {
		all = append(all, pids(filepath.Join(s.dir, e.Name()))...)
	}
	return all
}

// pids reads the pids written in a file, one a line.
func pids(path string) []int {
	data, err := os.ReadFile(path) //nolint:gosec // a file of the test
	if err != nil {
		return nil
	}
	var all []int
	for field := range strings.FieldsSeq(string(data)) {
		if pid, err := strconv.Atoi(strings.TrimPrefix(field, "~")); err == nil {
			all = append(all, pid)
		}
	}
	return all
}

// gone says whether every process of pids has ended.
func gone(all []int) bool {
	for _, pid := range all {
		if syscall.Kill(pid, 0) == nil {
			return false
		}
	}
	return true
}

// clock is the time of the test: the time of the Mac, moved on when the test says.
type clock struct {
	mu    sync.Mutex
	ahead time.Duration
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.ahead)
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ahead += d
}

// environments are the environments the test made, and the dependencies of each.
type environments struct {
	mu   sync.Mutex
	envs map[string]environment
	err  error
}

type environment struct {
	env  proc.Environment
	deps []proc.Dependency
}

func (e *environments) add(env run.Environment, f *colonyfile.File, deps ...proc.Dependency) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.envs == nil {
		e.envs = map[string]environment{}
	}
	e.envs[env.Name] = environment{env: proc.Environment{Run: env, File: f}, deps: deps}
}

func (e *environments) Environment(_ context.Context, name string) (proc.Environment, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	found, ok := e.envs[name]
	if !ok {
		return proc.Environment{}, fmt.Errorf("no environment %s", name)
	}
	return found.env, nil
}

// Dependencies gives the dependencies f names the environment holds a worktree of, as the registry
// does: one it holds none of is an error.
func (e *environments) Dependencies(_ context.Context, name string, f *colonyfile.File) ([]proc.Dependency, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return nil, e.err
	}
	var deps []proc.Dependency
	for repo := range f.Depends {
		i := slices.IndexFunc(e.envs[name].deps, func(d proc.Dependency) bool { return d.Name == repo })
		if i < 0 {
			return nil, fmt.Errorf("INVALID_DEPENDENCY: %s holds no worktree of %s", name, repo)
		}
		deps = append(deps, e.envs[name].deps[i])
	}
	return deps, nil
}

type fixture struct {
	sup    *proc.Supervisor
	runner *run.Runner
	env    run.Environment
	file   *colonyfile.File
	q      *queue.Queue
	paths  machine.Paths
	strays *strays
	clock  *clock
	envs   *environments
}

// newFixture is a supervisor of the environment task_1 of acme/api, whose colony.yaml declares the
// processes given, on a Mac of 4 cores and 8g.
func newFixture(t *testing.T, processes map[string]colonyfile.Process) fixture {
	t.Helper()
	paths := machine.Paths{Root: t.TempDir()}
	worktree := folder(paths, "api", "envs")
	require.NoError(t, os.MkdirAll(worktree, 0o750))
	binary, err := os.Executable()
	require.NoError(t, err)
	s := &strays{dir: t.TempDir()}
	c := &clock{}
	q := queue.New(queue.Budget{CPU: 4, Memory: 8 * gb}, c.now)
	runner := &run.Runner{
		Queue:       q,
		Paths:       paths,
		Environ:     userEnv{"PATH=/usr/bin:/bin", "LC_ALL=C", "STRAYS=" + s.dir, "SERVER=" + binary},
		Toolchains:  toolchains{},
		Confinement: none.New(),
		Files:       files{},
		Strays:      s,
		Now:         c.now,
	}
	envs := &environments{}
	sup := &proc.Supervisor{
		Runner: runner, Queue: q, Confinement: none.New(), Strays: s, Environments: envs,
		// A probe has the time of a busy Mac to answer: the tests of a process never ready move the
		// clock past it themselves.
		Interval: 20 * time.Millisecond, ReadyWithin: proc.ReadyWithin,
		Now: c.now, Log: zerolog.Nop(),
	}
	env := run.Environment{Name: "task_1", Repo: "acme/api", Worktree: worktree, Ports: map[string]int{"http": freePort(t)}}
	f := &colonyfile.File{Processes: processes, Ports: []string{"http"}}
	envs.add(env, f)
	t.Cleanup(func() { sup.StopAll() })
	return fixture{sup: sup, runner: runner, env: env, file: f, q: q, paths: paths, strays: s, clock: c, envs: envs}
}

// state is the state of a process of task_1.
func (f fixture) state(name string) string {
	for _, st := range f.sup.Ps("task_1") {
		if st.Name == name {
			return st.State
		}
	}
	return ""
}

// logOf is the log of a process of task_1, empty until it has one.
func (f fixture) logOf(name string) string {
	data, _ := os.ReadFile(filepath.Join(folder(f.paths, "api", "logs"), name+".log")) //nolint:gosec // a log of the test
	return string(data)
}

// folder is the folder kind (envs, logs) of task_1 in the repository acme/<repo>.
func folder(paths machine.Paths, repo, kind string) string {
	return filepath.Join(paths.Repos(), "acme", repo, kind, "task_1")
}

// waitFor bounds the waits of the tests for what a busy Mac does in a few seconds at most.
const waitFor = time.Minute
