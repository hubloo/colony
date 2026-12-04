// Package gitcli works with git through its command line, the git of the Mac.
package gitcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hubloo/colony/internal/git"
	"github.com/hubloo/colony/pkg/kit/config"
)

// Runner runs git in a folder, with environ added to its environment, and returns what it printed
// on its standard output; its error names the arguments and what git printed on its standard
// error, and wraps the *exec.ExitError of a git that failed.
type Runner func(ctx context.Context, dir string, environ []string, args ...string) ([]byte, error)

// waitDelay is how long git's output is waited for once git has exited: a process it started (a
// credential helper, an ssh) may keep the output open.
const waitDelay = 5 * time.Second

// redirecting are the variables that make git work on another repository, another index or
// another configuration than the one of its folder: a command run from a hook of a caller would
// otherwise act on the caller's repository.
var redirecting = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_CEILING_DIRECTORIES", "GIT_CONFIG",
	"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS",
}

// Run is the Runner of the git of the Mac: in the environment of Colony without the variables that
// redirect git, in the C locale, since Colony reads the messages of git, and never asking on a
// terminal, which the service has not.
func Run(ctx context.Context, dir string, environ []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // git, on the clones and worktrees of Colony
	cmd.Dir = dir
	cmd.Env = append(append(environment(config.Environ()), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0"), environ...)
	cmd.WaitDelay = waitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// environment is environ without the variables that redirect git.
func environment(environ []string) []string {
	kept := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(redirecting, name) || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
			continue
		}
		kept = append(kept, kv)
	}
	return kept
}

// New returns the Git of the git of the Mac.
func New() git.Git { return NewWith(Run) }

// NewWith returns a Git running git through run.
func NewWith(run Runner) git.Git { return &cli{run: run} }

type cli struct {
	run Runner
}

// out runs git and returns its output without the spaces around it.
func (c *cli) out(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := c.run(ctx, dir, nil, args...)
	return strings.TrimSpace(string(out)), err
}

// exitCode is the exit status of a git that failed; -1 for any other error.
func exitCode(err error) int {
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}
	return -1
}

// lines are the lines of an output, without the empty ones.
func lines(out []byte) []string {
	var kept []string
	for line := range strings.SplitSeq(string(out), "\n") {
		if line = strings.TrimRight(line, "\r"); line != "" {
			kept = append(kept, line)
		}
	}
	return kept
}

func (c *cli) InitBare(ctx context.Context, dir, url string) error {
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o750); err != nil {
		return fmt.Errorf("make %s: %w", parent, err)
	}
	if _, err := c.run(ctx, parent, nil, "init", "--bare", "--quiet", dir); err != nil {
		return err
	}
	_, err := c.run(ctx, dir, nil, "remote", "add", "origin", url)
	return err
}

func (c *cli) Fetch(ctx context.Context, dir string, environ []string) error {
	if _, err := c.run(ctx, dir, environ, "fetch", "--prune", "--quiet", "origin"); err != nil {
		return err
	}
	_, err := c.run(ctx, dir, environ, "remote", "set-head", "origin", "--auto")
	return err
}

