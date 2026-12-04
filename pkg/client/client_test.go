package client_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// shortRoot returns a root whose socket stays under the length limit of a Unix socket.
func shortRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "col")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// fake serves handler on the socket of root until the end of the test, as a service would.
func fake(t *testing.T, root string, handler http.Handler) {
	t.Helper()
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
}

func write(w http.ResponseWriter, msg proto.Message) {
	body, _ := protojson.Marshal(msg)
	_, _ = w.Write(append(body, '\n'))
	_ = http.NewResponseController(w).Flush()
}

func versionOf(apis ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		write(w, &colonyv1.GetVersionResponse{Version: "v1.2.3", Commit: "abc1234", Go: "go1.27.1", ApiVersions: apis})
	}
}

func newClient(t *testing.T, root string) *client.Client {
	t.Helper()
	c, err := client.New(client.Options{Root: root})
	require.NoError(t, err)
	return c
}

func TestNewRefusesARootTheServiceCannotLiveIn(t *testing.T) {
	for _, root := range []string{"relative", "/tmp/with space", "/tmp/" + strings.Repeat("r", 100)} {
		_, err := client.New(client.Options{Root: root})

		require.ErrorIs(t, err, client.ErrInvalidRoot, root)
	}
}

func TestNewTakesTheColonyFolderOfTheHomeByDefault(t *testing.T) {
	t.Setenv("HOME", "/Users/you")

	c, err := client.New(client.Options{})

	require.NoError(t, err)
	assert.Equal(t, "/Users/you/.colony", c.Paths().Root)
	assert.Equal(t, "/Users/you/.colony/colony/colony.sock", c.Paths().Socket())
	assert.Equal(t, "/Users/you/.colony/colony/colony.lock", c.Paths().Lock())
	assert.Equal(t, "/Users/you/.colony/colony/start.lock", c.Paths().StartLock())
	assert.Equal(t, "/Users/you/.colony/colony/colony.log", c.Paths().Log())
}

func TestNewFailsWithoutAHome(t *testing.T) {
	t.Setenv("HOME", "")

	_, err := client.New(client.Options{})

	require.ErrorContains(t, err, "find the home folder")
}

func TestVersionReadsTheService(t *testing.T) {
	root := shortRoot(t)
	fake(t, root, versionOf("v1"))

	got, err := newClient(t, root).Version(t.Context())

	require.NoError(t, err)
	assert.Equal(t, "v1.2.3", got.GetVersion())
	assert.Equal(t, "abc1234", got.GetCommit())
}

func TestVersionRefusesAnAPIItDoesNotKnow(t *testing.T) {
	root := shortRoot(t)
	fake(t, root, versionOf("v2", "v3"))

	got, err := newClient(t, root).Version(t.Context())

	require.ErrorIs(t, err, client.ErrIncompatibleAPI)
	assert.Equal(t, "v1.2.3", got.GetVersion(), "the version comes with the refusal")
	assert.Equal(t, "INCOMPATIBLE_API: the service on "+client.Paths{Root: root}.Socket()+
		" runs colony v1.2.3, which serves the API v2, v3, and this client speaks v1: update the older of the two", err.Error())
}

func TestVersionRefusesAServiceOfNoAPI(t *testing.T) {
	root := shortRoot(t)
	fake(t, root, versionOf())

	_, err := newClient(t, root).Version(t.Context())

	require.ErrorIs(t, err, client.ErrIncompatibleAPI)
	require.ErrorContains(t, err, "serves the API of no version")
}

func TestVersionRefusesAServiceThatDoesNotTellIt(t *testing.T) {
	root := shortRoot(t)
	fake(t, root, http.NotFoundHandler())

	_, err := newClient(t, root).Version(t.Context())

	require.ErrorIs(t, err, client.ErrIncompatibleAPI)
	require.ErrorContains(t, err, "does not tell its version")
}

func TestAnErrorOfTheServiceComesWithItsCode(t *testing.T) {
	root := shortRoot(t)
	fake(t, root, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		write(w, &colonyv1.Error{Code: "BUSY", Message: "come back later"})
	}))

	_, err := newClient(t, root).Version(t.Context())

	apiErr, ok := errors.AsType[*client.APIError](err)
	require.True(t, ok, err)
	assert.Equal(t, &client.APIError{Status: http.StatusServiceUnavailable, Code: "BUSY", Message: "come back later"}, apiErr)
	assert.Equal(t, "BUSY: come back later", apiErr.Error())
}

func TestAnAnswerThatIsNotAnErrorOfTheAPIIsUnexpected(t *testing.T) {
	root := shortRoot(t)
	fake(t, root, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "  upstream down \n")
	}))

	_, err := newClient(t, root).Version(t.Context())

	apiErr, ok := errors.AsType[*client.APIError](err)
	require.True(t, ok, err)
	assert.Equal(t, "UNEXPECTED_ANSWER", apiErr.Code)
	assert.Equal(t, "502 Bad Gateway: upstream down", apiErr.Message)
}

