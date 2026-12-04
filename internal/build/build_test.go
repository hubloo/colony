package build_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/build"
	"github.com/hubloo/colony/internal/cloner/mocks"
	"github.com/hubloo/colony/internal/machine"
)

// copier clones by copying, as on a volume that is not APFS.
type copier struct{}

func (copier) Clone(_ context.Context, src, dest string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return os.CopyFS(dest, os.DirFS(src))
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o600)
}

func worktree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	return root
}

func TestTheStoreKeepsAnOutputByItsKey(t *testing.T) {
	t.Parallel()
	built := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	now := built
	s := &build.Store{Dir: t.TempDir(), Cloner: copier{}, Now: func() time.Time { return now }}
	root := worktree(t, map[string]string{"dist/app.js": "v1", "dist/assets/logo.svg": "<svg/>"})

	_, _, ok := s.Lookup("web", "k1")
	assert.False(t, ok, "nothing kept yet")

	require.NoError(t, s.Put(t.Context(), "web", "k1", root, "dist"))
	now = built.Add(time.Hour)
	path, meta, ok := s.Lookup("web", "k1")
	require.True(t, ok)
	assert.Equal(t, filepath.Join(s.Dir, "web", "k1", "output"), path)
	assert.Equal(t, built, meta.Built)
	assert.Equal(t, now, meta.Used, "noted used")
	data, err := os.ReadFile(filepath.Join(path, "assets", "logo.svg"))
	require.NoError(t, err)
	assert.Equal(t, "<svg/>", string(data))

	entries, err := os.ReadDir(filepath.Join(s.Dir, "web"))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no folder apart left")
	entries, err = os.ReadDir(filepath.Join(s.Dir, "web", "k1"))
	require.NoError(t, err)
	assert.Len(t, entries, 2, "no temporary meta left")
}

func TestAKeyKeptIsNeverOverwritten(t *testing.T) {
	t.Parallel()
	s := &build.Store{Dir: t.TempDir(), Cloner: copier{}}
	first := worktree(t, map[string]string{"bin/tool": "first"})
	second := worktree(t, map[string]string{"bin/tool": "second"})

	require.NoError(t, s.Put(t.Context(), "tool", "k1", first, "bin/tool"))
	require.NoError(t, s.Put(t.Context(), "tool", "k1", second, "bin/tool"))

	path, _, ok := s.Lookup("tool", "k1")
	require.True(t, ok)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "first", string(data))
}

func TestRunsKeepingOneKeyAtOnceKeepOneOutput(t *testing.T) {
	t.Parallel()
	s := &build.Store{Dir: t.TempDir(), Cloner: copier{}}
	root := worktree(t, map[string]string{"dist/app.js": "v1"})
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() { errs <- s.Put(t.Context(), "web", "k1", root, "dist") })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	entries, err := os.ReadDir(filepath.Join(s.Dir, "web"))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "one output, no folder apart left")
}

func TestAnOutputThroughALinkIsRefused(t *testing.T) {
	t.Parallel()
	outside := worktree(t, map[string]string{"secret": "kept elsewhere"})
	root := worktree(t, map[string]string{"dist/app.js": "v1"})
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "dist", "link")))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "out")))
	cloner := mocks.NewCloner(t)
	s := &build.Store{Dir: t.TempDir(), Cloner: cloner}

	for _, rel := range []string{"dist/link", "out", "out/secret", "../" + filepath.Base(outside), "/etc"} {
		err := s.Put(t.Context(), "web", "k1", root, rel)
		require.ErrorIs(t, err, build.ErrUnsafeOutput, rel)
	}
	require.ErrorIs(t, s.Put(t.Context(), "web", "k1", root, "dist/none"), build.ErrNoOutput)
	_, _, ok := s.Lookup("web", "k1")
	assert.False(t, ok)
}

func TestATargetOrAKeyNeverTakesItsFolderOutOfItsPlace(t *testing.T) {
	t.Parallel()
	root := worktree(t, map[string]string{"dist/app.js": "v1"})
	s := &build.Store{Dir: t.TempDir(), Cloner: mocks.NewCloner(t)}
	for _, parts := range [][2]string{{"..", "k1"}, {"web", "../../k1"}, {"web/app", "k1"}, {"", "k1"}, {"web", "."}} {
		require.ErrorIs(t, s.Put(t.Context(), parts[0], parts[1], root, "dist"), machine.ErrInvalidName, parts)
		_, _, ok := s.Lookup(parts[0], parts[1])
		assert.False(t, ok, parts)
	}
	entries, err := os.ReadDir(s.Dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestAFailedCloneKeepsNothing(t *testing.T) {
	t.Parallel()
	root := worktree(t, map[string]string{"dist/app.js": "v1"})
	cloner := mocks.NewCloner(t)
	cloner.EXPECT().Clone(mock.Anything, filepath.Join(root, "dist"), mock.Anything).Return(errors.New("disk full")).Once()
	s := &build.Store{Dir: t.TempDir(), Cloner: cloner}

	require.ErrorContains(t, s.Put(t.Context(), "web", "k1", root, "dist"), "disk full")

	_, _, ok := s.Lookup("web", "k1")
	assert.False(t, ok)
	entries, err := os.ReadDir(filepath.Join(s.Dir, "web"))
	require.NoError(t, err)
	assert.Empty(t, entries, "no folder apart left")
}

func TestPutFailsWhereItCannotWrite(t *testing.T) {
	t.Parallel()
	root := worktree(t, map[string]string{"dist/app.js": "v1"})
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	require.Error(t, (&build.Store{Dir: file, Cloner: copier{}}).Put(t.Context(), "web", "k1", root, "dist"), "a file in the way")

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "web"), 0o500))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "web"), 0o750) })
	require.Error(t, (&build.Store{Dir: dir, Cloner: copier{}}).Put(t.Context(), "web", "k1", root, "dist"), "a folder it cannot write")

	dir = t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "web", "k1", "junk"), 0o750))
	require.Error(t, (&build.Store{Dir: dir, Cloner: copier{}}).Put(t.Context(), "web", "k1", root, "dist"), "a half-kept key in the way")

	cloner := mocks.NewCloner(t)
	cloner.EXPECT().Clone(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, _, dest string) error {
		return os.Mkdir(filepath.Join(filepath.Dir(dest), "meta.json"), 0o750)
	}).Once()
	require.Error(t, (&build.Store{Dir: t.TempDir(), Cloner: cloner}).Put(t.Context(), "web", "k1", root, "dist"), "its meta cannot be written")
}
