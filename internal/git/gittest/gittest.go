// Package gittest is the contract suite of git.Git: every implementation runs it against real
// repositories in temporary folders.
package gittest

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/git"
	"github.com/hubloo/colony/pkg/kit/config"
)

// Run runs the contract of git.Git on the implementations newGit gives.
func Run(t *testing.T, newGit func(t *testing.T) git.Git) {
	t.Helper()
	t.Run("a bare clone fetches every branch of origin and no local one", func(t *testing.T) {
		t.Parallel()
		g := newGit(t)
		src := Origin(t)
		bare := filepath.Join(t.TempDir(), "deep", "git")
		require.NoError(t, g.InitBare(t.Context(), bare, src))
		require.NoError(t, g.Fetch(t.Context(), bare, nil))
		assert.Equal(t, "true", Exec(t, bare, "rev-parse", "--is-bare-repository"))
		assert.Empty(t, Exec(t, bare, "for-each-ref", "refs/heads"), "no local branch frozen on the day of the clone")
		assert.Equal(t, Exec(t, src, "rev-parse", "main"), Exec(t, bare, "rev-parse", "refs/remotes/origin/main"))
		assert.Equal(t, Exec(t, src, "rev-parse", "feat/x"), Exec(t, bare, "rev-parse", "refs/remotes/origin/feat/x"))
		head, err := g.DefaultBranch(t.Context(), bare)
		require.NoError(t, err)
		assert.Equal(t, "refs/remotes/origin/main", head)
		Exec(t, bare, "branch", "origin/main", "refs/remotes/origin/feat/x")
		head, err = g.DefaultBranch(t.Context(), bare)
		require.NoError(t, err)
		assert.Equal(t, "refs/remotes/origin/main", head, "never mistaken for a local branch of the same name")
		Exec(t, bare, "branch", "-D", "origin/main")

		Exec(t, src, "branch", "-D", "feat/x")
		require.NoError(t, g.Fetch(t.Context(), bare, []string{"COLONY_TEST_FETCH=1"}))
		_, err = g.Resolve(t.Context(), bare, "refs/remotes/origin/feat/x")
		require.ErrorIs(t, err, git.ErrNoRef, "a branch deleted on origin is forgotten")
	})

	t.Run("the configuration of a repository and of a worktree", func(t *testing.T) {
		t.Parallel()
		g := newGit(t)
		bare := Clone(t, g, Origin(t))
		_, ok, err := g.Config(t.Context(), bare, "colony.missing")
		require.NoError(t, err)
		assert.False(t, ok)
		require.NoError(t, g.SetConfig(t.Context(), bare, "gc.auto", "0"))
		value, ok, err := g.Config(t.Context(), bare, "gc.auto")
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, "0", value)
		require.NoError(t, g.UnsetConfig(t.Context(), bare, "gc.auto"))
		require.NoError(t, g.UnsetConfig(t.Context(), bare, "gc.auto"), "a key not set is no error")
		_, ok, err = g.Config(t.Context(), bare, "gc.auto")
		require.NoError(t, err)
		assert.False(t, ok)

		require.NoError(t, g.SetConfig(t.Context(), bare, "extensions.worktreeConfig", "true"))
		dir := filepath.Join(t.TempDir(), "wt")
		require.NoError(t, g.AddWorktree(t.Context(), bare, git.Worktree{Dir: dir, Start: "origin/main", Branch: "colony/a"}))
		require.NoError(t, g.SetWorktreeConfig(t.Context(), dir, "colony.environment", "a"))
		assert.Equal(t, "a", Exec(t, dir, "config", "--worktree", "--get", "colony.environment"))
		_, ok, err = g.Config(t.Context(), bare, "colony.environment")
		require.NoError(t, err)
		assert.False(t, ok, "the worktree's alone")
	})

	t.Run("revisions", func(t *testing.T) {
		t.Parallel()
		g := newGit(t)
		src := Origin(t)
		bare := Clone(t, g, src)
		commit, err := g.Resolve(t.Context(), bare, "refs/remotes/origin/main")
		require.NoError(t, err)
		assert.Equal(t, Exec(t, src, "rev-parse", "main"), commit)
		_, err = g.Resolve(t.Context(), bare, "refs/remotes/origin/nope")
		require.ErrorIs(t, err, git.ErrNoRef)
		base, err := g.MergeBase(t.Context(), bare, "origin/main", "origin/feat/x")
		require.NoError(t, err)
		assert.Equal(t, Exec(t, src, "merge-base", "main", "feat/x"), base)
	})

	t.Run("worktrees on a branch, tracking origin, detached, locked", func(t *testing.T) {
		t.Parallel()
		g := newGit(t)
		src := Origin(t)
		bare := Clone(t, g, src)
		root := t.TempDir()

		own := filepath.Join(root, "own")
		require.NoError(t, g.AddWorktree(t.Context(), bare, git.Worktree{Dir: own, Start: "origin/main", Branch: "colony/own", Lock: "colony env own"}))
		assert.Equal(t, "colony/own", Exec(t, own, "branch", "--show-current"))
		_, err := ExecErr(t, own, "rev-parse", "--abbrev-ref", "@{upstream}")
		require.Error(t, err, "a new branch follows nothing")
		assert.Contains(t, Exec(t, bare, "worktree", "list", "--porcelain"), "locked colony env own")

		taken := filepath.Join(root, "taken")
		require.NoError(t, g.AddWorktree(t.Context(), bare, git.Worktree{Dir: taken, Start: "origin/feat/x", Branch: "feat/x", Track: true}))
		assert.Equal(t, "origin/feat/x", Exec(t, taken, "rev-parse", "--abbrev-ref", "@{upstream}"))

		detached := filepath.Join(root, "detached")
		require.NoError(t, g.AddWorktree(t.Context(), bare, git.Worktree{Dir: detached, Start: "origin/main"}))
		assert.Empty(t, Exec(t, detached, "branch", "--show-current"))

		listed, err := g.ListWorktrees(t.Context(), bare)
		require.NoError(t, err)
		require.Len(t, listed, 3, "the worktrees, never the bare clone itself")
		byDir := map[string]git.Listed{}
		for _, w := range listed {
			real, err := filepath.EvalSymlinks(w.Dir)
			require.NoError(t, err)
			byDir[real] = w
		}
		realOf := func(dir string) string {
			real, err := filepath.EvalSymlinks(dir)
			require.NoError(t, err)
			return real
		}
		assert.Equal(t, git.Listed{Dir: byDir[realOf(own)].Dir, Head: Exec(t, own, "rev-parse", "HEAD"), Branch: "refs/heads/colony/own", Locked: true}, byDir[realOf(own)])
		assert.Equal(t, "refs/heads/feat/x", byDir[realOf(taken)].Branch)
		assert.False(t, byDir[realOf(taken)].Locked)
		assert.Empty(t, byDir[realOf(detached)].Branch, "detached")

		// A folder moved away, then unlocked by its old path and pruned: the clone forgets it.
		require.NoError(t, os.Rename(own, filepath.Join(root, "trash")))
		listed, err = g.ListWorktrees(t.Context(), bare)
		require.NoError(t, err)
		assert.Len(t, listed, 3, "a worktree whose folder is gone is still listed")
		require.NoError(t, g.UnlockWorktree(t.Context(), bare, own))
		require.NoError(t, g.UnlockWorktree(t.Context(), bare, own), "unlocked already")
		require.NoError(t, g.UnlockWorktree(t.Context(), bare, detached), "never locked")
		require.NoError(t, g.PruneWorktrees(t.Context(), bare))
		list := Exec(t, bare, "worktree", "list", "--porcelain")
		assert.NotContains(t, list, own)
		assert.Contains(t, list, detached, "a worktree still there stays")
		require.NoError(t, g.UnlockWorktree(t.Context(), bare, own), "no longer a worktree")

		require.NoError(t, g.DeleteBranch(t.Context(), bare, "colony/own"))
		require.NoError(t, g.DeleteBranch(t.Context(), bare, "colony/own"), "gone already")
		assert.Empty(t, Exec(t, bare, "branch", "--list", "colony/own"))
	})

	t.Run("reset, status, diff and untracked files", func(t *testing.T) {
		t.Parallel()
		g := newGit(t)
		src := Origin(t)
		bare := Clone(t, g, src)
		dir := Worktree(t, g, bare, "colony/a")

		status, err := g.Status(t.Context(), dir)
		require.NoError(t, err)
		assert.Empty(t, status, "clean")
		diff, err := g.Diff(t.Context(), dir, "HEAD")
		require.NoError(t, err)
		assert.Empty(t, diff)

		Write(t, filepath.Join(dir, "README.md"), "changed\n")
		require.NoError(t, os.Remove(filepath.Join(dir, "docs", "guide.md")))
		Exec(t, dir, "mv", "app.go", "main.go")
		Write(t, filepath.Join(dir, "new.txt"), "new\n")
		Write(t, filepath.Join(dir, "build", "out.bin"), "ignored\n")

		status, err = g.Status(t.Context(), dir)
		require.NoError(t, err)
		assert.Contains(t, status, " M README.md")
		assert.Contains(t, status, " D docs/guide.md")
		assert.Contains(t, status, "?? new.txt")
		assert.NotContains(t, strings.Join(status, "\n"), "build", "never the ignored files")
		diff, err = g.Diff(t.Context(), dir, "HEAD")
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"README.md", "app.go", "docs/guide.md", "main.go"}, diff, "a deletion counts, a rename is its two paths")
		untracked, err := g.Untracked(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, []string{"new.txt"}, untracked)

		head, err := g.Resolve(t.Context(), bare, "origin/main")
		require.NoError(t, err)
		require.NoError(t, g.Reset(t.Context(), dir, head))
		status, err = g.Status(t.Context(), dir)
		require.NoError(t, err)
		assert.Empty(t, status)
		assert.NoFileExists(t, filepath.Join(dir, "new.txt"))
		assert.FileExists(t, filepath.Join(dir, "build", "out.bin"), "the ignored files stay")
		assert.Empty(t, Exec(t, dir, "branch", "--show-current"), "detached")
	})

	t.Run("status lists what the configuration of the user leaves out", func(t *testing.T) {
		t.Parallel()
		g := newGit(t)
		bare := Clone(t, g, Origin(t))
		dir := Worktree(t, g, bare, "colony/a")
		Exec(t, bare, "config", "status.showUntrackedFiles", "no")
		Exec(t, bare, "config", "core.quotePath", "true")
		Write(t, filepath.Join(dir, "new.txt"), "new\n")
		Write(t, filepath.Join(dir, "notes", "a b.txt"), "new\n")
		Write(t, filepath.Join(dir, "notes", "é.txt"), "new\n")
		Exec(t, dir, "mv", "app.go", "main.go")

		status, err := g.Status(t.Context(), dir)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"?? new.txt", "?? notes/a b.txt", "?? notes/é.txt", "R  main.go"}, status,
			"untracked files one by one, whatever status.showUntrackedFiles says, never quoted; a rename once")
	})

	t.Run("commits origin lacks", func(t *testing.T) {
		t.Parallel()
		g := newGit(t)
		src := Origin(t)
		bare := Clone(t, g, src)
		dir := Worktree(t, g, bare, "colony/a")

		none, err := g.Unpushed(t.Context(), bare, "colony/a")
		require.NoError(t, err)
		assert.Empty(t, none)

		Write(t, filepath.Join(dir, "work.txt"), "work\n")
		Exec(t, dir, "add", "work.txt")
		Commit(t, dir, "work")
		work := Exec(t, dir, "rev-parse", "HEAD")
		unpushed, err := g.Unpushed(t.Context(), bare, "colony/a")
		require.NoError(t, err)
		assert.Equal(t, []string{work}, unpushed)
		applied, err := g.Applied(t.Context(), bare, "refs/remotes/origin/main", "colony/a")
		require.NoError(t, err)
		assert.Empty(t, applied, "origin holds none of its changes")

		// Merged by rebase: origin's main, moved on meanwhile, holds the same change under another
		// commit.
		Exec(t, src, "checkout", "--quiet", "main")
		Write(t, filepath.Join(src, "other.txt"), "other\n")
		Exec(t, src, "add", "other.txt")
		Commit(t, src, "other")
		Exec(t, src, "fetch", "--quiet", bare, "colony/a")
		Exec(t, src, "-c", "user.email=dev@example.com", "-c", "user.name=Dev", "cherry-pick", "FETCH_HEAD")
		require.NoError(t, g.Fetch(t.Context(), bare, nil))
		applied, err = g.Applied(t.Context(), bare, "refs/remotes/origin/main", "colony/a")
		require.NoError(t, err)
		assert.Equal(t, []string{work}, applied, "its patch is in origin's main")

		// A merge commit: never among the applied ones, whatever its change.
		Exec(t, dir, "-c", "user.email=dev@example.com", "-c", "user.name=Dev", "merge", "--quiet", "--no-ff", "-m", "merge", "origin/feat/x")
		merge := Exec(t, dir, "rev-parse", "HEAD")
		applied, err = g.Applied(t.Context(), bare, "refs/remotes/origin/main", "colony/a")
		require.NoError(t, err)
		assert.NotContains(t, applied, merge)
		unpushed, err = g.Unpushed(t.Context(), bare, "colony/a")
		require.NoError(t, err)
		assert.Contains(t, unpushed, merge)
		Exec(t, dir, "reset", "--quiet", "--hard", work)
		unpushed, err = g.Unpushed(t.Context(), bare, "colony/a")
		require.NoError(t, err)
		assert.Equal(t, []string{work}, unpushed, "no ref of origin reaches the commit itself")

		// Pushed: a ref of origin reaches it.
		Exec(t, dir, "push", "--quiet", "origin", "colony/a")
		unpushed, err = g.Unpushed(t.Context(), bare, "colony/a")
		require.NoError(t, err)
		assert.Empty(t, unpushed)
	})

	t.Run("a file as a commit has it", func(t *testing.T) {
		t.Parallel()
		g := newGit(t)
		bare := Clone(t, g, Origin(t))
		data, err := g.ReadFile(t.Context(), bare, "origin/main", "README.md")
		require.NoError(t, err)
		assert.Equal(t, "# acme\n", string(data), "exactly, its last newline kept")
		data, err = g.ReadFile(t.Context(), bare, "origin/main", "docs/guide.md")
		require.NoError(t, err)
		assert.Equal(t, "guide\n", string(data))
		_, err = g.ReadFile(t.Context(), bare, "origin/main", "colony.yaml")
		require.ErrorIs(t, err, git.ErrNoPath)
		_, err = g.ReadFile(t.Context(), bare, "origin/nope", "README.md")
		require.Error(t, err)
		require.NotErrorIs(t, err, git.ErrNoPath, "a revision that cannot be read is never a missing file")
	})

	t.Run("ignored paths", func(t *testing.T) {
		t.Parallel()
		g := newGit(t)
		bare := Clone(t, g, Origin(t))
		dir := Worktree(t, g, bare, "colony/a")
		Write(t, filepath.Join(dir, "build", "out.bin"), "x")
		ignored, err := g.Ignored(t.Context(), dir, "build")
		require.NoError(t, err)
		assert.True(t, ignored)
		ignored, err = g.Ignored(t.Context(), dir, "docs")
		require.NoError(t, err)
		assert.False(t, ignored, "tracked")
		ignored, err = g.Ignored(t.Context(), dir, "vendor")
		require.NoError(t, err)
		assert.False(t, ignored, "ignored but holding a tracked file")
	})

	t.Run("maintenance packs the loose objects", func(t *testing.T) {
		t.Parallel()
		g := newGit(t)
		src := Origin(t)
		bare := Clone(t, g, src)
		dir := Worktree(t, g, bare, "colony/a")
		for _, name := range []string{"a", "b", "c"} {
			Write(t, filepath.Join(dir, name+".txt"), name+"\n")
			Exec(t, dir, "add", name+".txt")
			Commit(t, dir, name)
		}
		assert.NotEqual(t, "0", loose(t, bare))
		// The first pass packs the loose objects, the next removes them: a git reading one meanwhile
		// finds it either way.
		require.NoError(t, g.Maintain(t.Context(), bare))
		require.NoError(t, g.Maintain(t.Context(), bare))
		assert.Equal(t, "0", loose(t, bare), "no loose object left")
		assert.Equal(t, "c\n", Exec(t, dir, "show", "HEAD:c.txt")+"\n", "nothing lost")
	})

	t.Run("stale lock files", func(t *testing.T) {
		t.Parallel()
		g := newGit(t)
		bare := Clone(t, g, Origin(t))
		old := time.Now().Add(-time.Hour)
		stale := []string{filepath.Join(bare, "refs", "heads", "x.lock"), filepath.Join(bare, "packed-refs.lock")}
		for _, path := range stale {
			Write(t, path, "")
			require.NoError(t, os.Chtimes(path, old, old))
		}
		fresh := filepath.Join(bare, "config.lock")
		Write(t, fresh, "")
		removed, err := g.RemoveStaleLocks(t.Context(), bare, time.Now().Add(-git.StaleLock))
		require.NoError(t, err)
		assert.ElementsMatch(t, stale, removed)
		for _, path := range stale {
			assert.NoFileExists(t, path)
		}
		assert.FileExists(t, fresh, "a lock git may still hold")
		removed, err = g.RemoveStaleLocks(t.Context(), bare, time.Now().Add(-git.StaleLock))
		require.NoError(t, err)
		assert.Empty(t, removed)
	})
}

