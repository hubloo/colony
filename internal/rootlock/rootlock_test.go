package rootlock_test

import (
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/rootlock"
	"github.com/hubloo/colony/internal/share"
)

func hold(t *testing.T, cfg config.Config) *fxtest.Lifecycle {
	t.Helper()
	lc := fxtest.NewLifecycle(t)
	lock, err := rootlock.New(lc, cfg)
	require.NoError(t, err)
	assert.Equal(t, cfg.Root, lock.Root)
	lc.RequireStart()
	return lc
}

func TestNewCreatesTheFolderOfTheServiceForItsOwnerOnly(t *testing.T) {
	cfg := config.Config{Root: filepath.Join(t.TempDir(), "root")}

	lc := hold(t, cfg)
	defer lc.RequireStop()

	info, err := os.Stat(cfg.Paths().Dir())
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o700), info.Mode().Perm())
}

func TestNewTightensAnExistingFolder(t *testing.T) {
	cfg := config.Config{Root: t.TempDir()}
	require.NoError(t, os.Mkdir(cfg.Paths().Dir(), 0o755)) //nolint:gosec // the loose mode is what the test fixes

	lc := hold(t, cfg)
	defer lc.RequireStop()

	info, err := os.Stat(cfg.Paths().Dir())
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o700), info.Mode().Perm())
}

func TestTheGroupOfASharedRootCrossesTheFolderWithoutListingIt(t *testing.T) {
	group, err := user.LookupGroupId(strconv.Itoa(os.Getgid()))
	require.NoError(t, err)
	cfg := config.Config{Root: t.TempDir(), Group: group.Name}

	lc := hold(t, cfg)
	defer lc.RequireStop()

	info, err := os.Stat(cfg.Paths().Dir())
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o710), info.Mode().Perm())

	_, err = rootlock.New(fxtest.NewLifecycle(t), config.Config{Root: t.TempDir(), Group: "no-such-group"})
	require.ErrorIs(t, err, share.ErrUnknownGroup)
}

func TestNewWritesTheProcessIDOfItsHolder(t *testing.T) {
	cfg := config.Config{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(cfg.Paths().Dir(), 0o700))
	require.NoError(t, os.WriteFile(cfg.Paths().Lock(), []byte("999999999\n"), 0o600))

	lc := hold(t, cfg)
	defer lc.RequireStop()

	data, err := os.ReadFile(cfg.Paths().Lock())
	require.NoError(t, err)
	assert.Equal(t, strconv.Itoa(os.Getpid())+"\n", string(data))
}

func TestNewRefusesARootAnotherServiceHolds(t *testing.T) {
	cfg := config.Config{Root: t.TempDir()}
	lc := hold(t, cfg)
	defer lc.RequireStop()

	_, err := rootlock.New(fxtest.NewLifecycle(t), cfg)

	require.ErrorIs(t, err, rootlock.ErrServiceRunning)
	require.ErrorContains(t, err, "another colony service (pid "+strconv.Itoa(os.Getpid())+") is running on "+cfg.Root)
}

func TestStoppingClearsTheProcessIDOfTheHolder(t *testing.T) {
	cfg := config.Config{Root: t.TempDir()}

	hold(t, cfg).RequireStop()

	data, err := os.ReadFile(cfg.Paths().Lock())
	require.NoError(t, err)
	assert.Empty(t, data, "a process id left behind could be that of another process, later")
}

func TestNewTakesOverOnceTheOtherServiceStops(t *testing.T) {
	cfg := config.Config{Root: t.TempDir()}
	hold(t, cfg).RequireStop()

	hold(t, cfg).RequireStop()
}

func TestNewFailsWhenTheFolderCannotBeCreated(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))

	_, err := rootlock.New(fxtest.NewLifecycle(t), config.Config{Root: file})

	require.ErrorContains(t, err, "create the folder of the service")
}

func TestNewFailsWhenTheLockCannotOpen(t *testing.T) {
	cfg := config.Config{Root: t.TempDir()}
	require.NoError(t, os.MkdirAll(cfg.Paths().Lock(), 0o700))

	_, err := rootlock.New(fxtest.NewLifecycle(t), cfg)

	require.ErrorContains(t, err, "open the lock of the root")
}

func TestARefusalWithoutAProcessIDNamesNone(t *testing.T) {
	cfg := config.Config{Root: t.TempDir()}
	lc := hold(t, cfg)
	defer lc.RequireStop()
	require.NoError(t, os.WriteFile(cfg.Paths().Lock(), []byte("garbage"), 0o600))

	_, err := rootlock.New(fxtest.NewLifecycle(t), cfg)

	require.ErrorIs(t, err, rootlock.ErrServiceRunning)
	assert.NotContains(t, err.Error(), "pid")
}
