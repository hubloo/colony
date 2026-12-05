package rootsecret_test

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/rootsecret"
)

var errInvalid = errors.New("INVALID_TEST_SECRET")

func TestASecretIsMadeOnceAndKeptForItsOwner(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "colony")
	secrets := make([][]byte, 8)
	var wg sync.WaitGroup
	for i := range secrets {
		wg.Go(func() {
			key, err := rootsecret.Load(dir, "test.secret", 32, errInvalid)
			assert.NoError(t, err)
			secrets[i] = key
		})
	}
	wg.Wait()
	for _, key := range secrets {
		assert.Len(t, key, 32)
		assert.Equal(t, secrets[0], key, "every process keeps the one written first")
	}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "nothing left aside")

	require.NoError(t, os.Chmod(filepath.Join(dir, "test.secret"), 0o644))
	again, err := rootsecret.Load(dir, "test.secret", 32, errInvalid)
	require.NoError(t, err)
	assert.Equal(t, secrets[0], again, "kept")
	info, err := os.Stat(filepath.Join(dir, "test.secret"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "put back for its owner alone")

	other, err := rootsecret.Load(dir, "other.secret", 16, errInvalid)
	require.NoError(t, err)
	assert.Len(t, other, 16)
	assert.NotEqual(t, secrets[0][:16], other, "another name, another secret")
}

func TestASecretFileThatIsNoneIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "test.secret"), []byte("short"), 0o600))
	_, err := rootsecret.Load(dir, "test.secret", 32, errInvalid)
	require.ErrorIs(t, err, errInvalid)

	link := t.TempDir()
	require.NoError(t, os.Symlink(filepath.Join(dir, "test.secret"), filepath.Join(link, "test.secret")))
	_, err = rootsecret.Load(link, "test.secret", 32, errInvalid)
	require.ErrorIs(t, err, errInvalid, "a link is no secret")

	blocked := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	_, err = rootsecret.Load(filepath.Join(blocked, "colony"), "test.secret", 32, errInvalid)
	require.ErrorContains(t, err, "the secret test.secret")
}
