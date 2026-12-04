package client

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/encoding/protojson"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

func shortRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "col")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// serveVersion serves the version of the API v1 on the socket of paths until the end of the test.
func serveVersion(t *testing.T, paths Paths) {
	t.Helper()
	serve(t, paths, versionOf(APIVersion))
}

// serve serves handler on the socket of paths until the end of the test, or until the returned
// function stops it and takes its socket away.
func serve(t *testing.T, paths Paths, handler http.Handler) func() {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", paths.Socket())
	require.NoError(t, err)
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	stop := func() { _ = srv.Close() }
	t.Cleanup(stop)
	return stop
}

// versionOf answers every request with the version of a service that serves apis.
func versionOf(apis ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		body, _ := protojson.Marshal(&colonyv1.GetVersionResponse{Version: "v1.0.0", ApiVersions: apis})
		_, _ = w.Write(body)
	}
}

// starting returns a client that starts its service with spawn.
func starting(t *testing.T, timeout time.Duration, spawn func(c *Client) (<-chan int, error)) *Client {
	t.Helper()
	c, err := New(Options{Root: shortRoot(t), Program: "/usr/local/bin/colony", StartTimeout: timeout})
	require.NoError(t, err)
	c.spawn = func() (<-chan int, error) { return spawn(c) }
	return c
}

func exits(code int) <-chan int {
	exited := make(chan int, 1)
	exited <- code
	return exited
}

func TestAServiceThatStartsIsAskedOnceItAnswers(t *testing.T) {
	spawns := atomic.Int32{}
	c := starting(t, time.Minute, func(c *Client) (<-chan int, error) {
		spawns.Add(1)
		serveVersion(t, c.paths)
		return make(chan int), nil
	})

	got, err := c.Version(t.Context())

	require.NoError(t, err)
	assert.Equal(t, "v1.0.0", got.GetVersion())
	assert.Equal(t, int32(1), spawns.Load())
}

func TestAServiceTheClientStartsIsCheckedBeforeTheRequest(t *testing.T) {
	versions, subscribed := atomic.Int32{}, atomic.Bool{}
	c := starting(t, time.Minute, func(c *Client) (<-chan int, error) {
		// The service started is another colony, of another API.
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/version", func(w http.ResponseWriter, r *http.Request) {
			versions.Add(1)
			versionOf("v2")(w, r)
		})
		mux.HandleFunc("/v1/events", func(http.ResponseWriter, *http.Request) { subscribed.Store(true) })
		serve(t, c.paths, mux)
		return make(chan int), nil
	})
	require.NoError(t, os.MkdirAll(c.paths.Dir(), 0o700))
	stopFirst := serve(t, c.paths, versionOf(APIVersion))
	_, err := c.Version(t.Context())
	require.NoError(t, err, "the client checked the first service")
	stopFirst()

	_, err = c.Events(t.Context())

	require.ErrorIs(t, err, ErrIncompatibleAPI)
	assert.Equal(t, int32(1), versions.Load())
	assert.False(t, subscribed.Load(), "nothing is asked of a service whose API the client did not check")
}

func TestAServiceRefusedForAnotherWaitsForThatOne(t *testing.T) {
	spawns := atomic.Int32{}
	c := starting(t, time.Minute, func(c *Client) (<-chan int, error) {
		if spawns.Add(1) == 2 {
			// The service that held the root stopped; the one started again answers.
			serveVersion(t, c.paths)
			return make(chan int), nil
		}
		return exits(exitRefused), nil
	})

	_, err := c.Version(t.Context())

	require.NoError(t, err)
	assert.Equal(t, int32(2), spawns.Load())
}

func TestAServiceRefusedForOneThatAnswersIsNotStartedAgain(t *testing.T) {
	spawns := atomic.Int32{}
	c := starting(t, time.Minute, func(c *Client) (<-chan int, error) {
		spawns.Add(1)
		// Another service held the root as it started, and answers now.
		serveVersion(t, c.paths)
		return exits(exitRefused), nil
	})

	_, err := c.Version(t.Context())

	require.NoError(t, err)
	assert.Equal(t, int32(1), spawns.Load())
}

func TestAServiceThatExitsAsItStartsFailsAtOnce(t *testing.T) {
	c := starting(t, time.Minute, func(*Client) (<-chan int, error) { return exits(1), nil })

	_, err := c.Version(t.Context())

	require.ErrorIs(t, err, ErrStartFailed)
	assert.Equal(t, "SERVICE_START_FAILED: the service exited with code 1 as it started; its log is "+c.paths.Log(), err.Error())
}

func TestAServiceThatNeverAnswersFailsWithinTheTimeout(t *testing.T) {
	c := starting(t, 50*time.Millisecond, func(*Client) (<-chan int, error) { return make(chan int), nil })

	_, err := c.Version(t.Context())

	require.ErrorIs(t, err, ErrStartFailed)
	assert.Equal(t, "SERVICE_START_FAILED: the service did not answer on "+c.paths.Socket()+" within 50ms; its log is "+c.paths.Log(), err.Error())
}

func TestAServiceThatCannotRunFails(t *testing.T) {
	c := starting(t, time.Minute, func(*Client) (<-chan int, error) { return nil, os.ErrPermission })

	_, err := c.Version(t.Context())

	require.ErrorIs(t, err, ErrStartFailed)
	require.ErrorIs(t, err, os.ErrPermission)
}

