package unixsocket_test

import (
	"context"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/rootlock"
	"github.com/hubloo/colony/internal/share"
	"github.com/hubloo/colony/internal/transport"
	"github.com/hubloo/colony/internal/transport/transporttest"
	"github.com/hubloo/colony/internal/transport/unixsocket"
)

// shortDir returns a folder whose paths stay under the length limit of a Unix socket.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "col")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestContract(t *testing.T) {
	transporttest.Run(t, func(t *testing.T) transporttest.Subject {
		path := filepath.Join(shortDir(t), "c.sock")
		return transporttest.Subject{
			Transport: unixsocket.New(path),
			Client: func(*testing.T) (*http.Client, string) {
				return &http.Client{Transport: &http.Transport{
					DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
						return (&net.Dialer{}).DialContext(ctx, "unix", path)
					},
				}}, "http://colony"
			},
		}
	})
}

func TestModuleListensUnderTheRootItHolds(t *testing.T) {
	cfg := config.Config{Root: shortDir(t)}
	var tr transport.Transport

	fxtest.New(t, fx.Supply(cfg), rootlock.Module, unixsocket.Module, fx.Populate(&tr)).RequireStart().RequireStop()

	assert.Equal(t, "unix:"+cfg.Paths().Socket(), tr.Address())
}

func TestListenOpensASocketForItsOwnerOnly(t *testing.T) {
	path := filepath.Join(shortDir(t), "colony", "c.sock")
	tr := unixsocket.New(path)

	ln, err := tr.Listen(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&fs.ModeSocket)
	assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
	dir, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o700), dir.Mode().Perm())
	assert.Equal(t, "unix:"+path, tr.Address())
}

func TestListenOpensTheSocketOfASharedRootToItsGroup(t *testing.T) {
	group, err := user.LookupGroupId(strconv.Itoa(os.Getgid()))
	require.NoError(t, err)
	path := filepath.Join(shortDir(t), "c.sock")

	ln, err := unixsocket.NewShared(path, group.Name).Listen(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o660), info.Mode().Perm())

	_, err = unixsocket.NewShared(filepath.Join(shortDir(t), "c.sock"), "no-such-group").Listen(t.Context())
	require.ErrorIs(t, err, share.ErrUnknownGroup)
}

func TestListenReplacesTheSocketOfAServiceThatDied(t *testing.T) {
	path := filepath.Join(shortDir(t), "c.sock")
	stale, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
	require.NoError(t, err)
	// A service that died leaves its socket file behind: keep the file, drop the listener.
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	require.NoError(t, stale.Close())

	ln, err := unixsocket.New(path).Listen(t.Context())

	require.NoError(t, err)
	_ = ln.Close()
}

func TestListenNeverReplacesASocketThatAnswers(t *testing.T) {
	path := filepath.Join(shortDir(t), "c.sock")
	first, err := unixsocket.New(path).Listen(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Close() })

	_, err = unixsocket.New(path).Listen(t.Context())

	require.ErrorIs(t, err, rootlock.ErrServiceRunning)
	require.ErrorContains(t, err, "another colony service answers on "+path)
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", path)
	require.NoError(t, err, "the first keeps its socket")
	_ = conn.Close()
}

func TestListenRefusesToRemoveAFile(t *testing.T) {
	path := filepath.Join(shortDir(t), "c.sock")
	require.NoError(t, os.WriteFile(path, []byte("keep"), 0o600))

	_, err := unixsocket.New(path).Listen(t.Context())

	require.ErrorContains(t, err, "is not a socket")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "keep", string(data))
}

func TestListenFailsWhenTheFolderCannotBeCreated(t *testing.T) {
	file := filepath.Join(shortDir(t), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))

	_, err := unixsocket.New(filepath.Join(file, "c.sock")).Listen(t.Context())

	require.ErrorContains(t, err, "create the folder of the socket")
}

func TestListenRefusesAPathTooLongForASocket(t *testing.T) {
	long := filepath.Join(shortDir(t), strings.Repeat("d", 100), "c.sock")

	_, err := unixsocket.New(long).Listen(t.Context())

	require.ErrorContains(t, err, "more than the 103 a Unix socket takes")
	_, err = os.Stat(filepath.Dir(long))
	require.ErrorIs(t, err, fs.ErrNotExist, "nothing is created for a socket that cannot be")
}

func TestListenTakesThePathOfTheLongestSocket(t *testing.T) {
	dir := shortDir(t)
	path := filepath.Join(dir, strings.Repeat("s", 103-len(dir)-1))

	ln, err := unixsocket.New(path).Listen(t.Context())

	require.NoError(t, err)
	_ = ln.Close()
}
