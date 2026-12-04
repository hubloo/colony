package transport_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/transport"
	"github.com/hubloo/colony/internal/transport/unixsocket"
)

// noShutdown is the shutdowner of a test that never expects a shutdown.
type noShutdown struct{}

func (noShutdown) Shutdown(...fx.ShutdownOption) error { return errors.New("unexpected shutdown") }

func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "col")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func client(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
}

func get(t *testing.T, path string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://colony/", nil)
	require.NoError(t, err)
	return client(path).Do(req)
}

// syncBuffer is a buffer the server and the test write and read at once.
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

func TestServeAnswersOnTheTransportUntilStopped(t *testing.T) {
	path := filepath.Join(shortDir(t), "c.sock")
	lc := fxtest.NewLifecycle(t)
	var logs syncBuffer

	transport.Serve(lc, noShutdown{}, unixsocket.New(path), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "pong")
	}), zerolog.New(&logs))
	lc.RequireStart()

	resp, err := get(t, path)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "pong", string(body))
	assert.Contains(t, logs.String(), `"message":"listening"`)
	assert.Contains(t, logs.String(), `"address":"unix:`+path+`"`)

	lc.RequireStop()
	_, err = get(t, path)
	require.Error(t, err, "nothing answers once stopped")
}

func TestServeFailsToStartWhenTheTransportCannotListen(t *testing.T) {
	path := filepath.Join(shortDir(t), "c.sock")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	lc := fxtest.NewLifecycle(t)

	transport.Serve(lc, noShutdown{}, unixsocket.New(path), http.NotFoundHandler(), zerolog.Nop())

	require.ErrorContains(t, lc.Start(t.Context()), "listen on unix:"+path)
}

func TestStoppingEndsTheStreams(t *testing.T) {
	path := filepath.Join(shortDir(t), "c.sock")
	lc := fxtest.NewLifecycle(t)
	streaming := make(chan struct{})
	transport.Serve(lc, noShutdown{}, unixsocket.New(path), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "open\n")
		_ = http.NewResponseController(w).Flush()
		close(streaming)
		<-r.Context().Done()
	}), zerolog.Nop())
	lc.RequireStart()
	resp, err := get(t, path)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	<-streaming

	stopCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	require.NoError(t, lc.Stop(stopCtx), "the stream does not hold the stop back")

	rest, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "open\n", string(rest))
}

// failingTransport opens a listener that fails at its first Accept.
type failingTransport struct{}

func (failingTransport) Listen(context.Context) (net.Listener, error) { return failingListener{}, nil }
func (failingTransport) Address() string                              { return "failing" }

type failingListener struct{}

func (failingListener) Accept() (net.Conn, error) { return nil, errors.New("broken") }
func (failingListener) Close() error              { return nil }
func (failingListener) Addr() net.Addr            { return &net.UnixAddr{Name: "failing", Net: "unix"} }

// recordingShutdown records the shutdown the server asks for.
type recordingShutdown chan fx.ShutdownOption

func (r recordingShutdown) Shutdown(opts ...fx.ShutdownOption) error {
	for _, opt := range opts {
		r <- opt
	}
	return errors.New("cannot shut down")
}

func TestAServerThatFailsShutsTheServiceDown(t *testing.T) {
	lc := fxtest.NewLifecycle(t)
	shutdowns := make(recordingShutdown, 1)
	var logs syncBuffer

	transport.Serve(lc, shutdowns, failingTransport{}, http.NotFoundHandler(), zerolog.New(&logs))
	lc.RequireStart()
	defer lc.RequireStop()

	select {
	case opt := <-shutdowns:
		assert.Equal(t, fx.ExitCode(transport.ServeExitCode), opt)
	case <-time.After(10 * time.Second):
		require.Fail(t, "the service was never shut down")
	}
	assert.Eventually(t, func() bool {
		return bytes.Contains([]byte(logs.String()), []byte("shut down after the server failed"))
	}, 10*time.Second, time.Millisecond)
	assert.Contains(t, logs.String(), `"error":"broken"`)
}

func TestTheReportsOfTheServerGoToTheLogs(t *testing.T) {
	path := filepath.Join(shortDir(t), "c.sock")
	lc := fxtest.NewLifecycle(t)
	var logs syncBuffer
	transport.Serve(lc, noShutdown{}, unixsocket.New(path), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("broken handler")
	}), zerolog.New(&logs))
	lc.RequireStart()
	defer lc.RequireStop()

	_, err := get(t, path)

	require.Error(t, err)
	assert.Contains(t, logs.String(), "the server reports")
	assert.Contains(t, logs.String(), "broken handler")
}
