package files_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/generated"
	"github.com/hubloo/colony/internal/generated/files"
	"github.com/hubloo/colony/internal/generated/generatedtest"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/rootlock"
)

// Each Update opens its lock anew, and the kernel keeps the lock of one open file from another
// even in one process: the contract's changes running one at a time are those of two processes.
func TestFilesPassesTheContract(t *testing.T) {
	generatedtest.Run(t, func(t *testing.T) generated.Store {
		return files.New(filepath.Join(t.TempDir(), "generated"))
	})
}

func keep(t *testing.T, s generated.Store, workspace string) {
	t.Helper()
	require.NoError(t, s.Update(t.Context(), workspace, func(k *generated.Kept) (bool, error) {
		k.Workspace["DATA_KEY"] = generated.Value{Format: "hex", Bytes: 16, Value: "the-value"}
		return true, nil
	}))
}

func TestTheValuesAreForTheirOwnerAlone(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "generated")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "core.json.tmp"), []byte("left by a crash"), 0o644)) //nolint:gosec // the mode under test

	keep(t, files.New(dir), "core")

	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	info, err = os.Stat(filepath.Join(dir, "core.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "the file left by a crash is made anew")
	_, err = os.Stat(filepath.Join(dir, "core.json.tmp"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestTheValuesOutliveTheStore(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "generated")
	keep(t, files.New(dir), "core")

	k, err := files.New(dir).Read(t.Context(), "core")

	require.NoError(t, err)
	assert.Equal(t, "the-value", k.Workspace["DATA_KEY"].Value)
}

func TestAFileThatDoesNotReadIsNeverQuoted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "core.json"), []byte(`{"workspace": the-secret-value`), 0o600))
	s := files.New(dir)

	_, readErr := s.Read(t.Context(), "core")
	updateErr := s.Update(t.Context(), "core", func(*generated.Kept) (bool, error) { return true, nil })

	for _, err := range []error{readErr, updateErr} {
		require.ErrorContains(t, err, "is not JSON")
		assert.NotContains(t, err.Error(), "the-secret-value")
	}
}

func TestAWorkspaceNamesAFileOfTheFolderAlone(t *testing.T) {
	t.Parallel()
	s := files.New(t.TempDir())
	for _, workspace := range []string{"", "..", "../core", "a/b", ".hidden", "with space"} {
		_, err := s.Read(t.Context(), workspace)
		require.ErrorIs(t, err, files.ErrInvalidWorkspace, workspace)
		err = s.Update(t.Context(), workspace, func(*generated.Kept) (bool, error) { return true, nil })
		require.ErrorIs(t, err, files.ErrInvalidWorkspace, workspace)
	}
}

func TestACancelledContextKeepsNothing(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "generated")
	s := files.New(dir)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, readErr := s.Read(ctx, "core")
	updateErr := s.Update(ctx, "core", func(*generated.Kept) (bool, error) { return true, nil })

	require.ErrorIs(t, readErr, context.Canceled)
	require.ErrorIs(t, updateErr, context.Canceled)
	_, err := os.Stat(dir)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestAFolderThatCannotBeMadeIsAnError(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(parent, "generated"), nil, 0o600))
	s := files.New(filepath.Join(parent, "generated"))

	err := s.Update(t.Context(), "core", func(*generated.Kept) (bool, error) { return true, nil })

	require.ErrorContains(t, err, "create the folder of the generated values")
}

func TestAFileOfTheStoreThatCannotBeOpenedIsAnError(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"core.json":      "read the generated values of core",
		"core.json.lock": "open the lock of the generated values",
	} {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, name), 0o700))

		err := files.New(dir).Update(t.Context(), "core", func(*generated.Kept) (bool, error) { return true, nil })

		require.ErrorContains(t, err, want, name)
	}
}

func TestModuleKeepsTheValuesInTheirFolderOfTheRoot(t *testing.T) {
	cfg := config.Config{Root: t.TempDir()}
	var got generated.Store
	app := fxtest.New(t, fx.Supply(cfg), rootlock.Module, files.Module, fx.Populate(&got)).RequireStart()
	defer app.RequireStop()

	keep(t, got, "core")

	assert.FileExists(t, filepath.Join(machine.Paths{Root: cfg.Root}.Generated(), "core.json"))
}

// watched is a context that says when it is first waited on.
type watched struct {
	context.Context

	once    sync.Once
	waiting chan struct{}
}

func (w *watched) Done() <-chan struct{} {
	w.once.Do(func() { close(w.waiting) })
	return w.Context.Done()
}

func TestAWaitForTheLockEndsWithItsContext(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	held, err := os.OpenFile(filepath.Join(dir, "core.json.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer func() { _ = held.Close() }()
	require.NoError(t, syscall.Flock(int(held.Fd()), syscall.LOCK_EX), "another process holds the lock")
	parent, cancel := context.WithCancel(t.Context())
	ctx := &watched{Context: parent, waiting: make(chan struct{})}
	ran := false
	done := make(chan error, 1)

	go func() {
		done <- files.New(dir).Update(ctx, "core", func(*generated.Kept) (bool, error) {
			ran = true
			return true, nil
		})
	}()
	<-ctx.waiting
	cancel()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
		assert.False(t, ran, "no change without the lock")
	case <-time.After(time.Minute):
		t.Fatal("the wait for the lock outlived its context")
	}
}
