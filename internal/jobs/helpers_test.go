package jobs_test

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	copycloner "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/confinement/none"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/event"
	"github.com/hubloo/colony/internal/event/memory"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/gittest"
	"github.com/hubloo/colony/internal/git/user"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/resultkey"
	"github.com/hubloo/colony/internal/results"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/strays"
	"github.com/hubloo/colony/internal/toolchain/userpath"
	worktreegit "github.com/hubloo/colony/internal/worktree/gitcli"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

const gb = 1 << 30

var repo = env.Repo{Owner: "acme", Name: "api"}

// userEnv is the environment of a user, the same at every call.
type userEnv []string

func (u userEnv) Environ(context.Context) []string { return u }

// stack is the run engine, the environments and the jobs of a root, as the service wires them,
// with a repository acme/api whose origin holds a colony.yaml.
type stack struct {
	paths    machine.Paths
	envs     *env.Manager
	runner   *run.Runner
	queue    *queue.Queue
	jobs     *jobs.Jobs
	tracking *jobs.Tracking
	events   *recorded
	origin   string
}

// newStack makes a root whose acme/api has file as its colony.yaml, with files more, and the jobs
// of a service on it, stopped at the end of the test.
func newStack(t *testing.T, file string, more map[string]string) *stack {
	t.Helper()
	paths := machine.Paths{Root: t.TempDir()}
	src := t.TempDir()
	gittest.Exec(t, src, "init", "--quiet", "--initial-branch", "main")
	gittest.Write(t, filepath.Join(src, "colony.yaml"), file)
	for name, content := range more {
		gittest.Write(t, filepath.Join(src, name), content)
	}
	gittest.Exec(t, src, "add", "-A")
	gittest.Commit(t, src, "first")
	gittest.Exec(t, src, "config", "receive.denyCurrentBranch", "ignore")

	envs := env.NewManager(paths, files.NewRegistry(paths.Registry()), gitcli.New(), copycloner.New(), user.NewIdentity(), user.NewCredentials())
	require.NoError(t, envs.AddRepo(t.Context(), repo, src, ""))
	q := queue.New(queue.Budget{CPU: 4, Memory: 8 * gb}, time.Now)
	secret, err := resultkey.LoadSecret(paths.Colony())
	require.NoError(t, err)
	runner := &run.Runner{
		Queue: q, Paths: paths, Environ: userEnv{"PATH=/usr/bin:/bin", "LC_ALL=C"}, Toolchains: userpath.New(),
		Confinement: none.New(), Files: worktreegit.New(), Strays: strays.NewMarks(paths.Root),
		Results: &results.Store{Dir: paths.Results()}, Secret: secret,
	}
	events := &recorded{Bus: memory.New(memory.Backlog)}
	tracking := jobs.NewTracking(events, nil)
	j := jobs.New(jobs.Options{Envs: envs, Registry: envs.Registry, Runner: runner, Paths: paths, Queue: q, Log: zerolog.Nop()})
	envs.Runs = j
	envs.Created, envs.Removed = tracking.Created, tracking.Removed
	runner.Track = tracking.Track
	q.Watch(tracking.Watch)
	runner.Changed = func(ctx context.Context, e run.Environment) ([]string, error) {
		return envs.Changed(ctx, env.Checkout{Path: e.Worktree, Base: e.Base})
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = j.Close(ctx)
	})
	return &stack{paths: paths, envs: envs, runner: runner, queue: q, jobs: j, tracking: tracking, events: events, origin: src}
}

// env makes an environment of acme/api and returns its worktree.
func (s *stack) env(t *testing.T, name string) string {
	t.Helper()
	rec, err := s.envs.New(t.Context(), env.Request{Name: name, Repo: repo})
	require.NoError(t, err)
	return rec.Checkouts[0].Path
}

// followed is what a follow of a job gave: its output, its end, and how it ended.
type followed struct {
	out  string
	end  *jobs.End
	how  jobs.Followed
	sent int
}

func follow(t *testing.T, job *jobs.Job, wait time.Duration) followed {
	t.Helper()
	var f followed
	var out strings.Builder
	f.how, _ = job.Follow(t.Context(), jobs.FromLast, func(frame jobs.Frame) error {
		f.sent++
		if frame.End != nil {
			f.end = frame.End
			return nil
		}
		out.WriteString(frame.Output)
		return nil
	}, wait)
	f.out = out.String()
	return f
}

// runToEnd runs a command from a folder and follows it to its end.
func (s *stack) runToEnd(t *testing.T, folder, command string, args ...string) followed {
	t.Helper()
	job, err := s.jobs.Run(jobs.Request{Folder: folder, Command: command, Args: args})
	require.NoError(t, err)
	f := follow(t, job, 60*time.Second)
	require.Equal(t, jobs.Ended, f.how, f.out)
	return f
}

// recorded is a bus that keeps what is published, and publishes it.
type recorded struct {
	event.Bus
	mu     sync.Mutex
	events []*colonyv1.Event
}

func (r *recorded) Publish(ev *colonyv1.Event) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
	r.Bus.Publish(ev)
}

// lines are the events published, one line each, the snapshots of the queue left out.
func (r *recorded) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, ev := range r.events {
		switch kind := ev.GetKind().(type) {
		case *colonyv1.Event_RunQueued:
			out = append(out, "queued "+kind.RunQueued.GetRun().GetEnvironment()+" "+kind.RunQueued.GetRun().GetCommand())
		case *colonyv1.Event_RunStarted:
			out = append(out, "started "+kind.RunStarted.GetRun().GetEnvironment()+" "+kind.RunStarted.GetRun().GetCommand())
		case *colonyv1.Event_RunEnded:
			out = append(out, "ended "+kind.RunEnded.GetRun().GetEnvironment()+" "+kind.RunEnded.GetRun().GetCommand()+" "+kind.RunEnded.GetOutcome().String())
		case *colonyv1.Event_EnvironmentCreated:
			out = append(out, "created "+kind.EnvironmentCreated.GetEnvironment().GetName())
		case *colonyv1.Event_EnvironmentRemoved:
			out = append(out, "removed "+kind.EnvironmentRemoved.GetEnvironment().GetName())
		}
	}
	return out
}

// snapshots are the snapshots of the queue published.
func (r *recorded) snapshots() []*colonyv1.QueueSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*colonyv1.QueueSnapshot
	for _, ev := range r.events {
		if s := ev.GetQueueSnapshot(); s != nil {
			out = append(out, s)
		}
	}
	return out
}

func colonyfileCommand() colonyfile.Command {
	return colonyfile.Command{Run: "true", CPU: 1, Memory: gb}
}