func TestAnAnswerThatIsNotAMessageFails(t *testing.T) {
	root := shortRoot(t)
	fake(t, root, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "not json")
	}))

	_, err := newClient(t, root).Version(t.Context())

	require.ErrorContains(t, err, "read the answer")
}

func TestAServiceThatClosesTheConnectionIsLost(t *testing.T) {
	root := shortRoot(t)
	fake(t, root, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))

	_, err := newClient(t, root).Version(t.Context())

	require.ErrorIs(t, err, client.ErrServiceLost)
}

func TestNothingAnsweringIsNotRunning(t *testing.T) {
	root := shortRoot(t)

	_, err := newClient(t, root).Version(t.Context())

	require.ErrorIs(t, err, client.ErrNotRunning)
	require.ErrorContains(t, err, "nothing answers on "+client.Paths{Root: root}.Socket())
	_, err = os.Stat(client.Paths{Root: root}.Dir())
	require.ErrorIs(t, err, os.ErrNotExist, "a client that does not start the service creates nothing")
}

func TestTheSocketOfAServiceThatDiedIsNotRunning(t *testing.T) {
	root := shortRoot(t)
	paths := client.Paths{Root: root}
	require.NoError(t, os.MkdirAll(paths.Dir(), 0o700))
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", paths.Socket())
	require.NoError(t, err)
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	require.NoError(t, ln.Close())

	_, err = newClient(t, root).Version(t.Context())

	require.ErrorIs(t, err, client.ErrNotRunning)
}

func TestAFailureToReachTheSocketIsSaid(t *testing.T) {
	root := shortRoot(t)
	paths := client.Paths{Root: root}
	require.NoError(t, os.MkdirAll(filepath.Dir(paths.Dir()), 0o700))
	require.NoError(t, os.WriteFile(paths.Dir(), nil, 0o600))

	_, err := newClient(t, root).Version(t.Context())

	require.Error(t, err)
	require.NotErrorIs(t, err, client.ErrNotRunning)
	require.ErrorContains(t, err, "reach the service on "+paths.Socket()+`: Get "http://colony/v1/version"`)
}

// events serves the version of the API and, on /v1/events, the lines of stream.
func events(stream func(w http.ResponseWriter, r *http.Request)) (http.Handler, *atomic.Int32) {
	versions := &atomic.Int32{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/version", func(w http.ResponseWriter, r *http.Request) {
		versions.Add(1)
		versionOf("v1")(w, r)
	})
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		stream(w, r)
	})
	return mux, versions
}

func hello(w http.ResponseWriter) {
	write(w, &colonyv1.WatchEventsResponse{Frame: &colonyv1.WatchEventsResponse_Hello{Hello: &colonyv1.Hello{Version: "v1.2.3"}}})
}

func started(id string) *colonyv1.WatchEventsResponse {
	return &colonyv1.WatchEventsResponse{Frame: &colonyv1.WatchEventsResponse_Event{Event: &colonyv1.Event{
		Kind: &colonyv1.Event_RunStarted{RunStarted: &colonyv1.RunStarted{Run: &colonyv1.Run{Id: id}}},
	}}}
}

func TestEventsReadsTheStreamAfterItsHello(t *testing.T) {
	root := shortRoot(t)
	handler, _ := events(func(w http.ResponseWriter, _ *http.Request) {
		hello(w)
		write(w, started("run-1"))
		// What a newer service sends that this client does not know: a frame, then a kind of event.
		_, _ = io.WriteString(w, `{"future":{"what":1}}`+"\n")
		_, _ = io.WriteString(w, `{"event":{"time":"2026-12-04T10:00:00Z","run_paused":{}}}`+"\n")
		write(w, started("run-2"))
	})
	fake(t, root, handler)

	stream, err := newClient(t, root).Events(t.Context())
	require.NoError(t, err)
	defer func() { _ = stream.Close() }()

	assert.Equal(t, "v1.2.3", stream.Hello.GetVersion())
	for _, id := range []string{"run-1", "run-2"} {
		got, err := stream.Next()
		require.NoError(t, err)
		assert.Equal(t, id, got.GetRunStarted().GetRun().GetId())
	}
	_, err = stream.Next()
	require.ErrorIs(t, err, client.ErrServiceLost, "the end of the stream is the service going away")
}

func TestEventsSaysWhenTheServiceDroppedTheSubscriber(t *testing.T) {
	root := shortRoot(t)
	handler, _ := events(func(w http.ResponseWriter, _ *http.Request) {
		hello(w)
		write(w, &colonyv1.WatchEventsResponse{Frame: &colonyv1.WatchEventsResponse_Dropped{Dropped: &colonyv1.Dropped{}}})
	})
	fake(t, root, handler)
	stream, err := newClient(t, root).Events(t.Context())
	require.NoError(t, err)
	defer func() { _ = stream.Close() }()

	_, err = stream.Next()

	require.ErrorIs(t, err, client.ErrDropped)
}

