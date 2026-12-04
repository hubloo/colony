package api_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/hubloo/colony/internal/api"
	"github.com/hubloo/colony/internal/event"
	"github.com/hubloo/colony/internal/event/eventtest"
	"github.com/hubloo/colony/internal/event/memory"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/version"
)

// service serves the API on a Unix socket until the end of the test, as the service does, and
// returns a client of it.
func service(t *testing.T, bus event.Bus) *http.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "col")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "c.sock")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
	require.NoError(t, err)
	srv := &http.Server{Handler: api.New(api.Params{Events: bus, Log: zerolog.Nop()}), ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
}

func send(t *testing.T, client *http.Client, method, path, accept string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://colony"+path, nil)
	require.NoError(t, err)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := client.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func read(t *testing.T, resp *http.Response, msg proto.Message) {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	if resp.Header.Get("Content-Type") == api.ContentTypeProtobuf {
		require.NoError(t, proto.Unmarshal(body, msg))
		return
	}
	require.NoError(t, protojson.Unmarshal(body, msg), string(body))
}

func TestVersionTellsTheBuildAndTheAPI(t *testing.T) {
	client := service(t, memory.New(8))

	resp := send(t, client, http.MethodGet, "/v1/version", "")

	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
	var got colonyv1.GetVersionResponse
	read(t, resp, &got)
	build := version.Current()
	assert.Equal(t, build.Version, got.GetVersion())
	assert.Equal(t, build.Go, got.GetGo())
	assert.Equal(t, []string{"v1"}, got.GetApiVersions())
}

func TestVersionAnswersInProtobufWhenAsked(t *testing.T) {
	client := service(t, memory.New(8))

	resp := send(t, client, http.MethodGet, "/v1/version", api.ContentTypeProtobuf)

	assert.Equal(t, api.ContentTypeProtobuf, resp.Header.Get("Content-Type"))
	var got colonyv1.GetVersionResponse
	read(t, resp, &got)
	assert.Equal(t, []string{"v1"}, got.GetApiVersions())
}

func TestAnUnknownRouteIsNotFound(t *testing.T) {
	client := service(t, memory.New(8))

	resp := send(t, client, http.MethodGet, "/v1/nothing", "")

	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	var got colonyv1.Error
	read(t, resp, &got)
	assert.Equal(t, "NOT_FOUND", got.GetCode())
	assert.Equal(t, "no route /v1/nothing", got.GetMessage())
}

func TestARouteRefusesAnotherMethod(t *testing.T) {
	client := service(t, memory.New(8))

	resp := send(t, client, http.MethodPost, "/v1/version", "")

	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
	assert.Equal(t, http.MethodGet, resp.Header.Get("Allow"))
	var got colonyv1.Error
	read(t, resp, &got)
	assert.Equal(t, "METHOD_NOT_ALLOWED", got.GetCode())
}

// watch opens the stream of the events and reads its hello.
func watch(t *testing.T, client *http.Client) (*bufio.Scanner, *colonyv1.Hello) {
	t.Helper()
	resp := send(t, client, http.MethodGet, "/v1/events", "")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, api.ContentTypeStream, resp.Header.Get("Content-Type"))
	lines := bufio.NewScanner(resp.Body)
	first := next(t, lines)
	require.NotNil(t, first.GetHello(), "the stream starts with a hello")
	return lines, first.GetHello()
}

func next(t *testing.T, lines *bufio.Scanner) *colonyv1.WatchEventsResponse {
	t.Helper()
	require.True(t, lines.Scan(), "the stream ended: %v", lines.Err())
	var frame colonyv1.WatchEventsResponse
	require.NoError(t, protojson.Unmarshal(lines.Bytes(), &frame), lines.Text())
	return &frame
}