func (c *cli) Config(ctx context.Context, dir, key string) (string, bool, error) {
	value, err := c.out(ctx, dir, "config", "--local", "--get", key)
	if exitCode(err) == 1 {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (c *cli) SetConfig(ctx context.Context, dir, key, value string) error {
	_, err := c.run(ctx, dir, nil, "config", "--local", key, value)
	return err
}

func (c *cli) UnsetConfig(ctx context.Context, dir, key string) error {
	_, err := c.run(ctx, dir, nil, "config", "--local", "--unset-all", key)
	if exitCode(err) == 5 {
		return nil
	}
	return err
}

func (c *cli) SetWorktreeConfig(ctx context.Context, worktree, key, value string) error {
	_, err := c.run(ctx, worktree, nil, "config", "--worktree", key, value)
	return err
}

func (c *cli) Resolve(ctx context.Context, dir, rev string) (string, error) {
	commit, err := c.out(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	if exitCode(err) == 1 {
		return "", fmt.Errorf("%w: %s", git.ErrNoRef, rev)
	}
	return commit, err
}

func (c *cli) DefaultBranch(ctx context.Context, dir string) (string, error) {
	return c.out(ctx, dir, "symbolic-ref", "refs/remotes/origin/HEAD")
}

func (c *cli) AddWorktree(ctx context.Context, dir string, w git.Worktree) error {
	args := []string{"worktree", "add", "--quiet"}
	if w.Lock != "" {
		args = append(args, "--lock", "--reason", w.Lock)
	}
	switch {
	case w.Branch == "":
		args = append(args, "--detach")
	case w.Track:
		args = append(args, "--track", "-B", w.Branch)
	default:
		args = append(args, "--no-track", "-B", w.Branch)
	}
	_, err := c.run(ctx, dir, nil, append(args, w.Dir, w.Start)...)
	return err
}

func (c *cli) ListWorktrees(ctx context.Context, dir string) ([]git.Listed, error) {
	out, err := c.run(ctx, dir, nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var listed []git.Listed
	// Each worktree is a block of NUL-terminated lines, the blocks separated by an empty line.
	for block := range strings.SplitSeq(string(out), "\x00\x00") {
		var w git.Listed
		bare := false
		for line := range strings.SplitSeq(block, "\x00") {
			field, value, _ := strings.Cut(line, " ")
			switch field {
			case "worktree":
				w.Dir = value
			case "HEAD":
				w.Head = value
			case "branch":
				w.Branch = value
			case "locked":
				w.Locked = true
			case "bare":
				bare = true
			}
		}
		if w.Dir != "" && !bare {
			listed = append(listed, w)
		}
	}
	return listed, nil
}

func (c *cli) UnlockWorktree(ctx context.Context, dir, path string) error {
	_, err := c.run(ctx, dir, nil, "worktree", "unlock", path)
	if err != nil && (strings.Contains(err.Error(), "is not locked") || strings.Contains(err.Error(), "is not a working tree")) {
		return nil
	}
	return err
}

func (c *cli) PruneWorktrees(ctx context.Context, dir string) error {
	_, err := c.run(ctx, dir, nil, "worktree", "prune")
	return err
}

func (c *cli) DeleteBranch(ctx context.Context, dir, branch string) error {
	_, err := c.run(ctx, dir, nil, "branch", "-D", branch)
	if err != nil && strings.Contains(err.Error(), "not found") {
		return nil
	}
	return err
}

func (c *cli) Reset(ctx context.Context, worktree, commit string) error {
	if _, err := c.run(ctx, worktree, nil, "checkout", "--quiet", "--detach", "--force", commit); err != nil {
		return err
	}
	_, err := c.run(ctx, worktree, nil, "clean", "--quiet", "-d", "--force")
	return err
}

// Status leaves nothing out of what a worktree holds but the ignored files, whatever the
// configuration of the user says (status.showUntrackedFiles, diff.ignoreSubmodules): a change it
// would not list is a change a removal would lose.
func (c *cli) Status(ctx context.Context, worktree string) ([]string, error) {
	out, err := c.run(ctx, worktree, nil, "--no-optional-locks", "status", "--porcelain=v1", "-z",
		"--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}
	var changes []string
	fields := strings.Split(string(out), "\x00")
	for i := 0; i < len(fields); i++ {
		if fields[i] == "" {
			continue
		}
		changes = append(changes, fields[i])
		// The path a rename or a copy comes from follows as a field of its own.
		if fields[i][0] == 'R' || fields[i][0] == 'C' {
			i++
		}
	}
	return changes, nil
}

func (c *cli) Unpushed(ctx context.Context, dir, rev string) ([]string, error) {
	out, err := c.run(ctx, dir, nil, "rev-list", rev, "--not", "--remotes=origin")
	if err != nil {
		return nil, err
	}
	return lines(out), nil
}

func (c *cli) Applied(ctx context.Context, dir, upstream, rev string) ([]string, error) {
	out, err := c.run(ctx, dir, nil, "cherry", upstream, rev)
	if err != nil {
		return nil, err
	}
	var commits []string
	for _, line := range lines(out) {
		if commit, ok := strings.CutPrefix(line, "- "); ok {
			commits = append(commits, strings.TrimSpace(commit))
		}
	}
	return commits, nil
}

func (c *cli) MergeBase(ctx context.Context, dir, a, b string) (string, error) {
	return c.out(ctx, dir, "merge-base", a, b)
}

func (c *cli) Diff(ctx context.Context, worktree, from string) ([]string, error) {
	out, err := c.run(ctx, worktree, nil, "diff", "--name-only", "--no-renames", from, "--")
	if err != nil {
		return nil, err
	}
	return lines(out), nil
}

func (c *cli) Untracked(ctx context.Context, worktree string) ([]string, error) {
	out, err := c.run(ctx, worktree, nil, "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	return lines(out), nil
}

func (c *cli) ReadFile(ctx context.Context, dir, rev, path string) ([]byte, error) {
	listed, err := c.out(ctx, dir, "ls-tree", "--name-only", rev, "--", path)
	if err != nil {
		return nil, err
	}
	if listed == "" {
		return nil, fmt.Errorf("%w: %s:%s", git.ErrNoPath, rev, path)
	}
	return c.run(ctx, dir, nil, "cat-file", "blob", rev+":"+path)
}

func (c *cli) Ignored(ctx context.Context, worktree, path string) (bool, error) {
	_, err := c.run(ctx, worktree, nil, "check-ignore", "-q", "--no-index", path)
	if exitCode(err) == 1 {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tracked, err := c.out(ctx, worktree, "ls-files", "--", path)
	if err != nil {
		return false, err
	}
	return tracked == "", nil
}

func (c *cli) Maintain(ctx context.Context, dir string) error {
	_, err := c.run(ctx, dir, nil, "maintenance", "run", "--task=loose-objects", "--task=incremental-repack", "--quiet")
	return err
}

func (c *cli) RemoveStaleLocks(_ context.Context, dir string, before time.Time) ([]string, error) {
	// Walked within the repository: a link in it never leads the removal elsewhere.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("stale locks of %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()
	var removed []string
	err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if filepath.Dir(path) == "objects" && looseObjects(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(d.Name(), ".lock") {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.ModTime().Before(before) {
			return nil //nolint:nilerr // a lock git removed meanwhile
		}
		if err := root.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err //nolint:wrapcheck // wrapped once the walk returns
		}
		removed = append(removed, filepath.Join(dir, path))
		return nil
	})
	if err != nil {
		return removed, fmt.Errorf("stale locks of %s: %w", dir, err)
	}
	slices.Sort(removed)
	return removed, nil
}

// looseObjects says whether a folder of objects/ holds loose objects: two hexadecimal characters.
func looseObjects(name string) bool {
	if len(name) != 2 {
		return false
	}
	for _, r := range name {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}
