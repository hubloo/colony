// Package git is how Colony works with git: the bare clone of a repository, fetched from its
// origin, the worktrees of its environments and of base/, and what a worktree holds. Git is the
// work itself, Identity who commits and signs in a worktree, Credentials what reaches origin; the
// implementations are in the sub-packages named after their technology.
package git

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrNoRef is returned for a revision a repository does not have.
	ErrNoRef = errors.New("NO_SUCH_REF")
	// ErrNoPath is returned for a path a commit does not have, and for nothing else: a revision
	// that cannot be read is another error.
	ErrNoPath = errors.New("NO_SUCH_PATH")
)

// Worktree says how a worktree is added to a repository.
type Worktree struct {
	// Dir is the folder of the worktree, which does not exist yet.
	Dir string
	// Start is the commit or the ref it starts from.
	Start string
	// Branch is the local branch it is on, made or reset at Start; the worktree is detached at
	// Start when empty.
	Branch string
	// Track makes Branch follow Start, a branch of origin.
	Track bool
	// Lock is why the worktree is locked, so that no prune forgets it while Colony uses it; it is
	// not locked when empty.
	Lock string
}

// Listed is a worktree a repository records.
type Listed struct {
	// Dir is the folder of the worktree as the repository records it.
	Dir string
	// Head is the commit it is on.
	Head string
	// Branch is the branch it is on, refs/heads/<name>; empty when it is detached.
	Branch string
	// Locked says whether it is locked, which keeps a prune from forgetting it.
	Locked bool
}

// Git works with the bare clones of the repositories and their worktrees.
type Git interface {
	// InitBare makes dir an empty bare repository whose origin is url, every branch of origin
	// fetched into refs/remotes/origin: no local branch.
	InitBare(ctx context.Context, dir, url string) error
	// Fetch fetches every branch of origin into a bare clone, forgets those origin deleted, and
	// records the default branch of origin as refs/remotes/origin/HEAD. environ are variables of
	// the credentials of the fetch (Credentials).
	Fetch(ctx context.Context, dir string, environ []string) error
	// Config is the value of a key of the local configuration of a repository; false when the key
	// is not set.
	Config(ctx context.Context, dir, key string) (string, bool, error)
	// SetConfig sets a key of the local configuration of a repository.
	SetConfig(ctx context.Context, dir, key, value string) error
	// UnsetConfig removes a key of the local configuration of a repository; one not set is no
	// error.
	UnsetConfig(ctx context.Context, dir, key string) error
	// SetWorktreeConfig sets a key of the configuration of one worktree alone, which the
	// repository allows with extensions.worktreeConfig.
	SetWorktreeConfig(ctx context.Context, worktree, key, value string) error
	// Resolve gives the commit a revision names; ErrNoRef when it names none.
	Resolve(ctx context.Context, dir, rev string) (string, error)
	// DefaultBranch is the default branch of origin as last fetched, as the full name of its ref,
	// refs/remotes/origin/<branch>, which no local branch can be taken for.
	DefaultBranch(ctx context.Context, dir string) (string, error)
	// AddWorktree adds a worktree to a repository.
	AddWorktree(ctx context.Context, dir string, w Worktree) error
	// ListWorktrees lists the worktrees a repository records, whether their folder is there or not,
	// but the repository itself.
	ListWorktrees(ctx context.Context, dir string) ([]Listed, error)
	// UnlockWorktree unlocks the worktree at path, whose folder may be gone already; one that is
	// not locked, or no longer a worktree of the repository, is no error.
	UnlockWorktree(ctx context.Context, dir, path string) error
	// PruneWorktrees forgets the worktrees whose folder is gone, but the locked ones.
	PruneWorktrees(ctx context.Context, dir string) error
	// DeleteBranch deletes a local branch; one that does not exist is no error.
	DeleteBranch(ctx context.Context, dir, branch string) error
	// Reset puts a worktree on a commit, detached: every change gone, and every file git neither
	// tracks nor ignores.
	Reset(ctx context.Context, worktree, commit string) error
	// Status lists the changes of a worktree, one each as git status --porcelain writes it (its
	// two letters, then its path, never quoted): changed, staged, deleted and untracked files, those
	// of untracked folders one by one, and submodules, whatever the configuration of the user says
	// to leave out; never the ignored files. None when it is clean.
	Status(ctx context.Context, worktree string) ([]string, error)
	// Unpushed lists the commits reachable from rev that no ref of origin reaches, newest first.
	Unpushed(ctx context.Context, dir, rev string) ([]string, error)
	// Applied lists the commits of rev since its merge base with upstream whose change upstream
	// already holds under another commit (git cherry): a commit merged into upstream by rebase. A
	// merge commit is never listed.
	Applied(ctx context.Context, dir, upstream, rev string) ([]string, error)
	// MergeBase is the best common ancestor of two revisions.
	MergeBase(ctx context.Context, dir, a, b string) (string, error)
	// Diff lists the tracked files of a worktree that differ from a commit, deleted ones included,
	// a renamed file as its two paths.
	Diff(ctx context.Context, worktree, from string) ([]string, error)
	// Untracked lists the files of a worktree git neither tracks nor ignores.
	Untracked(ctx context.Context, worktree string) ([]string, error)
	// ReadFile reads a file as a commit has it; ErrNoPath when the commit has none.
	ReadFile(ctx context.Context, dir, rev, path string) ([]byte, error)
	// Ignored says whether git ignores a path of a worktree and tracks nothing under it.
	Ignored(ctx context.Context, worktree, path string) (bool, error)
	// Maintain packs the loose objects of a repository and repacks its packs incrementally.
	Maintain(ctx context.Context, dir string) error
	// RemoveStaleLocks removes the lock files of a repository unchanged since before, which a git
	// killed in its work left and which make every later git fail, and lists them.
	RemoveStaleLocks(ctx context.Context, dir string, before time.Time) ([]string, error)
}

// Identity is who commits in the worktrees of Colony, and how the commits are signed.
type Identity interface {
	// Settings are the keys of the configuration of the worktree of an environment that say who
	// commits in it and how they sign; none leaves git as the user set it.
	Settings(ctx context.Context, env string) (map[string]string, error)
}

// Credentials are what git reaches origin with.
type Credentials interface {
	// Environ are the variables a git command reaching origin at url runs with, beyond those of
	// Colony; none leaves git to the credentials of the user.
	Environ(ctx context.Context, url string) ([]string, error)
}

// StaleLock is how long a lock file of a repository stays unchanged before Colony takes it for
// left by a git that was killed: git holds one for the time of one change of a ref or of the
// configuration, and Colony's own fetches run under the lock of their repository.
const StaleLock = 10 * time.Minute
