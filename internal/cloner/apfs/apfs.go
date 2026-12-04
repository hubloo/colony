// Package apfs clones folders with clonefile(2): one call clones a whole folder, its blocks
// shared with the source until either side changes them, so that a node_modules of a gigabyte is
// cloned in a moment and takes no room until it is written.
package apfs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/hubloo/colony/internal/cloner"
)

type clonefile struct{}

// New returns the Cloner of an APFS volume.
func New() cloner.Cloner { return &clonefile{} }

// Clone clones src into dst with one clonefile, links cloned as links: src and dst are on the
// same APFS volume, and dst does not exist (clonefile refuses it with EEXIST).
func (c *clonefile) Clone(_ context.Context, src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return fmt.Errorf("clone %s: %w", src, err)
	}
	if err := unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW); err != nil {
		return fmt.Errorf("clone %s: %w", src, &os.PathError{Op: "clonefile", Path: dst, Err: err})
	}
	return nil
}

// Supported says whether the volume holding dir clones: a file made in dir is cloned next to
// itself, then both are removed. A volume that is not APFS refuses it (ENOTSUP), and so does any
// failure, which a copy then works around.
func Supported(dir string) bool {
	f, err := os.CreateTemp(dir, ".clone-probe-*")
	if err != nil {
		return false
	}
	src, dst := f.Name(), f.Name()+".clone"
	_ = f.Close()
	defer func() {
		_ = os.Remove(src)
		_ = os.Remove(dst)
	}()
	return unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW) == nil
}
