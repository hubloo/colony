package files_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/env/envtest"
	"github.com/hubloo/colony/internal/env/files"
)

func TestTheContractOfARegistry(t *testing.T) {
	t.Parallel()
	envtest.RunRegistry(t, func(t *testing.T) env.Registry {
		t.Helper()
		return files.NewRegistry(filepath.Join(t.TempDir(), "envs"))
	})
}

func TestABrokenRecord(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := files.NewRegistry(dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{"), 0o600))
	_, err := r.Load("broken")
	require.Error(t, err)
	_, err = r.List()
	require.Error(t, err, "a record that does not read fails the list")
	require.NoError(t, r.Delete("broken"))

	require.NoError(t, os.Mkdir(filepath.Join(dir, "folder.json"), 0o700))
	_, err = r.Load("folder")
	require.Error(t, err, "a folder where the record goes")
	records, err := r.List()
	require.NoError(t, err, "a folder is no record")
	require.Empty(t, records)
}

func TestARegistryThatCannotBeWritten(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := files.NewRegistry(dir)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "x.json"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "x.json", "inside"), []byte("x"), 0o600))
	require.Error(t, r.Save(env.Record{Name: "x"}), "a folder stands where the record goes")
	require.Error(t, r.Delete("x"), "a folder that is not empty")
	require.NoError(t, os.Mkdir(filepath.Join(dir, "y.json.tmp"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "y.json.tmp", "inside"), []byte("x"), 0o600))
	require.Error(t, r.Save(env.Record{Name: "y"}), "a folder stands where the record is written first")

	blocked := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocked, []byte("x"), 0o600))
	under := files.NewRegistry(filepath.Join(blocked, "envs"))
	_, err := under.Lock()
	require.Error(t, err, "its folder cannot be made")
	require.Error(t, under.Save(env.Record{Name: "x"}))
	_, err = under.List()
	require.Error(t, err)

	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	closed := filepath.Join(t.TempDir(), "envs")
	require.NoError(t, os.MkdirAll(closed, 0o000))
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) }) //nolint:gosec // the folder of a test
	_, err = files.NewRegistry(closed).List()
	require.Error(t, err)
	_, err = files.NewRegistry(closed).Lock()
	require.Error(t, err)
	_, err = files.NewRegistry(closed).Load("x")
	require.Error(t, err)
}

func TestAMissingRegistryIsEmpty(t *testing.T) {
	t.Parallel()
	records, err := files.NewRegistry(filepath.Join(t.TempDir(), "none")).List()
	require.NoError(t, err)
	require.Empty(t, records)
}