func TestEventsEndWithTheirContext(t *testing.T) {
	root := shortRoot(t)
	handler, _ := events(func(w http.ResponseWriter, r *http.Request) {
		hello(w)
		<-r.Context().Done()
	})
	fake(t, root, handler)
	ctx, cancel := context.WithCancel(t.Context())
	stream, err := newClient(t, root).Events(ctx)
	require.NoError(t, err)
	defer func() { _ = stream.Close() }()

	cancel()
	_, err = stream.Next()

	require.ErrorIs(t, err, context.Canceled)
}

func TestEventsReadTheVersionOnceForTheClient(t *testing.T) {
	root := shortRoot(t)
	handler, versions := events(func(w http.ResponseWriter, _ *http.Request) { hello(w) })
	fake(t, root, handler)
	c := newClient(t, root)

	for range 2 {
		stream, err := c.Events(t.Context())
		require.NoError(t, err)
		_ = stream.Close()
	}

	assert.Equal(t, int32(1), versions.Load())
}

func TestEventsCheckTheAPIOfAServiceThatStartedAgain(t *testing.T) {
	root := shortRoot(t)
	versions, subscriptions := &atomic.Int32{}, &atomic.Int32{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/version", func(w http.ResponseWriter, r *http.Request) {
		// The service started again, by a session or an update, is another colony.
		if versions.Add(1) == 1 {
			versionOf("v1")(w, r)
			return
		}
		versionOf("v2")(w, r)
	})
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, _ *http.Request) {
		started := time.Date(2026, 12, 4, 9, 0, int(subscriptions.Add(1)), 0, time.UTC)
		write(w, &colonyv1.WatchEventsResponse{Frame: &colonyv1.WatchEventsResponse_Hello{
			Hello: &colonyv1.Hello{Version: "v1.2.3", Started: timestamppb.New(started)},
		}})
	})
	fake(t, root, mux)
	c := newClient(t, root)
	first, err := c.Events(t.Context())
	require.NoError(t, err)
	_ = first.Close()

	_, err = c.Events(t.Context())

	require.ErrorIs(t, err, client.ErrIncompatibleAPI)
	assert.Equal(t, int32(2), versions.Load())
}

func TestCloseKeepsTheClientWorking(t *testing.T) {
	root := shortRoot(t)
	fake(t, root, versionOf("v1"))
	c := newClient(t, root)
	_, err := c.Version(t.Context())
	require.NoError(t, err)

	c.Close()

	_, err = c.Version(t.Context())
	require.NoError(t, err)
}

func TestEventsRefuseAServiceOfAnotherAPI(t *testing.T) {
	root := shortRoot(t)
	subscribed := &atomic.Bool{}
	mux := http.NewServeMux()
	mux.Handle("/v1/version", versionOf("v2"))
	mux.HandleFunc("/v1/events", func(http.ResponseWriter, *http.Request) { subscribed.Store(true) })
	fake(t, root, mux)

	_, err := newClient(t, root).Events(t.Context())

	require.ErrorIs(t, err, client.ErrIncompatibleAPI)
	assert.False(t, subscribed.Load(), "nothing is asked of a service whose API the client does not know")
}

func TestEventsRefuseAStreamWithoutAHello(t *testing.T) {
	root := shortRoot(t)
	handler, _ := events(func(w http.ResponseWriter, _ *http.Request) { write(w, started("run-1")) })
	fake(t, root, handler)

	_, err := newClient(t, root).Events(t.Context())

	require.ErrorIs(t, err, client.ErrIncompatibleAPI)
	require.ErrorContains(t, err, "did not start with a hello")
}

func TestEventsSayAStreamThatEndsBeforeItsHello(t *testing.T) {
	root := shortRoot(t)
	handler, _ := events(func(http.ResponseWriter, *http.Request) {})
	fake(t, root, handler)

	_, err := newClient(t, root).Events(t.Context())

	require.ErrorIs(t, err, client.ErrServiceLost)
}

func TestEventsSayALineTheyCannotRead(t *testing.T) {
	root := shortRoot(t)
	handler, _ := events(func(w http.ResponseWriter, _ *http.Request) {
		hello(w)
		_, _ = io.WriteString(w, "not json\n")
	})
	fake(t, root, handler)
	stream, err := newClient(t, root).Events(t.Context())
	require.NoError(t, err)
	defer func() { _ = stream.Close() }()

	_, err = stream.Next()

	require.ErrorContains(t, err, "read a line of the stream")
}

func TestEventsFailWhenNothingAnswers(t *testing.T) {
	_, err := newClient(t, shortRoot(t)).Events(t.Context())

	require.ErrorIs(t, err, client.ErrNotRunning)
}

func TestEventsFailOnAnErrorOfTheService(t *testing.T) {
	root := shortRoot(t)
	mux := http.NewServeMux()
	mux.Handle("/v1/version", versionOf("v1"))
	fake(t, root, mux)

	_, err := newClient(t, root).Events(t.Context())

	apiErr, ok := errors.AsType[*client.APIError](err)
	require.True(t, ok, err)
	assert.Equal(t, http.StatusNotFound, apiErr.Status)
}
