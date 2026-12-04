package results_test

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/results"
)

func TestTheStoreKeepsSuccesses(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	s := &results.Store{Dir: t.TempDir(), Now: func() time.Time { return at }}
	_, ok := s.Get("cli/cli", "lint", "k1")
	assert.False(t, ok)
	require.NoError(t, s.Put("cli/cli", "test:e2e", "k1", []byte("passed\n"), 3*time.Second))
	hit, ok := s.Get("cli/cli", "test:e2e", "k1")
	require.True(t, ok)
	assert.Equal(t, results.Hit{Log: []byte("passed\n"), Duration: 3 * time.Second, At: at}, hit)
	_, ok = s.Get("cli/go-gh", "test:e2e", "k1")
	assert.False(t, ok, "per repository")

	dir := filepath.Join(s.Dir, "cli", "cli", "test-e2e", "k1")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 2, "no temporary file left")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "output.log"), []byte("passed, then changed\n"), 0o600))
	_, ok = s.Get("cli/cli", "test:e2e", "k1")
	assert.False(t, ok, "an output that is not the one of its result is none")

	require.NoError(t, os.Remove(filepath.Join(dir, "output.log")))
	_, ok = s.Get("cli/cli", "test:e2e", "k1")
	assert.False(t, ok, "a result without its output is none")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "result.json"), []byte("{"), 0o600))
	_, ok = s.Get("cli/cli", "test:e2e", "k1")
	assert.False(t, ok, "a result that cannot be read is none")
}

func TestTheStoreTakesTheClockOfTheMac(t *testing.T) {
	t.Parallel()
	s := &results.Store{Dir: t.TempDir()}
	before := time.Now().UTC()
	require.NoError(t, s.Put("cli/cli", "lint", "k1", nil, time.Second))
	hit, ok := s.Get("cli/cli", "lint", "k1")
	require.True(t, ok)
	assert.False(t, hit.At.Before(before.Truncate(time.Second)))
	assert.Empty(t, hit.Log)
}

// TestRunsKeepingOneKeyAtOnceNeverMixTheirFiles keeps the same key from many runs at once: every
// one succeeds, and what is read is the output of one with its own result.
func TestRunsKeepingOneKeyAtOnceNeverMixTheirFiles(t *testing.T) {
	t.Parallel()
	s := &results.Store{Dir: t.TempDir()}
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := range 32 {
		wg.Go(func() {
			errs <- s.Put("cli/cli", "test", "k1", []byte(fmt.Sprintf("run %d passed\n", i)), time.Duration(i)*time.Second)
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	hit, ok := s.Get("cli/cli", "test", "k1")
	if ok {
		assert.Equal(t, fmt.Sprintf("run %d passed\n", int(hit.Duration/time.Second)), string(hit.Log))
	}
	entries, err := os.ReadDir(filepath.Join(s.Dir, "cli", "cli", "test", "k1"))
	require.NoError(t, err)
	assert.Len(t, entries, 2, "no temporary file left")
}

func TestAPartOfAKeyNeverTakesItsFolderOutOfItsPlace(t *testing.T) {
	t.Parallel()
	s := &results.Store{Dir: t.TempDir()}
	for _, parts := range [][3]string{
		{"cli", "lint", "k1"},
		{"cli/cli/extra", "lint", "k1"},
		{"../..", "lint", "k1"},
		{"cli/..", "lint", "k1"},
		{"cli/cli", "../lint", "k1"},
		{"cli/cli", "lint", "../../k1"},
		{"cli/cli", "lint", ""},
	} {
		require.ErrorIs(t, s.Put(parts[0], parts[1], parts[2], nil, 0), machine.ErrInvalidName, parts)
		_, ok := s.Get(parts[0], parts[1], parts[2])
		assert.False(t, ok, parts)
	}
	entries, err := os.ReadDir(s.Dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestPutFailsWhereItCannotWrite(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	require.Error(t, (&results.Store{Dir: file}).Put("cli/cli", "lint", "k1", nil, 0), "a file in the way of the folder")

	s := &results.Store{Dir: t.TempDir()}
	require.NoError(t, os.MkdirAll(filepath.Join(s.Dir, "cli", "cli", "lint", "k1", "output.log"), 0o750))
	require.Error(t, s.Put("cli/cli", "lint", "k1", nil, 0), "a folder in the way of the output")

	s = &results.Store{Dir: t.TempDir()}
	dir := filepath.Join(s.Dir, "cli", "cli", "lint", "k1")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o750) })
	require.Error(t, s.Put("cli/cli", "lint", "k1", nil, 0), "a folder it cannot write")
}
