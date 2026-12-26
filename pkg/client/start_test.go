package client_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/hubloo/colony/pkg/client"
)

// colony is the program the tests build once, into a folder short enough for the sockets of its
// roots.
var colony struct {
	once sync.Once
	dir  string
	path string
	err  error
}

func TestMain(m *testing.M) {
	code := m.Run()
	if colony.dir != "" {
		_ = os.RemoveAll(colony.dir)
	}
	os.Exit(code)
}

// binary builds colony for the tests, once, with the race detector when they run with it.
func binary(t *testing.T) string {
	t.Helper()
	colony.once.Do(func() {
		if colony.dir, colony.err = os.MkdirTemp("/tmp", "colbin"); colony.err != nil {
			return
		}
		colony.path = filepath.Join(colony.dir, "colony")
		args := []string{"build", "-o", colony.path}
		if raceEnabled {
			args = append(args, "-race")
		}
		out, err := exec.CommandContext(t.Context(), "go", append(args, "github.com/hubloo/colony")...).CombinedOutput()
		if err != nil {
			colony.err = err
			t.Log(string(out))
		}
	})
	require.NoError(t, colony.err, "build colony")
	return colony.path
}

// stopService stops the service of paths, as SIGTERM does, and waits until it let its root go.
func stopService(t *testing.T, paths client.Paths) {
	t.Helper()
	data, err := os.ReadFile(paths.Lock())
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	lock, err := os.OpenFile(paths.Lock(), os.O_RDWR, 0)
	require.NoError(t, err)
	defer func() { _ = lock.Close() }()
	released := make(chan error, 1)
	go func() { released <- unix.Flock(int(lock.Fd()), unix.LOCK_EX) }()
	select {
	case err := <-released:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Error("the service did not stop on SIGTERM")
	}
}

// starter returns a client of a new root that starts its service with colony, and stops the
// service at the end of the test.
func starter(t *testing.T, environ ...string) *client.Client {
	t.Helper()
	c, err := client.New(client.Options{Root: shortRoot(t), Program: binary(t), Environ: append([]string{}, environ...)})
	require.NoError(t, err)
	t.Cleanup(func() { stopService(t, c.Paths()) })
	return c
}

func TestTheClientStartsTheServiceWhenNothingAnswers(t *testing.T) {
	c := starter(t)

	got, err := c.Version(t.Context())

	require.NoError(t, err)
	assert.Contains(t, got.GetApiVersions(), client.APIVersion)
	info, err := os.Stat(c.Paths().Socket())
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	log, err := os.ReadFile(c.Paths().Log())
	require.NoError(t, err)
	assert.Contains(t, string(log), `"message":"starting"`)
	assert.Contains(t, string(log), `"root":"`+c.Paths().Root+`"`)
	events, err := c.Events(t.Context())
	require.NoError(t, err)
	assert.Equal(t, got.GetVersion(), events.Hello.GetVersion())
	require.NoError(t, events.Close())
}

func TestTheClientStartsTheServiceAgainOnceItStopped(t *testing.T) {
	c := starter(t)
	_, err := c.Version(t.Context())
	require.NoError(t, err)
	stopService(t, c.Paths())
	_, err = os.Stat(c.Paths().Socket())
	require.ErrorIs(t, err, os.ErrNotExist, "the service that stopped took its socket away")

	_, err = c.Version(t.Context())

	require.NoError(t, err)
	log, err := os.ReadFile(c.Paths().Log())
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(string(log), `"message":"starting"`))
	assert.Equal(t, 1, strings.Count(string(log), `"message":"stopped"`))
}

func TestClientsThatStartTheServiceAtOnceStartOne(t *testing.T) {
	first := starter(t)
	const clients = 4
	errs := make([]error, clients)
	var wg sync.WaitGroup
	for i := range clients {
		c, err := client.New(client.Options{Root: first.Paths().Root, Program: binary(t), Environ: []string{}})
		require.NoError(t, err)
		wg.Go(func() { _, errs[i] = c.Version(t.Context()) })
	}
	wg.Wait()

	for _, err := range errs {
		require.NoError(t, err)
	}
	log, err := os.ReadFile(first.Paths().Log())
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(log), `"message":"starting"`), string(log))
}

func TestTheClientSaysWhenTheServiceFailsToStart(t *testing.T) {
	c := starter(t, "COLONY_LOG_LEVEL=loud")

	_, err := c.Version(t.Context())

	require.ErrorIs(t, err, client.ErrStartFailed)
	require.ErrorContains(t, err, "exited with code 1 as it started; its log is "+c.Paths().Log())
	log, err := os.ReadFile(c.Paths().Log())
	require.NoError(t, err)
	assert.Contains(t, string(log), `parse the log level "loud"`)
}

func TestAClientNeverStartsTheServiceOfAnotherAccount(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("everything of the system belongs to this account")
	}
	root := shortRoot(t)
	// A folder of the system stands for the folder of the service of another account.
	require.NoError(t, os.Symlink("/usr", client.Paths{Root: root}.Dir()))
	c, err := client.New(client.Options{Root: root, Program: "/usr/bin/false"})
	require.NoError(t, err)

	_, err = c.Version(t.Context())

	require.ErrorIs(t, err, client.ErrNotRunning)
	require.ErrorContains(t, err, "the account it belongs to (root)")
}
