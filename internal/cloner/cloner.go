// Package cloner clones folders under the root of Colony: the install of base/ into the worktree
// of an environment, the output of a build. The implementations are in the sub-packages named
// after their technology: apfs, which shares the blocks of the folder until either side changes
// them, and copy, for a volume that cannot.
package cloner

import "context"

// Cloner clones a folder.
type Cloner interface {
	// Clone makes dst a copy of src: its folders, files, links (never followed) and their modes.
	// dst must not exist; its parent is made when missing.
	Clone(ctx context.Context, src, dst string) error
}