// Origin makes a repository on main, with a README, a guide, a Go file, a .gitignore of build/
// and vendor/ (vendor holding a tracked file), and a branch feat/x one commit ahead.
func Origin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	Exec(t, dir, "init", "--quiet", "--initial-branch", "main")
	Exec(t, dir, "config", "user.email", "dev@example.com")
	Exec(t, dir, "config", "user.name", "Dev")
	Exec(t, dir, "config", "commit.gpgsign", "false")
	Write(t, filepath.Join(dir, "README.md"), "# acme\n")
	Write(t, filepath.Join(dir, "docs", "guide.md"), "guide\n")
	Write(t, filepath.Join(dir, "app.go"), "package app\n")
	Write(t, filepath.Join(dir, ".gitignore"), "build/\nvendor/\n")
	Write(t, filepath.Join(dir, "vendor", "kept.txt"), "kept\n")
	Exec(t, dir, "add", "-A")
	Exec(t, dir, "add", "--force", "vendor/kept.txt")
	Commit(t, dir, "first")
	Exec(t, dir, "checkout", "--quiet", "-b", "feat/x")
	Write(t, filepath.Join(dir, "feature.txt"), "feature\n")
	Exec(t, dir, "add", "-A")
	Commit(t, dir, "feature")
	Exec(t, dir, "checkout", "--quiet", "main")
	return dir
}

