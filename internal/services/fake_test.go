package services_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/services"
)

// fakeContainers records what it is asked as lines ("up shop", "exec shop db psql …") and answers
// them from outputs, by a part of the line.
type fakeContainers struct {
	mu       sync.Mutex
	calls    []string
	outputs  map[string]string
	failures map[string]bool
	projects []services.Project
	// hold, when a line holds one of its keys, waits until the channel is closed.
	hold map[string]chan struct{}
	// entered receives the lines held, once they wait.
	entered chan string
	// answer, when set, answers the lines it knows before outputs does.
	answer func(line string) (out string, known bool, err error)
}

func (c *fakeContainers) do(ctx context.Context, line string) (string, error) {
	c.mu.Lock()
	c.calls = append(c.calls, line)
	var wait chan struct{}
	for part, ch := range c.hold {
		if strings.Contains(line, part) {
			wait = ch
		}
	}
	entered := c.entered
	c.mu.Unlock()
	if wait != nil {
		if entered != nil {
			entered <- line
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for part := range c.failures {
		if strings.Contains(line, part) {
			return "", errors.New("failed: " + line)
		}
	}
	if c.answer != nil {
		if out, known, err := c.answer(line); known {
			return out, err
		}
	}
	for part, out := range c.outputs {
		if strings.Contains(line, part) {
			return out, nil
		}
	}
	return "", nil
}

func (c *fakeContainers) Up(ctx context.Context, p services.Project) error {
	c.mu.Lock()
	c.projects = append(c.projects, p)
	c.mu.Unlock()
	_, err := c.do(ctx, "up "+p.Workspace)
	return err
}

func (c *fakeContainers) Restarting(ctx context.Context, p services.Project) ([]string, error) {
	out, err := c.do(ctx, "restarting "+p.Workspace)
	return strings.Fields(out), err
}

func (c *fakeContainers) Renew(ctx context.Context, p services.Project, names []string) error {
	_, err := c.do(ctx, "renew "+p.Workspace+" "+strings.Join(names, " "))
	return err
}

func (c *fakeContainers) Exec(ctx context.Context, workspace, container string, args ...string) (string, error) {
	return c.do(ctx, "exec "+workspace+" "+container+" "+strings.Join(args, " "))
}

func (c *fakeContainers) Copy(ctx context.Context, workspace, container, src, dst string) error {
	_, err := c.do(ctx, "cp "+workspace+" "+src+" "+container+":"+dst)
	return err
}

func (c *fakeContainers) Down(ctx context.Context, workspace string) error {
	_, err := c.do(ctx, "down "+workspace)
	return err
}

func (c *fakeContainers) called(part string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, line := range c.calls {
		if strings.Contains(line, part) {
			n++
		}
	}
	return n
}

func (c *fakeContainers) set(part, out string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.outputs == nil {
		c.outputs = map[string]string{}
	}
	c.outputs[part] = out
}

func (c *fakeContainers) fail(part string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failures = map[string]bool{part: true}
}

func (c *fakeContainers) lastProject() services.Project {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.projects[len(c.projects)-1]
}

// files gives the same colony.yaml for every workspace, as the default branch of acme/api.
type files struct {
	mu  sync.Mutex
	f   *colonyfile.File
	err error
}

func (w *files) Files(context.Context, string) (map[string]*colonyfile.File, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return nil, w.err
	}
	return map[string]*colonyfile.File{"acme/api": w.f}, nil
}

// The manager of the environments keeps the parts on their records, and removing one gives them
// back through the services.
var (
	_ services.Records = (*env.Manager)(nil)
	_ env.Services     = services.Services(nil)
)

// records keeps the parts each environment was given, in order, as the registry does.
type records struct {
	mu    sync.Mutex
	parts map[string][]services.Part
	err   error
}

func (r *records) Held(_ context.Context, env string) ([]services.Part, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return nil, r.err
	}
	return slices.Clone(r.parts[env]), nil
}

func (r *records) Provisioned(_ context.Context, env string, parts []services.Part) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	if r.parts == nil {
		r.parts = map[string][]services.Part{}
	}
	for _, p := range parts {
		if !slices.Contains(r.parts[env], p) {
			r.parts[env] = append(r.parts[env], p)
		}
	}
	return nil
}

// held are the parts of task_1, the environment of the tests.
func (r *records) held() []services.Part {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.parts["task_1"])
}

// options are the services of a root of the test on c, for a workspace whose repository declares f,
// their Mailpit holding no mail, their Garage emptying any bucket.
func options(t *testing.T, c *fakeContainers, f *colonyfile.File) (services.Options, *records) {
	t.Helper()
	r := &records{}
	return services.Options{
		Paths: machine.Paths{Root: t.TempDir()}, Containers: c, Workspaces: &files{f: f}, Records: r,
		HTTP: (&mailpit{none: true}).client(t), Empty: (&emptied{}).empty, SampleEvery: time.Microsecond,
	}, r
}

func newServices(t *testing.T, c *fakeContainers, f *colonyfile.File) services.Services {
	t.Helper()
	o, _ := options(t, c, f)
	return services.New(o)
}

// folderOf is the folder of a workspace of s.
func folderOf(t *testing.T, s services.Services, workspace string) string {
	t.Helper()
	folder, err := s.Folder(workspace)
	require.NoError(t, err)
	return folder
}
