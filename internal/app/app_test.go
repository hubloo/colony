package app_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/hubloo/colony/internal/app"
	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/event"
	"github.com/hubloo/colony/internal/event/eventtest"
	"github.com/hubloo/colony/internal/rootlock"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
	"github.com/hubloo/colony/pkg/version"
)

// shortRoot returns a root whose socket stays under the length limit of a Unix socket.
func shortRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "col")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// syncBuffer is a buffer the service and the test write and read at once.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// running is a service a test started, which stops at the end of the test.
type running struct {
	bus  event.Bus
	logs *syncBuffer
	stop func() error
}

// start runs the service of cfg until the end of the test and returns once it listens; its mocks
// on a port of their own unless cfg names one: the service of the Mac may hold the default.
func start(t *testing.T, cfg config.Config) *running {
	t.Helper()
	if cfg.MocksAddr == "" {
		cfg.MocksAddr = "127.0.0.1:0"
	}
	ctx, cancel := context.WithCancel(t.Context())
	logs := &syncBuffer{}
	started := make(chan struct{})
	done := make(chan error, 1)
	var bus event.Bus
	go func() {
		done <- app.Run(ctx, cfg, zerolog.New(logs), quick(), fx.Populate(&bus), fx.Invoke(func(lc fx.Lifecycle) {
			lc.Append(fx.StartHook(func() { close(started) }))
		}))
	}()
	select {
	case <-started:
	case err := <-done:
		cancel()
		require.NoError(t, err, "the service did not start")
	}
	var once sync.Once
	var stopErr error
	stop := func() error {
		once.Do(func() {
			cancel()
			stopErr = <-done
		})
		return stopErr
	}
	t.Cleanup(func() { _ = stop() })
	return &running{bus: bus, logs: logs, stop: stop}
}

func TestTheServiceAnswersOnTheSocketOfItsRoot(t *testing.T) {
	cfg := config.Config{Root: shortRoot(t)}
	service := start(t, cfg)
	c, err := client.New(client.Options{Root: cfg.Root})
	require.NoError(t, err)

	got, err := c.Version(t.Context())

	require.NoError(t, err)
	assert.Equal(t, version.Current().Version, got.GetVersion())
	assert.Equal(t, []string{client.APIVersion}, got.GetApiVersions())
	info, err := os.Stat(cfg.Paths().Socket())
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	assert.Contains(t, service.logs.String(), `"message":"listening"`)
}

// subscribe subscribes to the events of the service of c until the end of the test, or a bound a
// busy machine never reaches: a stream that never brings what the test waits for fails it.
func subscribe(t *testing.T, c *client.Client) *client.Events {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	events, err := c.Events(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = events.Close() })
	return events
}

// next returns the next event of events other than a snapshot of the queue, or the error that
// ended the stream: the measure of the Mac, which lands in the background once the service
// started, publishes one that may reach a subscriber before what the test waits for.
func next(events *client.Events) (*colonyv1.Event, error) {
	for {
		ev, err := events.Next()
		if err != nil || ev.GetQueueSnapshot() == nil {
			return ev, err
		}
	}
}

func TestTheEventsReachTheClientsOfTheService(t *testing.T) {
	cfg := config.Config{Root: shortRoot(t)}
	service := start(t, cfg)
	c, err := client.New(client.Options{Root: cfg.Root})
	require.NoError(t, err)
	first, second := subscribe(t, c), subscribe(t, c)

	service.bus.Publish(eventtest.Event(7))

	for _, events := range []*client.Events{first, second} {
		got, err := next(events)
		require.NoError(t, err)
		assert.Equal(t, "run-7", got.GetRunStarted().GetRun().GetId())
		assert.Equal(t, version.Current().Version, events.Hello.GetVersion())
	}
}

