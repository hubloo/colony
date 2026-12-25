package env

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Errors of the link to the worktree of an environment.
var (
	// ErrInvalidLink refuses a path no link can be made at: one that is not absolute, whose folder
	// is not there, or under the root, which Colony alone writes.
	ErrInvalidLink = errors.New("INVALID_LINK")
	// ErrLinkTaken refuses a path that holds something else, which a link would replace.
	ErrLinkTaken = errors.New("LINK_TAKEN")
)

// checkLink refuses a path the link to the worktree dir cannot be made at, before anything is made.
func (m *Manager) checkLink(path, dir string) error {
	if path == "" {
		return nil
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("%w: %q, write its absolute path", ErrInvalidLink, path)
	}
	parent := filepath.Dir(path)
	if info, err := os.Stat(parent); err != nil || !info.IsDir() {
		return fmt.Errorf("%w: %s is not a folder", ErrInvalidLink, parent)
	}
	if SamePath(m.Paths.Root, parent) || within(m.Paths.Root, parent) {
		return fmt.Errorf("%w: %s is under the root of Colony", ErrInvalidLink, path)
	}
	if leadsTo(path, dir) {
		return nil
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil && info.IsDir() {
		if entries, err := os.ReadDir(path); err == nil && len(entries) == 0 {
			return nil
		}
	}
	return taken(path)
}

// link makes the link to the worktree dir at path. It takes the place of an empty folder, which a
// tool may have made there first, or of a link that leads to dir already; never of anything else.
func link(path, dir string) error {
	if path == "" || leadsTo(path, dir) {
		return nil
	}
	// rmdir removes an empty folder and nothing else, whatever came there since it was looked at.
	if err := syscall.Rmdir(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return taken(path)
	}
	if err := os.Symlink(dir, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return taken(path)
		}
		return fmt.Errorf("link the worktree: %w", err)
	}
	return nil
}

// unlink removes the link at path when it still leads to the worktree dir: what someone put there
// since is not Colony's.
func unlink(path, dir string) error {
	if path == "" || !leadsTo(path, dir) {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the link to the worktree: %w", err)
	}
	return nil
}

func taken(path string) error {
	return fmt.Errorf("%w: %s holds something else: name a path that is free, or an empty folder", ErrLinkTaken, path)
}

// leadsTo says whether path is a link to dir, whose folder may be gone.
func leadsTo(path, dir string) bool {
	target, err := os.Readlink(path)
	return err == nil && filepath.IsAbs(target) && SamePath(target, dir)
}
