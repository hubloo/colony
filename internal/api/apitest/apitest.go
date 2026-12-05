// Package apitest serves the routes of the service in a test, as the service does: on the socket
// of a short temporary root, for the real client; the routes of given parts, or of a whole service
// of a temporary root.
package apitest

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/api"
	"github.com/hubloo/colony/internal/base"
	copycloner "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/confinement/none"
	"github.com/hubloo/colony/internal/env"
	registry "github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/event"
	"github.com/hubloo/colony/internal/event/memory"
	"github.com/hubloo/colony/internal/gc"
	"github.com/hubloo/colony/internal/generated"
	generatedfiles "github.com/hubloo/colony/internal/generated/files"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/gittest"
	"github.com/hubloo/colony/internal/git/user"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/results"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/strays"
	"github.com/hubloo/colony/internal/toolchain/userpath"
	worktreegit "github.com/hubloo/colony/internal/worktree/gitcli"
	"github.com/hubloo/colony/pkg/client"
)

// Serve serves the routes of p on the socket of a short temporary root until the end of the test,
// and returns a client of it, which never starts a service. A bus of the events is given when p
// has none.
func Serve(t *testing.T, p api.Params) *client.Client {
	t.Helper()
	if p.Events == nil {
		p.Events = memory.New(memory.Backlog)
	}
	return ServeHandler(t, api.New(p))
}

// ServeHandler serves handler as the service would, on the socket of a short temporary root until
// the end of the test, and returns a client of it, which never starts a service: a fake service.
func ServeHandler(t *testing.T, handler http.Handler) *client.Client {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "col")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	paths := client.Paths{Root: root}
	require.NoError(t, os.MkdirAll(paths.Dir(), 0o700))
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", paths.Socket())
	require.NoError(t, err)
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	c, err := client.New(client.Options{Root: root})
	require.NoError(t, err)
	t.Cleanup(c.Close)
	return c
}

// Service is a service of a temporary root, its parts wired as the service wires them, served for
// a test.
type Service struct {
	Client   *client.Client
	Paths    machine.Paths
	Envs     *env.Manager
	Runner   *run.Runner
	Queue    *queue.Queue
	Jobs     *jobs.Jobs
	Tracking *jobs.Tracking
	Base     *base.Keeper
	Cleanup  *gc.Collector
	Events   event.Bus
	// Mocks answers the mocks of the environments, on a port of the loopback of its own.
	Mocks *mock.Listener
	// Generated keeps the values generated for the environments.
	Generated generated.Store
	// Origin is the origin of the repository the root holds, Repo.
	Origin string
}

// Repo is the repository the root of a Service holds.
var Repo = env.Repo{Owner: "acme", Name: "api"}

// userEnv is the environment of a user, the same at every call.
type userEnv []string

func (u userEnv) Environ(context.Context) []string { return u }

// NewService serves a new root holding Repo, whose origin holds files, colony.yaml among them, on
// its default branch main. Its runs and passes stop at the end of the test.
func NewService(t *testing.T, files map[string]string) *Service {
	t.Helper()
	paths := machine.Paths{Root: t.TempDir()}
	src := t.TempDir()
	gittest.Exec(t, src, "init", "--quiet", "--initial-branch", "main")
	for name, content := range files {
		gittest.Write(t, filepath.Join(src, name), content)
	}
	gittest.Exec(t, src, "add", "-A")
	gittest.Commit(t, src, "first")

	envs := env.NewManager(paths, registry.NewRegistry(paths.Registry()), gitcli.New(), copycloner.New(), user.NewIdentity(), user.NewCredentials())
	require.NoError(t, envs.AddRepo(t.Context(), Repo, src, ""))
	q := queue.New(queue.Budget{CPU: 4, Memory: 8 << 30}, time.Now)
	runner := &run.Runner{
		Queue: q, Paths: paths, Environ: userEnv{"PATH=/usr/bin:/bin", "LC_ALL=C"}, Toolchains: userpath.New(),
		Confinement: none.New(), Files: worktreegit.New(), Strays: strays.NewMarks(paths.Root),
		Results: &results.Store{Dir: paths.Results()},
	}
	bus := memory.New(memory.Backlog)
	tracking := jobs.NewTracking(bus, nil)
	j := jobs.New(jobs.Options{Envs: envs, Registry: envs.Registry, Runner: runner, Paths: paths, Queue: q})
	envs.Runs = j
	envs.Created, envs.Removed = tracking.Created, tracking.Removed
	runner.Track = tracking.Track
	q.Watch(tracking.Watch)
	mocks, store := mocksOf(t, paths, envs)
	runner.Values = jobs.MockValues(jobs.Values(envs, store, nil, nil), envs.Registry, mocks)
	envs.Removed = jobs.Forgetting(envs.Removed, mocks, store, zerolog.Nop())
	keeper := base.New(envs, runner, zerolog.Nop())
	collector := &gc.Collector{Paths: paths, Envs: envs, Disk: gc.DiskOf(paths), Now: time.Now, Log: zerolog.Nop()}
	collector.Busy = gc.BusyOf(runner, time.Now)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = keeper.Close(ctx)
		_ = j.Close(ctx)
	})
	c := Serve(t, api.Params{
		Events: bus, Jobs: j, Queue: q, Envs: envs, Base: keeper, Cleanup: collector,
		Mocks: mocks, Generated: store,
	})
	return &Service{
		Client: c, Paths: paths, Envs: envs, Runner: runner, Queue: q, Jobs: j, Tracking: tracking,
		Base: keeper, Cleanup: collector, Events: bus, Origin: src,
		Mocks: mocks, Generated: store,
	}
}

// mocksOf answers the mocks of the environments of a root on a port of the loopback of its own,
// until the end of the test, and keeps their generated values in the root.
func mocksOf(t *testing.T, paths machine.Paths, envs *env.Manager) (*mock.Listener, generated.Store) {
	t.Helper()
	secret, err := mock.LoadSecret(paths.Colony())
	require.NoError(t, err)
	l, err := mock.NewListener("127.0.0.1:0", secret, mock.Registered(envs.Registry), zerolog.Nop())
	require.NoError(t, err)
	require.NoError(t, l.Start(t.Context()))
	t.Cleanup(func() { _ = l.Stop(context.Background()) })
	return l, generatedfiles.New(paths.Generated())
}
