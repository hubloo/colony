// Package copy clones folders by copying them, for a root on a volume that cannot share blocks
// (not APFS): slower than a clone and taking the room of the copy, but the same result.
package copy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/hubloo/colony/internal/cloner"
)

type copier struct{}

// New returns the Cloner that copies.
func New() cloner.Cloner { return &copier{} }

// Clone copies src into dst: folders and files with their modes, links recreated as links and
// never followed, other kinds of files (sockets, pipes, devices) left out, which a clone of an
// install or a build has no use for. A copy that fails removes what it made of dst, so that dst is
// either whole or absent.
func (c *copier) Clone(ctx context.Context, src, dst string) error {
	if _, err := os.Lstat(src); err != nil {
		return fmt.Errorf("clone %s: %w", src, err)
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("clone %s: %w", src, &os.PathError{Op: "copy", Path: dst, Err: fs.ErrExist})
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clone %s: %w", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return fmt.Errorf("clone %s: %w", src, err)
	}
	// The folders are made writable for their entries to be copied into them, and given their
	// modes once they are whole, the deepest first: a read-only folder (the modules of Go) too.
	var folders []folder
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err //nolint:wrapcheck // the context's own error, wrapped once below
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err //nolint:wrapcheck // wrapped once below
		}
		made, err := entry(path, filepath.Join(dst, rel), d)
		if made != nil {
			folders = append(folders, *made)
		}
		return err
	})
	for i := len(folders) - 1; i >= 0 && err == nil; i-- {
		err = os.Chmod(folders[i].path, folders[i].perm)
	}
	if err != nil {
		_ = os.RemoveAll(dst)
		return fmt.Errorf("clone %s: %w", src, err)
	}
	return nil
}

// folder is a folder of the copy and the mode it is given once whole.
type folder struct {
	path string
	perm fs.FileMode
}

// entry copies one entry of the tree, from to to; a folder it made comes back, to be given its
// mode once whole.
func entry(from, to string, d fs.DirEntry) (*folder, error) {
	info, err := d.Info()
	if err != nil {
		return nil, err //nolint:wrapcheck // wrapped once by Clone
	}
	switch mode := info.Mode(); {
	case mode&fs.ModeSymlink != 0:
		target, err := os.Readlink(from)
		if err != nil {
			return nil, err //nolint:wrapcheck // wrapped once by Clone
		}
		return nil, os.Symlink(target, to) //nolint:wrapcheck // wrapped once by Clone
	case mode.IsDir():
		if err := os.Mkdir(to, 0o700); err != nil {
			return nil, err //nolint:wrapcheck // wrapped once by Clone
		}
		return &folder{path: to, perm: mode.Perm()}, nil
	case mode.IsRegular():
		return nil, file(from, to, mode.Perm())
	default:
		return nil, nil
	}
}

// file copies a regular file with its mode.
func file(from, to string, perm fs.FileMode) error {
	in, err := os.Open(from) //nolint:gosec // a file of the folder its caller clones
	if err != nil {
		return err //nolint:wrapcheck // wrapped once by Clone
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm) //nolint:gosec // a file of the clone
	if err != nil {
		return err //nolint:wrapcheck // wrapped once by Clone
	}
	_, err = io.Copy(out, in)
	if closed := out.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err //nolint:wrapcheck // wrapped once by Clone
	}
	// OpenFile applies the umask: the mode is set again as the source has it.
	return os.Chmod(to, perm) //nolint:wrapcheck // wrapped once by Clone
}
