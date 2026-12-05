package env_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	copycloner "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/git"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/gittest"
	"github.com/hubloo/colony/internal/git/user"
	"github.com/hubloo/colony/internal/machine"
)

const file = `version: 1
install:
  run: pnpm install --frozen-lockfile
  when: [pnpm-lock.yaml, patches/**]
  clone: [node_modules, missing]
ports: [http, metro]
commands:
  lint: { run: pnpm lint, cpu: 1, memory: 1g }
  check: [lint]
`

var repo = env.Repo{Owner: "acme", Name: "api"}

// gitIn runs git in dir, reading no configuration of the user.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return gittest.Exec(t, dir, args...)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	gittest.Write(t, path, content)
}

// commit commits every change of dir.
func commit(t *testing.T, dir, message string) {
	t.Helper()
	gitIn(t, dir, "add", "-A")
	gittest.Commit(t, dir, message)
}

// origin makes a repository with a colony.yaml, a lockfile and a branch feat/x.
func origin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "--quiet", "--initial-branch", "main")
	writeFile(t, filepath.Join(dir, "colony.yaml"), file)
	writeFile(t, filepath.Join(dir, "pnpm-lock.yaml"), "lock: 1\n")
	writeFile(t, filepath.Join(dir, "patches", "a.patch"), "patch\n")
	commit(t, dir, "first")
	gitIn(t, dir, "branch", "feat/x")
	// Pushes land on a branch that is not checked out.
	gitIn(t, dir, "config", "receive.denyCurrentBranch", "ignore")
	return dir
}

// manager returns a manager of a new root working with g.
func manager(t *testing.T, g git.Git) *env.Manager {
	t.Helper()
	root := machine.Paths{Root: t.TempDir()}
	return env.NewManager(root, files.NewRegistry(root.Registry()), g, copycloner.New(), user.NewIdentity(), user.NewCredentials())
}

// newManager returns a manager holding repo, added from a new origin, which it returns too.
func newManager(t *testing.T) (*env.Manager, string) {
	t.Helper()
	m := manager(t, gitcli.New())
	src := origin(t)
	require.NoError(t, m.AddRepo(t.Context(), repo, src, ""))
	return m, src
}

// failing runs git, except the commands starting with one of prefixes, which fail.
func failing(prefixes ...string) git.Git {
	return gitcli.NewWith(func(ctx context.Context, dir string, environ []string, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		for _, p := range prefixes {
			if strings.HasPrefix(line, p) {
				return nil, errors.New("git failed: " + line)
			}
		}
		return gitcli.Run(ctx, dir, environ, args...)
	})
}

// call is a git command a recorder saw.
type call struct {
	line    string
	environ []string
}

// recorder runs git and keeps every command it ran; before, when set, runs first.
type recorder struct {
	mu     sync.Mutex
	calls  []call
	before func(line string)
}

func (r *recorder) git() git.Git {
	return gitcli.NewWith(func(ctx context.Context, dir string, environ []string, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		r.mu.Lock()
		r.calls = append(r.calls, call{line: line, environ: environ})
		before := r.before
		r.mu.Unlock()
		if before != nil {
			before(line)
		}
		return gitcli.Run(ctx, dir, environ, args...)
	})
}

// lines are the commands starting with prefix the recorder saw.
func (r *recorder) lines(prefix string) []call {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []call
	for _, c := range r.calls {
		if strings.HasPrefix(c.line, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// reset forgets what the recorder saw.
func (r *recorder) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = nil
}

// lockFree fails the test unless the lock of the registry can be taken at once by another
// goroutine: no slow work holds it.
func lockFree(t *testing.T, r env.Registry) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		unlock, err := r.Lock()
		if err == nil {
			unlock()
		}
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the lock of the registry is held during slow work")
	}
}

// identity gives the settings of a person.
type identity map[string]string

func (i identity) Settings(context.Context, string) (map[string]string, error) { return i, nil }

// failingIdentity cannot tell who commits.
type failingIdentity struct{}

func (failingIdentity) Settings(context.Context, string) (map[string]string, error) {
	return nil, errors.New("no identity")
}

// credentials give variables to a fetch and keep the URLs they were asked for.
type credentials struct {
	mu      sync.Mutex
	asked   []string
	environ []string
	err     error
}

func (c *credentials) Environ(_ context.Context, url string) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, url)
	return c.environ, c.err
}

// runs records what removing an environment asks the run engine.
type runs struct {
	mu      sync.Mutex
	stopped []string
	removed []string
	err     error
}

func (r *runs) Stop(_ context.Context, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = append(r.stopped, name)
	return r.err
}

func (r *runs) OnRemove(_ context.Context, rec env.Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removed = append(r.removed, rec.Name)
}

// release is what removing an environment gave back.
type release struct {
	workspace string
	parts     []env.Provisioned
}

// services records what removing an environment releases.
type services struct {
	released []release
	err      error
	during   func()
}

func (s *services) Release(_ context.Context, workspace string, parts []env.Provisioned) error {
	s.released = append(s.released, release{workspace: workspace, parts: parts})
	if s.during != nil {
		s.during()
	}
	return s.err
}

// devices notes the environments whose devices go back, and when.
type devices struct {
	released []string
	err      error
	during   func()
}

func (d *devices) Release(_ context.Context, name string) error {
	d.released = append(d.released, name)
	if d.during != nil {
		d.during()
	}
	return d.err
}

// cloneFunc is a cloner of a test.
type cloneFunc func(ctx context.Context, src, dst string) error

func (f cloneFunc) Clone(ctx context.Context, src, dst string) error { return f(ctx, src, dst) }

// pathsOf are the folders of a repository under root.
func pathsOf(t *testing.T, root machine.Paths, r env.Repo) machine.RepoPaths {
	t.Helper()
	paths, err := env.PathsOf(root, r)
	require.NoError(t, err)
	return paths
}

// must is the path of a folder whose name a test writes valid.
func must(path string, err error) string {
	if err != nil {
		panic(err)
	}
	return path
}
