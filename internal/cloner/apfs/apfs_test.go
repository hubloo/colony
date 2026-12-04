package apfs_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/cloner"
	"github.com/hubloo/colony/internal/cloner/apfs"
	"github.com/hubloo/colony/internal/cloner/clonertest"
)

func TestTheContract(t *testing.T) {
	t.Parallel()
	clonertest.Run(t, func(t *testing.T) cloner.Cloner {
		t.Helper()
		if !apfs.Supported(t.TempDir()) {
			t.Skip("the volume of the temporary folders does not clone")
		}
		return apfs.New()
	})
}

func TestSupported(t *testing.T) {
	t.Parallel()
	assert.True(t, apfs.Supported(t.TempDir()), "the temporary folders of a Mac are on APFS")
	assert.False(t, apfs.Supported(filepath.Join(t.TempDir(), "none")), "a folder that does not exist")
}

func TestCloneFailsWhereItsParentCannotBeMade(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	err := apfs.New().Clone(t.Context(), file, filepath.Join(file, "under", "dst"))
	assert.ErrorContains(t, err, "clone "+file)
}
