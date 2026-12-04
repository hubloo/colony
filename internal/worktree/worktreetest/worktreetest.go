// Package worktreetest is the contract every worktree.Files passes, on real repositories.
package worktreetest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/worktree"
	"github.com/hubloo/colony/pkg/kit/config"
)

// Environ is the environment of the tests without the variables of git (GIT_DIR, GIT_WORK_TREE,
// GIT_INDEX_FILE, GIT_COMMON_DIR…): set by whoever runs the tests (a hook, git rebase --exec), they
// would make git work on that repository, never on the one of the test.
func Environ() []string {
	return slices.DeleteFunc(config.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
}

// Git runs git in dir with a plain identity, nothing signed, and fails the test when it fails.
func Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	base := []string{
		"-c", "user.email=dev@example.com", "-c", "user.name=Dev", "-c", "commit.gpgsign=false",
		"-c", "init.defaultBranch=main", "-c", "protocol.file.allow=always",
	}
	cmd := exec.CommandContext(context.Background(), "git", append(base, args...)...) //nolint:gosec // git on a repository of the contract
	cmd.Dir = dir
	cmd.Env = append(Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

// Write writes a file of dir, its folders made.
func Write(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
}

// Repo makes a repository holding files, committed.
func Repo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	Git(t, dir, "init", "--quiet")
	for name, content := range files {
		Write(t, dir, name, content)
	}
	Git(t, dir, "add", "-A")
	Git(t, dir, "commit", "--quiet", "--allow-empty", "-m", "first")
	return dir
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // a file of the contract
	require.NoError(t, err)
	return string(data)
}

// Run runs the contract against the Files newFiles returns.
func Run(t *testing.T, newFiles func(t *testing.T) worktree.Files) {
	t.Helper()

	t.Run("the contents follow the files as they are", func(t *testing.T) {
		f := newFiles(t)
		files := map[string]string{"a.go": "package a\n", "web/app.ts": "export {}\n", "it's here.txt": "x\n"}
		dir := Repo(t, files)
		first, err := f.Contents(t.Context(), dir)
		require.NoError(t, err)
		assert.Len(t, first, 3)
		again, err := f.Contents(t.Context(), Repo(t, files))
		require.NoError(t, err)
		assert.Equal(t, first, again, "another worktree of the same files")

		Write(t, dir, "web/app.ts", "export const x = 1\n")
		Write(t, dir, "b.go", "package a\n")
		Write(t, dir, ".gitignore", "*.log\n")
		Write(t, dir, "out.log", "noise\n")
		require.NoError(t, os.Remove(filepath.Join(dir, "a.go")))
		now, err := f.Contents(t.Context(), dir)
		require.NoError(t, err)
		assert.NotEqual(t, first["web/app.ts"], now["web/app.ts"], "a file changed, not committed")
		assert.Contains(t, now, "b.go", "a new file git does not ignore")
		assert.NotContains(t, now, "out.log", "nor what git ignores")
		assert.NotContains(t, now, "a.go", "a file deleted")
		assert.Equal(t, first["it's here.txt"], now["it's here.txt"])
	})

	t.Run("a submodule is the commit it has out, and one with changes cannot be read", func(t *testing.T) {
		f := newFiles(t)
		lib := Repo(t, map[string]string{"lib.go": "package lib\n"})
		dir := Repo(t, map[string]string{"main.go": "package main\n"})
		Git(t, dir, "submodule", "--quiet", "add", lib, "vendor/lib")
		Git(t, dir, "commit", "--quiet", "-m", "add lib")
		first, err := f.Contents(t.Context(), dir)
		require.NoError(t, err)
		require.Contains(t, first, "vendor/lib")

		sub := filepath.Join(dir, "vendor", "lib")
		Write(t, sub, "lib.go", "package lib\n\nvar X = 1\n")
		_, err = f.Contents(t.Context(), dir)
		require.ErrorIs(t, err, worktree.ErrModifiedSubmodule, "a change in the submodule")
		Git(t, sub, "commit", "--quiet", "-am", "x")
		moved, err := f.Contents(t.Context(), dir)
		require.NoError(t, err)
		assert.NotEqual(t, first["vendor/lib"], moved["vendor/lib"], "the submodule on another commit")
		assert.Equal(t, Git(t, sub, "rev-parse", "HEAD"), moved["vendor/lib"])

		Write(t, sub, "new.go", "package lib\n")
		_, err = f.Contents(t.Context(), dir)
		require.ErrorIs(t, err, worktree.ErrModifiedSubmodule, "a new file in the submodule")
	})

	t.Run("the contents of no worktree fail", func(t *testing.T) {
		_, err := newFiles(t).Contents(t.Context(), t.TempDir())
		require.Error(t, err)
	})

	t.Run("the modified files are put back as their commit has them", func(t *testing.T) {
		f := newFiles(t)
		dir := Repo(t, map[string]string{"Gemfile.lock": "GEM\n", "gone.txt": "x\n", "-dash.txt": "d\n", "*.txt": "star\n"})
		none, err := f.Modified(t.Context(), dir)
		require.NoError(t, err)
		assert.Empty(t, none)

		Write(t, dir, "Gemfile.lock", "GEM\nCHECKSUMS\n")
		Write(t, dir, "*.txt", "changed\n")
		require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))
		Write(t, dir, "new.txt", "untracked\n")
		Git(t, dir, "add", "Gemfile.lock")
		modified, err := f.Modified(t.Context(), dir)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"Gemfile.lock", "gone.txt", "*.txt"}, modified, "staged or not, deleted too; never untracked")

		require.NoError(t, f.Restore(t.Context(), dir, modified))
		assert.Equal(t, "GEM\n", read(t, dir, "Gemfile.lock"))
		assert.Equal(t, "x\n", read(t, dir, "gone.txt"))
		assert.Equal(t, "star\n", read(t, dir, "*.txt"))
		assert.Equal(t, "d\n", read(t, dir, "-dash.txt"), "a name read as it is, never as a pattern")
		assert.Equal(t, "untracked\n", read(t, dir, "new.txt"))
		after, err := f.Modified(t.Context(), dir)
		require.NoError(t, err)
		assert.Empty(t, after)
	})

	t.Run("the content of a file is kept before it is put back, and given back by its blob", func(t *testing.T) {
		f := newFiles(t)
		dir := Repo(t, map[string]string{"package.json": "{}\n", "gone.txt": "x\n", "keep me.txt": "a\n"})
		Write(t, dir, "package.json", "{\"name\": \"edited\"}\r\n")
		Write(t, dir, "keep me.txt", "edited\n")
		require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))
		saved, err := f.Save(t.Context(), dir, []string{"package.json", "gone.txt", "keep me.txt"})
		require.NoError(t, err)
		assert.NotContains(t, saved, "gone.txt", "nothing to keep of a file that is gone")
		require.NoError(t, f.Restore(t.Context(), dir, []string{"package.json", "gone.txt", "keep me.txt"}))
		assert.Equal(t, "{}\n", read(t, dir, "package.json"))
		for file, content := range map[string]string{"package.json": "{\"name\": \"edited\"}\r\n", "keep me.txt": "edited\n"} {
			cmd := exec.CommandContext(t.Context(), "git", "cat-file", "-p", saved[file]) //nolint:gosec // a blob the contract kept
			cmd.Dir, cmd.Env = dir, Environ()
			blob, err := cmd.Output()
			require.NoError(t, err)
			assert.Equal(t, content, string(blob), "given back byte for byte: %s", file)
		}
		none, err := f.Save(t.Context(), dir, nil)
		require.NoError(t, err)
		assert.Empty(t, none)
		_, err = f.Save(t.Context(), t.TempDir(), []string{"a"})
		require.NoError(t, err, "no file to keep, nothing asked of git")
		notRepo := t.TempDir()
		Write(t, notRepo, "a", "x\n")
		_, err = f.Save(t.Context(), notRepo, []string{"a"})
		require.Error(t, err, "no repository to keep it in")
	})

	t.Run("no worktree has no modified files to read nor put back", func(t *testing.T) {
		f := newFiles(t)
		_, err := f.Modified(t.Context(), t.TempDir())
		require.Error(t, err)
		require.Error(t, f.Restore(t.Context(), t.TempDir(), []string{"a"}))
	})
}
