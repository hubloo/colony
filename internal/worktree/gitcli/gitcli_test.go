package gitcli_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/worktree"
	"github.com/hubloo/colony/internal/worktree/gitcli"
	"github.com/hubloo/colony/internal/worktree/worktreetest"
)

func TestTheContractOfFiles(t *testing.T) {
	t.Parallel()
	worktreetest.Run(t, func(*testing.T) worktree.Files { return gitcli.New() })
}

func TestReadingTakesNoLockOfTheIndex(t *testing.T) {
	t.Parallel()
	dir := worktreetest.Repo(t, map[string]string{"a.go": "package a\n"})
	worktreetest.Write(t, dir, "a.go", "package a\n\nvar X = 1\n")
	// A session holding the index: git status would refresh it, and fail on the lock.
	lock := filepath.Join(dir, ".git", "index.lock")
	require.NoError(t, os.WriteFile(lock, nil, 0o600))
	files, err := gitcli.New().Contents(t.Context(), dir)
	require.NoError(t, err)
	assert.Contains(t, files, "a.go")
	modified, err := gitcli.New().Modified(t.Context(), dir)
	require.NoError(t, err)
	assert.Equal(t, []string{"a.go"}, modified)
	_, err = os.Stat(lock)
	require.NoError(t, err, "the lock of the session is left as it is")
}

func TestAnUntrackedRepositoryInsideIsNoneOfTheWorktree(t *testing.T) {
	t.Parallel()
	dir := worktreetest.Repo(t, map[string]string{"a.go": "package a\n"})
	inner := filepath.Join(dir, "inner")
	worktreetest.Git(t, dir, "init", "--quiet", "inner")
	worktreetest.Write(t, inner, "b.go", "package b\n")
	files, err := gitcli.New().Contents(t.Context(), dir)
	require.NoError(t, err)
	assert.Equal(t, []string{"a.go"}, keys(files))
}

func TestTheStatusOfAConflictIsReadAsAChange(t *testing.T) {
	t.Parallel()
	path, sub, ok := gitcli.ParseStatus("u UU N... 100644 100644 100644 100644 h1 h2 h3 conflicted file.go")
	assert.True(t, ok)
	assert.Equal(t, "conflicted file.go", path)
	assert.Empty(t, sub)
	path, sub, ok = gitcli.ParseStatus("1 .M SC.. 160000 160000 160000 h1 h2 vendor/lib")
	assert.True(t, ok)
	assert.Equal(t, "vendor/lib", path)
	assert.Equal(t, "SC..", sub)
	for _, entry := range []string{"", "2 R. N... rest", "! ignored", "1 short"} {
		_, _, ok = gitcli.ParseStatus(entry)
		assert.False(t, ok, entry)
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