func TestAClientThatGivesUpStopsStarting(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	c := starting(t, time.Minute, func(*Client) (<-chan int, error) {
		cancel()
		return make(chan int), nil
	})

	_, err := c.Version(ctx)

	require.ErrorIs(t, err, ErrStartFailed)
	require.ErrorIs(t, err, context.Canceled)
}

func TestAClientWaitsForAnotherThatStartsTheService(t *testing.T) {
	c := starting(t, time.Minute, func(*Client) (<-chan int, error) {
		t.Error("the service another client started is started again")
		return exits(1), nil
	})
	require.NoError(t, os.MkdirAll(c.paths.Dir(), 0o700))
	other, err := os.OpenFile(c.paths.StartLock(), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	require.NoError(t, unix.Flock(int(other.Fd()), unix.LOCK_EX))
	done := make(chan error, 1)

	go func() {
		_, err := c.Version(t.Context())
		done <- err
	}()
	// The other client started the service, and lets the lock go.
	serveVersion(t, c.paths)
	require.NoError(t, other.Close())

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		require.Fail(t, "the client never found the service")
	}
}

func TestAClientWaitingForTheStartLockGivesUpWithinTheTimeout(t *testing.T) {
	c := starting(t, 50*time.Millisecond, func(*Client) (<-chan int, error) { return exits(1), nil })
	require.NoError(t, os.MkdirAll(c.paths.Dir(), 0o700))
	other, err := os.OpenFile(c.paths.StartLock(), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer func() { _ = other.Close() }()
	require.NoError(t, unix.Flock(int(other.Fd()), unix.LOCK_EX))

	_, err = c.Version(t.Context())

	require.ErrorIs(t, err, ErrStartFailed)
	assert.Equal(t, "SERVICE_START_FAILED: another client is starting the service, which does not answer on "+
		c.paths.Socket()+" yet; its log is "+c.paths.Log(), err.Error())
}

func TestAStartLockThatCannotOpenFails(t *testing.T) {
	c := starting(t, time.Minute, func(*Client) (<-chan int, error) { return exits(1), nil })
	require.NoError(t, os.MkdirAll(c.paths.StartLock(), 0o700))

	_, err := c.Version(t.Context())

	require.ErrorIs(t, err, ErrStartFailed)
	require.ErrorContains(t, err, "take the start lock")
}

func TestAFolderOfTheServiceThatCannotBeCreatedFails(t *testing.T) {
	c := starting(t, time.Minute, func(*Client) (<-chan int, error) { return exits(1), nil })
	require.NoError(t, os.Chmod(c.paths.Root, 0o500))
	t.Cleanup(func() { _ = os.Chmod(c.paths.Root, 0o700) })

	_, err := c.Version(t.Context())

	require.ErrorIs(t, err, ErrStartFailed)
	require.ErrorContains(t, err, "create the folder of the service")
}

func TestNewMakesTheProgramAbsolute(t *testing.T) {
	root := shortRoot(t)
	cwd, err := os.Getwd()
	require.NoError(t, err)
	sh, err := exec.LookPath("sh")
	require.NoError(t, err)

	for program, want := range map[string]string{
		"":                      "",
		"/usr/local/bin/colony": "/usr/local/bin/colony",
		"bin/colony":            filepath.Join(cwd, "bin", "colony"),
		"sh":                    sh,
	} {
		c, err := New(Options{Root: root, Program: program})

		require.NoError(t, err, program)
		assert.Equal(t, want, c.program, program)
		assert.True(t, want == "" || filepath.IsAbs(c.program), program)
	}
}

func TestNewRefusesAProgramItCannotFind(t *testing.T) {
	_, err := New(Options{Root: shortRoot(t), Program: "colony-that-nobody-installed"})

	require.ErrorContains(t, err, `find the program "colony-that-nobody-installed" that starts the service`)
}

func TestTheServiceServesTheRootOfTheClient(t *testing.T) {
	environ := withRoot([]string{"PATH=/bin", "COLONY_ROOT=/elsewhere", "COLONY_LOG_LEVEL=debug"}, "/tmp/root")

	assert.Equal(t, []string{"PATH=/bin", "COLONY_LOG_LEVEL=debug", "COLONY_ROOT=/tmp/root"}, environ)
}

func TestTheLogOfTheServiceIsMovedAsideOnceTooLarge(t *testing.T) {
	path := shortRoot(t) + "/colony.log"
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("x", maxLogSize+1)), 0o600))
	require.NoError(t, os.WriteFile(path+".1", []byte("older"), 0o600))

	file, err := openLog(path)
	require.NoError(t, err)
	require.NoError(t, file.Close())

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Zero(t, info.Size())
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	older, err := os.Stat(path + ".1")
	require.NoError(t, err)
	assert.Equal(t, int64(maxLogSize+1), older.Size())
}

func TestALogThatCannotOpenFails(t *testing.T) {
	_, err := openLog(shortRoot(t) + "/missing/colony.log")

	require.ErrorContains(t, err, "open the log of the service")
}

func TestAProgramThatCannotRunFailsToStart(t *testing.T) {
	c, err := New(Options{Root: shortRoot(t), Program: "/nonexistent/colony", StartTimeout: time.Minute})
	require.NoError(t, err)

	_, err = c.Version(t.Context())

	require.ErrorIs(t, err, ErrStartFailed)
	require.ErrorContains(t, err, "run /nonexistent/colony serve")
}