func TestTheEventsStartWithAHello(t *testing.T) {
	before := time.Now()
	client := service(t, memory.New(8))

	_, hello := watch(t, client)

	assert.Equal(t, version.Current().Version, hello.GetVersion())
	assert.False(t, hello.GetStarted().AsTime().Before(before.Truncate(time.Second)), "the hello tells when the service started")
}

func TestTheEventsReachEverySubscriber(t *testing.T) {
	bus := memory.New(8)
	client := service(t, bus)
	first, _ := watch(t, client)
	second, _ := watch(t, client)

	bus.Publish(eventtest.Event(1))
	bus.Publish(eventtest.Event(2))

	for _, lines := range []*bufio.Scanner{first, second} {
		for _, id := range []string{"run-1", "run-2"} {
			assert.Equal(t, id, next(t, lines).GetEvent().GetRunStarted().GetRun().GetId())
		}
	}
}

func TestASubscriberThatFallsBehindIsToldItWasDropped(t *testing.T) {
	bus := memory.New(4)
	client := service(t, bus)
	lines, _ := watch(t, client)

	// The subscriber reads nothing while far more is published than its backlog and its socket
	// hold.
	for n := range 2000 {
		bus.Publish(eventtest.Event(n))
	}

	read := 0
	for {
		frame := next(t, lines)
		if frame.GetDropped() != nil {
			break
		}
		require.Equal(t, "run-"+strconv.Itoa(read), frame.GetEvent().GetRunStarted().GetRun().GetId(), "the events before the drop come in order")
		read++
	}
	assert.Less(t, read, 2000)
	assert.False(t, lines.Scan(), "the drop is the last line")
}

// watchedBus tells when the subscriptions of a bus close.
type watchedBus struct {
	event.Bus
	closed chan struct{}
}

func (b watchedBus) Subscribe() event.Subscription {
	return watchedSubscription{Subscription: b.Bus.Subscribe(), closed: b.closed}
}

type watchedSubscription struct {
	event.Subscription
	closed chan struct{}
}

func (s watchedSubscription) Close() {
	s.Subscription.Close()
	s.closed <- struct{}{}
}

func TestASubscriberThatLeavesIsUnsubscribed(t *testing.T) {
	bus := watchedBus{Bus: memory.New(8), closed: make(chan struct{}, 1)}
	client := service(t, bus)
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://colony/v1/events", nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	cancel()

	select {
	case <-bus.closed:
	case <-time.After(10 * time.Second):
		require.Fail(t, "the subscription outlived its client")
	}
}

func TestASubscriberThatReadsNothingIsCutOff(t *testing.T) {
	defer api.SetSendTimeout(50 * time.Millisecond)()
	bus := watchedBus{Bus: memory.New(1 << 20), closed: make(chan struct{}, 1)}
	client := service(t, bus)
	watch(t, client)

	// More than the socket holds: the writes of the service block on a client that reads nothing.
	for n := range 20_000 {
		bus.Publish(eventtest.Event(n))
	}

	select {
	case <-bus.closed:
	case <-time.After(10 * time.Second):
		require.Fail(t, "the stream outlived a client that reads nothing")
	}
}

func TestAStreamOutsideAConnectionIsNotBound(t *testing.T) {
	bus := memory.New(8)
	handler := api.New(api.Params{Events: bus, Log: zerolog.Nop()})
	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/events", nil)
	rec := httptest.NewRecorder()
	done := make(chan struct{})

	go func() {
		defer close(done)
		handler.ServeHTTP(rec, req)
	}()
	cancel()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		require.Fail(t, "the stream did not end with its request")
	}
	assert.Equal(t, api.ContentTypeStream, rec.Header().Get("Content-Type"))
}

func TestModuleProvidesTheHandler(t *testing.T) {
	var handler http.Handler
	fxtest.New(t,
		fx.Supply(zerolog.Nop()),
		fx.Provide(func() event.Bus { return memory.New(8) }),
		api.Module,
		fx.Populate(&handler),
	).RequireStart().RequireStop()

	assert.NotNil(t, handler)
}