func TestStoppingTheServiceEndsItsStreams(t *testing.T) {
	cfg := config.Config{Root: shortRoot(t)}
	service := start(t, cfg)
	c, err := client.New(client.Options{Root: cfg.Root})
	require.NoError(t, err)
	events := subscribe(t, c)

	require.NoError(t, service.stop())

	_, err = next(events)
	require.ErrorIs(t, err, client.ErrServiceLost)
	assert.Contains(t, service.logs.String(), `"message":"stopped"`)
	_, err = os.Stat(cfg.Paths().Socket())
	require.ErrorIs(t, err, os.ErrNotExist, "the socket goes with the service")
}

func TestASecondServiceOnTheRootIsRefused(t *testing.T) {
	cfg := config.Config{Root: shortRoot(t)}
	start(t, cfg)

	err := app.Run(t.Context(), cfg, zerolog.Nop(), quick())

	require.ErrorIs(t, err, rootlock.ErrServiceRunning)
	exit, ok := errors.AsType[*cli.ExitError](err)
	require.True(t, ok)
	assert.Equal(t, cli.ExitRefused, exit.Code)
	assert.Equal(t, "another colony service (pid "+strconv.Itoa(os.Getpid())+") is running on "+cfg.Root+": SERVICE_RUNNING", err.Error())
}

func TestTheServiceReplacesTheSocketOfOneThatDied(t *testing.T) {
	cfg := config.Config{Root: shortRoot(t)}
	require.NoError(t, os.MkdirAll(cfg.Paths().Dir(), 0o700))
	stale, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", cfg.Paths().Socket())
	require.NoError(t, err)
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	require.NoError(t, stale.Close())

	start(t, cfg)

	c, err := client.New(client.Options{Root: cfg.Root})
	require.NoError(t, err)
	_, err = c.Version(t.Context())
	require.NoError(t, err)
}

func TestTheServiceFailsToStartWhereItCannotListen(t *testing.T) {
	cfg := config.Config{Root: shortRoot(t), MocksAddr: "127.0.0.1:0"}
	require.NoError(t, os.MkdirAll(cfg.Paths().Socket(), 0o700))

	err := app.Run(t.Context(), cfg, zerolog.Nop(), quick())

	require.ErrorContains(t, err, "start the service")
}

func TestAModuleThatShutsTheServiceDownFailsIt(t *testing.T) {
	cfg := config.Config{Root: shortRoot(t), MocksAddr: "127.0.0.1:0"}

	err := app.Run(t.Context(), cfg, zerolog.Nop(), quick(), fx.Invoke(func(lc fx.Lifecycle, s fx.Shutdowner) {
		lc.Append(fx.StartHook(func() error { return s.Shutdown(fx.ExitCode(3)) }))
	}))

	require.ErrorIs(t, err, app.ErrServiceFailed)
	require.ErrorContains(t, err, "exit code 3")
}

func TestServeRunsTheServiceOfTheRootUntilInterrupted(t *testing.T) {
	root := shortRoot(t)
	t.Setenv("COLONY_ROOT", root)
	t.Setenv("COLONY_LOG_LEVEL", "info")
	t.Setenv("COLONY_MOCKS_ADDR", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(t.Context())
	logs := &syncBuffer{}
	done := make(chan int, 1)
	program := cli.Program{Name: "colony", Commands: []*cobra.Command{app.ServeCommand(logs)}}

	go func() { done <- program.Execute(ctx, []string{"serve"}, &bytes.Buffer{}, &bytes.Buffer{}) }()
	c, err := client.New(client.Options{Root: root})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		_, err := c.Version(t.Context())
		return err == nil
	}, 10*time.Second, 10*time.Millisecond, "the service never answered")
	cancel()

	select {
	case code := <-done:
		assert.Equal(t, 0, code)
	case <-time.After(10 * time.Second):
		require.Fail(t, "the service did not stop")
	}
	assert.Contains(t, logs.String(), `"message":"starting"`)
	assert.Contains(t, logs.String(), `"root":"`+root+`"`)
}

