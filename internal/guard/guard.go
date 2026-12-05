// Package guard tells an agent working in an environment of Colony which shell commands to run
// through Colony instead: the heavy tools go to its queue, the fetches to colony sync, and what
// would break what the environments share is refused, saying what to run in its place. It reads a
// command the way the shell does, needs no service and knows no agent: an agent hook asks it about
// each command (docs/guard.md).
package guard

import (
	"errors"
	"path/filepath"
	"strings"
)

// ErrCommandRefused is the error of a command the guard refuses.
var ErrCommandRefused = errors.New("COMMAND_REFUSED")

// The rules a refusal names.
const (
	// RuleSyntax refuses a command the shell parser cannot read.
	RuleSyntax = "syntax"
	// RuleUnreadable refuses a command whose program or subcommand the guard cannot tell: hidden in
	// a variable from outside, a substitution, a shell reading a pipe.
	RuleUnreadable = "unreadable"
	// RuleHeavyTool refuses a heavy tool, which runs in the queue of Colony.
	RuleHeavyTool = "heavy-tool"
	// RuleGitSync refuses git fetch and git pull: colony sync fetches the shared clone.
	RuleGitSync = "git-sync"
	// RuleGitStash refuses git stash, whose stack every environment of a repository shares.
	RuleGitStash = "git-stash"
	// RuleGitWorktree refuses git worktree: Colony makes the worktrees.
	RuleGitWorktree = "git-worktree"
	// RuleGitEnvironment refuses pointing git at another repository or index (GIT_DIR, --git-dir).
	RuleGitEnvironment = "git-environment"
	// RuleGitConfig refuses giving git a configuration of its own for one command, which may hide
	// what it runs (an alias).
	RuleGitConfig = "git-config"
	// RuleSharedFolder refuses writing through the shell into what the environments share.
	RuleSharedFolder = "shared-folder"
	// RuleDevice refuses the simulators and the emulators: Colony lends its devices (colony
	// device).
	RuleDevice = "device"
	// RuleDevServer refuses the dev servers: Colony runs the processes of colony.yaml (colony
	// start).
	RuleDevServer = "dev-server"
)

// Command is a command the repository declares in its colony.yaml: its name, a word of the
// vocabulary (test) or one of extra:, and the line it runs.
type Command struct {
	Name string
	Run  string
}

// Context is where a command runs.
type Context struct {
	// Root is the root of Colony: its environments are the folders
	// <Root>/repos/<owner>/<repo>/envs/<env>.
	Root string
	// Home is the home folder of the user, for ~ and $HOME.
	Home string
	// Dir is the folder the command starts in.
	Dir string
	// Commands are the commands of colony.yaml in the repository of the environment; none when the
	// caller does not know them, and the guard then names the vocabulary of Colony.
	Commands []Command
}

// Verdict says whether a command may run, and what to run instead when it may not.
type Verdict struct {
	Allowed bool `json:"allowed"`
	// Rule names the rule that refused the command.
	Rule string `json:"rule,omitempty"`
	// Message says why, then what to run instead.
	Message string `json:"message,omitempty"`
	// Instead are the colony commands to run in its place, when the guard can name them.
	Instead []string `json:"instead,omitempty"`
}

// Check judges a shell command. It judges only in an environment of Colony: a command that
// neither starts in one nor changes to one is allowed, whatever it runs.
func Check(command string, c Context) Verdict {
	c.Root = clean(c.Root)
	c.Home = clean(c.Home)
	c.Dir = clean(c.Dir)
	j := newJudge(c)
	j.script(command)
	if j.refusal == nil {
		return Verdict{Allowed: true}
	}
	return *j.refusal
}

// clean makes a folder absolute and clean; it leaves an empty one empty, and a relative one that
// cannot be made absolute as it is.
func clean(dir string) string {
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return filepath.Clean(dir)
}

// roots returns the root as given, and as its links resolve when they differ: a command may name
// it either way (/var and /private/var, a root linked to a volume of its own).
func roots(root string) []string {
	if root == "" {
		return nil
	}
	out := []string{root}
	if resolved := realPath(root); resolved != root {
		out = append(out, resolved)
	}
	return out
}

// realPath returns path with the links of its longest part that exists resolved: the rest may not
// exist yet (a file a command is about to write).
func realPath(path string) string {
	rest := ""
	for p := path; ; p = filepath.Dir(p) {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(resolved, rest)
		}
		if filepath.Dir(p) == p {
			return path
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// environment returns the folder of the environment path is in, <root>/repos/<owner>/<repo>/envs/<env>
// under the root as given, or "" when it is in none.
func environment(roots []string, path string) string {
	rel, ok := under(roots, path)
	if !ok {
		return ""
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) < 5 || parts[0] != "repos" || parts[3] != "envs" {
		return ""
	}
	return filepath.Join(roots[0], filepath.Join(parts[:5]...))
}

// within says whether path is a root or under one.
func within(roots []string, path string) bool {
	_, ok := under(roots, path)
	return ok
}

// under returns path relative to the root it is in, written as given or through its links.
func under(roots []string, path string) (string, bool) {
	if len(roots) == 0 {
		return "", false
	}
	for _, p := range []string{path, realPath(path)} {
		for _, root := range roots {
			if rel, ok := relative(root, p); ok {
				return rel, true
			}
		}
	}
	return "", false
}

// relative returns path relative to root, when path is root or under it.
func relative(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, filepath.Clean(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}
