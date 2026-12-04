package gitcli_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/git"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/gittest"
)

func TestContract(t *testing.T) {
	t.Parallel()
	gittest.Run(t, func(*testing.T) git.Git { return gitcli.New() })
}

// failing runs git, but the commands starting with one of prefixes, which fail.
func failing(prefixes ...string) gitcli.Runner {
	return func(ctx context.Context, dir string, environ []string, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		for _, p := range prefixes {
			if strings.HasPrefix(line, p) {
				return nil, errors.New("git failed: " + line)
			}
		}
		return gitcli.Run(ctx, dir, environ, args...)
	}
}

func TestEveryFailureOfGitIsReturned(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	src := gittest.Origin(t)
	bare := gittest.Clone(t, gitcli.New(), src)
	dir := gittest.Worktree(t, gitcli.New(), bare, "colony/a")

	g := gitcli.NewWith(failing("init", "remote add"))
	require.Error(t, g.InitBare(ctx, filepath.Join(t.TempDir(), "a"), src), "init")
	g = gitcli.NewWith(failing("remote add"))
	require.Error(t, g.InitBare(ctx, filepath.Join(t.TempDir(), "b"), src), "remote add")

	g = gitcli.NewWith(failing("fetch"))
	require.Error(t, g.Fetch(ctx, bare, nil))
	g = gitcli.NewWith(failing("remote set-head"))
	require.Error(t, g.Fetch(ctx, bare, nil))

	g = gitcli.NewWith(failing("checkout"))
	require.Error(t, g.Reset(ctx, dir, "HEAD"))
	g = gitcli.NewWith(failing("clean"))
	require.Error(t, g.Reset(ctx, dir, "HEAD"))

	g = gitcli.NewWith(failing("ls-files"))
	ignored, err := g.Ignored(ctx, dir, "docs")
	require.NoError(t, err, "not ignored: ls-files never asked")
	assert.False(t, ignored)
	gittest.Write(t, filepath.Join(dir, "build", "x"), "x")
	_, err = g.Ignored(ctx, dir, "build")
	require.Error(t, err)
	_, err = g.Untracked(ctx, dir)
	require.Error(t, err)

	g = gitcli.NewWith(failing("cat-file"))
	_, err = g.ReadFile(ctx, bare, "origin/main", "README.md")
	require.Error(t, err)
	require.NotErrorIs(t, err, git.ErrNoPath)
}

func TestOutsideARepository(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	g := gitcli.New()
	nowhere := t.TempDir()

	_, _, err := g.Config(ctx, nowhere, "gc.auto")
	require.Error(t, err)
	require.Error(t, g.SetConfig(ctx, nowhere, "gc.auto", "0"))
	require.Error(t, g.UnsetConfig(ctx, nowhere, "gc.auto"))
	require.Error(t, g.SetWorktreeConfig(ctx, nowhere, "gc.auto", "0"))
	_, err = g.Resolve(ctx, nowhere, "HEAD")
	require.Error(t, err)
	require.NotErrorIs(t, err, git.ErrNoRef, "no repository is not a missing ref")
	_, err = g.DefaultBranch(ctx, nowhere)
	require.Error(t, err)
	require.Error(t, g.AddWorktree(ctx, nowhere, git.Worktree{Dir: filepath.Join(nowhere, "wt"), Start: "HEAD"}))
	require.Error(t, g.UnlockWorktree(ctx, nowhere, filepath.Join(nowhere, "wt")))
	require.Error(t, g.PruneWorktrees(ctx, nowhere))
	require.Error(t, g.DeleteBranch(ctx, nowhere, "x"))
	_, err = g.Status(ctx, nowhere)
	require.Error(t, err)
	_, err = g.Unpushed(ctx, nowhere, "HEAD")
	require.Error(t, err)
	_, err = g.Applied(ctx, nowhere, "origin/main", "HEAD")
	require.Error(t, err)
	_, err = g.ListWorktrees(ctx, nowhere)
	require.Error(t, err)
	_, err = g.MergeBase(ctx, nowhere, "a", "b")
	require.Error(t, err)
	_, err = g.Diff(ctx, nowhere, "HEAD")
	require.Error(t, err)
	_, err = g.Untracked(ctx, nowhere)
	require.Error(t, err)
	_, err = g.ReadFile(ctx, nowhere, "HEAD", "README.md")
	require.Error(t, err)
	_, err = g.Ignored(ctx, nowhere, "build")
	require.Error(t, err)
	require.Error(t, g.Maintain(ctx, nowhere))
	_, err = g.RemoveStaleLocks(ctx, filepath.Join(nowhere, "none"), time.Now())
	require.Error(t, err)

	blocked := filepath.Join(t.TempDir(), "file")
	gittest.Write(t, blocked, "x")
	require.Error(t, g.InitBare(ctx, filepath.Join(blocked, "git"), "https://example.com/acme/shop.git"), "no folder for it")
}

func TestStaleLocksOfAnUnreadableFolder(t *testing.T) {
	t.Parallel()
	bare := gittest.Clone(t, gitcli.New(), gittest.Origin(t))
	closed := filepath.Join(bare, "refs", "closed")
	require.NoError(t, os.MkdirAll(closed, 0o700))
	require.NoError(t, os.Chmod(closed, 0o000))
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) }) //nolint:gosec // a folder of the test
	if _, err := os.ReadDir(closed); err == nil {
		t.Skip("the folder stays readable: run as root")
	}
	_, err := gitcli.New().RemoveStaleLocks(t.Context(), bare, time.Now())
	require.Error(t, err)
}

func TestARunnerSaysWhatFailed(t *testing.T) {
	t.Parallel()
	_, err := gitcli.Run(t.Context(), t.TempDir(), nil, "rev-parse", "--git-dir")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "git rev-parse --git-dir")
	assert.Contains(t, err.Error(), "not a git repository", "in English, whatever the language of the Mac")
}

func TestARunnerIgnoresTheVariablesThatRedirectGit(t *testing.T) {
	src := gittest.Origin(t)
	t.Setenv("GIT_DIR", t.TempDir())
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.bare")
	t.Setenv("GIT_CONFIG_VALUE_0", "true")
	out, err := gitcli.Run(t.Context(), src, []string{"COLONY_ADDED=1"}, "rev-parse", "--show-toplevel")
	require.NoError(t, err)
	resolved, err := filepath.EvalSymlinks(src)
	require.NoError(t, err)
	assert.Equal(t, resolved, strings.TrimSpace(string(out)), "the repository of its folder")

	// What git -c gives the commands a hook runs: a status leaving out the untracked files.
	t.Setenv("GIT_DIR", "")
	t.Setenv("GIT_CONFIG_COUNT", "")
	t.Setenv("GIT_CONFIG_PARAMETERS", "'status.showuntrackedfiles'='no' 'core.bare'='true'")
	gittest.Write(t, filepath.Join(src, "new.txt"), "new\n")
	status, err := gitcli.New().Status(t.Context(), src)
	require.NoError(t, err)
	assert.Equal(t, []string{"?? new.txt"}, status)
}