func TestServeRefusesABadConfiguration(t *testing.T) {
	t.Setenv("COLONY_ROOT", "relative")
	var errOut bytes.Buffer

	code := cli.Program{Name: "colony", Commands: []*cobra.Command{app.ServeCommand(&bytes.Buffer{})}}.
		Execute(t.Context(), []string{"serve"}, &bytes.Buffer{}, &errOut)

	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, errOut.String(), "INVALID_ROOT")
}

func TestServeRefusesAnUnknownLogLevel(t *testing.T) {
	t.Setenv("COLONY_ROOT", shortRoot(t))
	t.Setenv("COLONY_LOG_LEVEL", "loud")
	var errOut bytes.Buffer

	code := cli.Program{Name: "colony", Commands: []*cobra.Command{app.ServeCommand(&bytes.Buffer{})}}.
		Execute(t.Context(), []string{"serve"}, &bytes.Buffer{}, &errOut)

	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, errOut.String(), `parse the log level "loud"`)
}

func TestVersionTellsTheServiceThatRuns(t *testing.T) {
	root := shortRoot(t)
	t.Setenv("COLONY_ROOT", root)
	start(t, config.Config{Root: root})

	components, err := app.Components(t.Context())

	require.NoError(t, err)
	assert.Equal(t, []cli.Component{{Name: "service", Version: cli.Describe(version.Current()) + ", API v1"}}, components)
}

func TestVersionSaysWhenTheServiceDoesNotRun(t *testing.T) {
	root := shortRoot(t)
	t.Setenv("COLONY_ROOT", root)

	components, err := app.Components(t.Context())

	require.NoError(t, err)
	assert.Equal(t, []cli.Component{{Name: "service", Version: "not running"}}, components)
	_, err = os.Stat(filepath.Join(root, "colony"))
	require.ErrorIs(t, err, os.ErrNotExist, "colony version starts nothing")
}

// fake serves handler on the socket of root until the end of the test, as a service of another
// version would.
func fake(t *testing.T, root string, handler http.HandlerFunc) {
	t.Helper()
	paths := client.Paths{Root: root}
	require.NoError(t, os.MkdirAll(paths.Dir(), 0o700))
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", paths.Socket())
	require.NoError(t, err)
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

func TestVersionTellsAServiceOfAnotherAPI(t *testing.T) {
	root := shortRoot(t)
	t.Setenv("COLONY_ROOT", root)
	fake(t, root, func(w http.ResponseWriter, _ *http.Request) {
		body, _ := protojson.Marshal(&colonyv1.GetVersionResponse{Version: "v9.0.0", Go: "go1.99", ApiVersions: []string{"v9"}})
		_, _ = w.Write(body)
	})

	components, err := app.Components(t.Context())

	require.NoError(t, err)
	assert.Equal(t, []cli.Component{{Name: "service", Version: "v9.0.0 (go1.99), API v9 (this colony speaks API v1)"}}, components)
}

func TestVersionTellsAServiceOfNoAPI(t *testing.T) {
	root := shortRoot(t)
	t.Setenv("COLONY_ROOT", root)
	fake(t, root, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"version":"v0.0.1","go":"go1.99"}`))
	})

	components, err := app.Components(t.Context())

	require.NoError(t, err)
	assert.Equal(t, []cli.Component{{Name: "service", Version: "v0.0.1 (go1.99), API none (this colony speaks API v1)"}}, components)
}

func TestVersionFailsOnAServiceThatFails(t *testing.T) {
	root := shortRoot(t)
	t.Setenv("COLONY_ROOT", root)
	fake(t, root, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})

	_, err := app.Components(t.Context())

	require.ErrorContains(t, err, "ask the service its version")
}

func TestVersionFailsOnABadConfiguration(t *testing.T) {
	t.Setenv("COLONY_ROOT", "relative")

	_, err := app.Components(t.Context())

	require.ErrorIs(t, err, client.ErrInvalidRoot)
}
