package env

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/hubloo/colony/internal/git"
)

// Buffers of base/: base links to one, the other is prepared on the next commit, then swapped in.
// They sit in envs/, at the depth of the worktrees of environments, so that the relative links
// of what they install (the virtual store of pnpm) still lead where they should once cloned there.
const (
	bufferA = ".base-a"
	bufferB = ".base-b"
)

// LockBase holds the base/ of a repository for one pass at a time, across processes, until
// unlock: a pass holds it from PrepareBase to SwapBase, its install between them, so that no
// other pass prepares the buffer it installs.
func (m *Manager) LockBase(repo Repo) (unlock func(), err error) {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return nil, err
	}
	return lockFile(filepath.Join(paths.Root, ".base.lock"), true)
}

// bufferLock is the lock of a buffer of base/: an install cloning from it holds it shared, a pass
// preparing it exclusive.
func bufferLock(dir string) string { return dir + ".lock" }

// holdBase resolves from (base/, a link to its active buffer, or a folder) to the folder it is now,
// and holds that folder shared until release. It resolves again once it holds it: a buffer base/
// no longer links to may be prepared by the next pass, and is let go for the one base/ links to
// then. "" when there is no base/ yet.
func holdBase(from string) (dir string, release func(), err error) {
	for {
		dir, err := filepath.EvalSymlinks(from)
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil, nil
		}
		if err != nil {
			return "", nil, fmt.Errorf("base %s: %w", from, err)
		}
		unlock, err := lockFile(bufferLock(dir), false)
		if err != nil {
			return "", nil, err
		}
		if again, err := filepath.EvalSymlinks(from); err == nil && again == dir {
			return dir, unlock, nil
		}
		unlock()
	}
}

// HoldBase resolves base/ of a repository to the buffer it links to, once, and holds that buffer
// until release: no pass of base/ prepares it meanwhile, so that what reads it (the builds of
// base/) reads one commit from start to end. "" when the repository has no base/ yet.
func (m *Manager) HoldBase(repo Repo) (dir string, release func(), err error) {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return "", nil, err
	}
	return holdBase(paths.Base())
}

// ActiveBase is the buffer base/ links to, "" when there is none yet.
func (m *Manager) ActiveBase(repo Repo) (string, error) {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return "", err
	}
	link := paths.Base()
	target, err := os.Readlink(link)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("base of %s: %w", repo, err)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(link), target)
	}
	return target, nil
}

// PrepareBase checks out the last commit of the default branch in the buffer base/ does not link
// to, unless base/ already holds it; it returns that buffer and whether it changed. It waits for
// the installs still cloning from that buffer, which they resolved before the last swap.
func (m *Manager) PrepareBase(ctx context.Context, repo Repo) (dir string, changed bool, err error) {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return "", false, err
	}
	target, err := m.Git.Resolve(ctx, paths.Git(), "refs/remotes/origin/HEAD")
	if err != nil {
		return "", false, err //nolint:wrapcheck // the error of git names what failed
	}
	active, err := m.ActiveBase(repo)
	if err != nil {
		return "", false, err
	}
	if active != "" {
		if head, err := m.Git.Resolve(ctx, active, "HEAD"); err == nil && head == target {
			return active, false, nil
		}
	}
	dir = filepath.Join(paths.Envs(), bufferA)
	if active == dir {
		dir = filepath.Join(paths.Envs(), bufferB)
	}
	unlock, err := lockFile(bufferLock(dir), true)
	if err != nil {
		return "", false, err
	}
	defer unlock()
	if _, err := os.Stat(dir); err == nil {
		if err := m.Git.Reset(ctx, dir, target); err != nil {
			return "", false, err //nolint:wrapcheck // the error of git names what failed
		}
		return dir, true, nil
	}
	err = m.addWorktree(ctx, repo, git.Worktree{Dir: dir, Start: target, Lock: "colony base"})
	if err != nil {
		return "", false, err
	}
	return dir, true, nil
}

// SwapBase links base/ to a prepared buffer, in one move: a worktree made meanwhile reads the old
// one or the new one, never half of either.
func (m *Manager) SwapBase(repo Repo, dir string) error {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return err
	}
	link := paths.Base()
	tmp := link + ".next"
	_ = os.Remove(tmp)
	if err := os.Symlink(filepath.Join(filepath.Base(filepath.Dir(dir)), filepath.Base(dir)), tmp); err != nil {
		return fmt.Errorf("swap base of %s: %w", repo, err)
	}
	if err := os.Rename(tmp, link); err != nil {
		return fmt.Errorf("swap base of %s: %w", repo, err)
	}
	return nil
}
