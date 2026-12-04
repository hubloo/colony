package gitcli_test

import (
	"os"
	"path/filepath"
	"strings"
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

func TestALinkIsHashedAsGitRecordsIt(t *testing.T) {
	t.Parallel()
	for name, target := range map[string]func(t *testing.T, dir string) string{
		"to a folder": func(t *testing.T, dir string) string {
			t.Helper()
			require.NoError(t, os.Mkdir(filepath.Join(dir, "shared"), 0o750))
			worktreetest.Write(t, filepath.Join(dir, "shared"), "c.go", "package c\n")
			return "shared"
		},
		"to nowhere": func(*testing.T, string) string { return "missing/file" },
		"to a file":  func(*testing.T, string) string { return "a.go" },
		"out of the worktree": func(t *testing.T, _ string) string {
			t.Helper()
			return t.TempDir()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := worktreetest.Repo(t, map[string]string{"a.go": "package a\n"})
			to := target(t, dir)
			require.NoError(t, os.Symlink(to, filepath.Join(dir, "link")))

			files, err := gitcli.New().Contents(t.Context(), dir)
			require.NoError(t, err, "an untracked link is read, never followed")
			worktreetest.Git(t, dir, "add", "link")
			staged := strings.Fields(worktreetest.Git(t, dir, "ls-files", "--stage", "--", "link"))
			require.Len(t, staged, 4)
			assert.Equal(t, "120000", staged[0])
			assert.Equal(t, staged[1], files["link"], "the blob git records: the path the link holds")

			worktreetest.Git(t, dir, "commit", "--quiet", "-m", "link")
			require.NoError(t, os.Remove(filepath.Join(dir, "link")))
			require.NoError(t, os.Symlink(to+"-elsewhere", filepath.Join(dir, "link")))
			again, err := gitcli.New().Contents(t.Context(), dir)
			require.NoError(t, err)
			assert.NotEqual(t, files["link"], again["link"], "a link leading elsewhere is a change")
		})
	}
}

func TestALinkIsNeverFollowed(t *testing.T) {
	t.Parallel()
	dir := worktreetest.Repo(t, map[string]string{"a.go": "package a\n"})
	require.NoError(t, os.Symlink("a.go", filepath.Join(dir, "link")))
	files, err := gitcli.New().Contents(t.Context(), dir)
	require.NoError(t, err)
	worktreetest.Write(t, dir, "a.go", "package a\n\nvar X = 1\n")
	again, err := gitcli.New().Contents(t.Context(), dir)
	require.NoError(t, err)
	assert.Equal(t, files["link"], again["link"], "what it leads to changed, not the link")
	assert.NotEqual(t, files["a.go"], again["a.go"])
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