// Clone makes a bare clone of src with g, fetched, running no hook of the user.
func Clone(t *testing.T, g git.Git, src string) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "git")
	require.NoError(t, g.InitBare(t.Context(), bare, src))
	Exec(t, bare, "config", "core.hooksPath", "/dev/null")
	require.NoError(t, g.Fetch(t.Context(), bare, nil))
	return bare
}

// Worktree adds a worktree of bare on a new branch from origin/main.
func Worktree(t *testing.T, g git.Git, bare, branch string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "wt")
	require.NoError(t, g.AddWorktree(t.Context(), bare, git.Worktree{Dir: dir, Start: "origin/main", Branch: branch}))
	return dir
}

// Commit commits what is staged in dir, as a made-up developer, unsigned.
func Commit(t *testing.T, dir, message string) {
	t.Helper()
	Exec(t, dir, "-c", "user.email=dev@example.com", "-c", "user.name=Dev", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", message)
}

// Write writes a file, making its folder.
func Write(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// Exec runs git in dir and returns its output, trimmed.
func Exec(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := ExecErr(t, dir, args...)
	require.NoError(t, err)
	return out
}

// ExecErr runs git in dir and returns its output, trimmed, and its error. It reads no
// configuration of the user nor of the Mac, so that the repositories of a test are the same
// everywhere, and none of the variables of git of whoever runs the tests (environ).
func ExecErr(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // git, in the folders of a test
	cmd.Dir = dir
	cmd.Env = append(environ(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", &execError{args: args, out: strings.TrimSpace(string(out)), err: err}
	}
	return strings.TrimSpace(string(out)), nil
}

// environ is the environment of the tests without the variables of git (GIT_DIR, GIT_WORK_TREE,
// GIT_INDEX_FILE, GIT_COMMON_DIR…): set by whoever runs the tests (a hook, git rebase --exec), they
// would make git work on that repository, never on the one of the test.
func environ() []string {
	return slices.DeleteFunc(config.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
}

// loose is how many loose objects a repository holds.
func loose(t *testing.T, dir string) string {
	t.Helper()
	for _, line := range strings.Split(Exec(t, dir, "count-objects", "-v"), "\n") {
		if count, ok := strings.CutPrefix(line, "count: "); ok {
			return count
		}
	}
	t.Fatalf("count-objects of %s gives no count", dir)
	return ""
}

type execError struct {
	args []string
	out  string
	err  error
}

func (e *execError) Error() string {
	return "git " + strings.Join(e.args, " ") + ": " + e.err.Error() + ": " + e.out
}

func (e *execError) Unwrap() error { return e.err }
