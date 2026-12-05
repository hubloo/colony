package run

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hubloo/colony/internal/queue"
)

// putBackTimeout bounds the git commands putting the tracked files back after a run.
const putBackTimeout = time.Minute

// ownRun says whether a run is one Colony makes to set an environment up or wind it down: its
// install (install:update changes the lockfile on purpose), its migrations, its seeds and the
// commands of cleanup. Such a run leaves the tracked files of its worktree as they were.
func ownRun(name string) bool {
	return name == Install || name == Migrate || strings.HasPrefix(name, FreshMigratePrefix) || strings.HasPrefix(name, SeedPrefix) ||
		strings.HasPrefix(name, OnStop) || strings.HasPrefix(name, OnRemove)
}

// worktreeTurn lets one run at a time change the tracked files of a worktree on Colony's behalf.
type worktreeTurn struct {
	held  chan struct{}
	users int
}

// holdWorktree waits for the turn of a run in a worktree, until the run is replaced or ctx ends,
// and returns what gives the turn to the next. A run replaced while it ran still holds it while
// it stops and puts its files back: the run replacing it lists the files changed before it only
// then, and a lockfile the replaced run wrote is not taken for the developer's. An update of the
// dependencies holds it too, so that no install meanwhile puts back what it changes.
func (r *Runner) holdWorktree(ctx context.Context, lease *queue.Lease, dir string) (func(), error) {
	r.worktreesMu.Lock()
	if r.worktrees == nil {
		r.worktrees = map[string]*worktreeTurn{}
	}
	turn, ok := r.worktrees[dir]
	if !ok {
		turn = &worktreeTurn{held: make(chan struct{}, 1)}
		r.worktrees[dir] = turn
	}
	turn.users++
	r.worktreesMu.Unlock()
	leave := func() {
		r.worktreesMu.Lock()
		defer r.worktreesMu.Unlock()
		if turn.users--; turn.users == 0 {
			delete(r.worktrees, dir)
		}
	}

	select {
	case turn.held <- struct{}{}:
		return func() {
			<-turn.held
			leave()
		}, nil
	case <-lease.Done():
		leave()
		return nil, ErrReplaced
	case <-ctx.Done():
		leave()
		return nil, fmt.Errorf("stopped: %w", ctx.Err())
	}
}

// installFiles are the files an install writes besides those of its install.when, by name: the
// lockfiles and the manifests of the package managers.
var installFiles = []string{
	"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "package-lock.json", "npm-shrinkwrap.json",
	"yarn.lock", "bun.lock", "bun.lockb", "deno.lock", "Gemfile", "Gemfile.lock", "Podfile", "Podfile.lock",
	"go.mod", "go.sum", "go.work.sum", "Cargo.toml", "Cargo.lock", "pyproject.toml", "poetry.lock", "uv.lock",
	"Pipfile.lock", "composer.json", "composer.lock", "pubspec.lock", "mix.lock", "Package.resolved",
	"gradle.lockfile", "flake.lock",
}

// ownFiles says which tracked files a run of Colony's own may have written, and puts back: an
// install, the files of its install.when and the lockfiles and manifests; the others, every file.
// A file changed meanwhile that is none of them is an edit of the agent, left as it is.
func ownFiles(job Job) func(path string) bool {
	if job.Name != Install {
		return func(string) bool { return true }
	}
	var when []string
	if job.File.Install != nil {
		when = job.File.Install.When
	}
	return func(path string) bool {
		return matchesAny(path, when) || slices.Contains(installFiles, filepath.Base(path))
	}
}

// leaveTracked lists the tracked files of the worktree of a run that differ from its commit, and
// returns what, once the run ended, gives every other tracked file it may have written the
// content of the commit back. The content each had is kept first as a blob of the repository, and
// the line naming them in the output and the log of the run says how to get each back: an agent
// writing one while the run ran loses nothing. nil when the worktree is none of git.
func (r *Runner) leaveTracked(ctx context.Context, job Job, p Prepared) func(context.Context) {
	before, err := r.Files.Modified(ctx, p.Dir)
	if err != nil {
		return nil
	}
	own := ownFiles(job)
	return func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, putBackTimeout)
		defer cancel()
		after, err := r.Files.Modified(ctx, p.Dir)
		var changed []string
		for _, file := range after {
			if !slices.Contains(before, file) && own(file) {
				changed = append(changed, file)
			}
		}
		if err == nil && len(changed) == 0 {
			return
		}
		var saved map[string]string
		if err == nil {
			saved, err = r.Files.Save(ctx, p.Dir, changed)
		}
		if err == nil {
			err = r.Files.Restore(ctx, p.Dir, changed)
		}
		message := fmt.Sprintf("%s: put back as the commit has them, the tracked files it changed: %s%s%s\n",
			job.Name, strings.Join(changed, ", "), keeping(job.Name), recovery(changed, saved))
		if err != nil {
			message = fmt.Sprintf("%s: the tracked files it changed are not put back: %v\n", job.Name, err)
		}
		if job.Out != nil {
			_, _ = io.WriteString(job.Out, message)
		}
		if log, err := os.OpenFile(p.Log, os.O_APPEND|os.O_WRONLY, 0); err == nil { //nolint:gosec // the log the command just wrote
			_, _ = log.WriteString(message)
			_ = log.Close()
		}
	}
}

// recovery says how to get back the content each file had before it was put back.
func recovery(files []string, saved map[string]string) string {
	var commands []string
	for _, file := range files {
		if blob, ok := saved[file]; ok {
			commands = append(commands, "git cat-file -p "+blob+" > "+shellQuote(file))
		}
	}
	if len(commands) == 0 {
		return ""
	}
	return "; what they held before: " + strings.Join(commands, "; ")
}

// safeWord is a word the shell reads as it is.
var safeWord = regexp.MustCompile(`^[A-Za-z0-9_./@%+=:,-]+$`)

// shellQuote quotes a word for the shell, when it needs it.
func shellQuote(word string) string {
	if safeWord.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

// keeping says how to keep what a run of Colony's own writes, when there is a way.
func keeping(name string) string {
	switch name {
	case Install:
		return " (colony install --update keeps what it changes)"
	case Migrate:
		return " (colony db migrate keeps what it changes)"
	}
	return ""
}
