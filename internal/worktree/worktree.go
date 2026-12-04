// Package worktree reads and puts back the files of a worktree as git sees them: what they hold,
// for the key of the results of a command, and the tracked files a run of Colony's own changed.
package worktree

import (
	"context"
	"errors"
)

// ErrModifiedSubmodule is returned when a submodule of a worktree has changes of its own, which
// the hashes of its files cannot tell.
var ErrModifiedSubmodule = errors.New("MODIFIED_SUBMODULE")

// Files reads and puts back the files of worktrees.
type Files interface {
	// Contents gives a hash of the content of each file of the worktree dir, by path: those git
	// tracks as they are now, and the new files it does not ignore; a deleted file is left out. A
	// submodule is the commit it has out; ErrModifiedSubmodule when it has changes of its own.
	Contents(ctx context.Context, dir string) (map[string]string, error)
	// Modified lists the tracked files of the worktree dir whose content differs from its commit,
	// submodules aside.
	Modified(ctx context.Context, dir string) ([]string, error)
	// Save keeps the content of files of the worktree dir as they are now in the objects of its
	// repository, and gives the blob of each, by path: what a file was before Colony put it back
	// is never lost. A file that is gone, or no regular file, has none.
	Save(ctx context.Context, dir string, files []string) (map[string]string, error)
	// Restore gives files of the worktree dir, in its index and on disk, the content of its
	// commit.
	Restore(ctx context.Context, dir string, files []string) error
}
