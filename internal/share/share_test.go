package share_test

import (
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/share"
)

func TestOpenGivesAFileToTheGroup(t *testing.T) {
	current, err := user.Current()
	require.NoError(t, err)
	group, err := user.LookupGroupId(current.Gid)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(path, nil, 0o600))

	require.NoError(t, share.Open(path, group.Name, 0o660))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o660), info.Mode().Perm())
	stat, ok := info.Sys().(*syscall.Stat_t)
	require.True(t, ok)
	assert.Equal(t, group.Gid, strconv.FormatUint(uint64(stat.Gid), 10))

	require.ErrorContains(t, share.Open(path+"-none", group.Name, 0o660), "give "+path+"-none to the group "+group.Name)
}

func TestOpenRefusesAGroupTheMacDoesNotHave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(path, nil, 0o600))

	err := share.Open(path, "no-such-group", 0o660)

	require.ErrorIs(t, err, share.ErrUnknownGroup)
	require.ErrorContains(t, err, "COLONY_GROUP")
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm(), "left to its owner")
}
