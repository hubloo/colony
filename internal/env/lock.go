package env

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockFile holds the lock of path, a file made when missing, until unlock: exclusive, or shared
// with the other shared holders. It holds across processes, and across the goroutines of one,
// each opening the file on its own.
func lockFile(path string, exclusive bool) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // a lock file under the root
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil { //nolint:gosec // a file descriptor fits an int
		_ = f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:gosec // a file descriptor fits an int
		_ = f.Close()
	}, nil
}

// lockRepo holds the lock of a repository, which every write of its bare clone takes (a fetch,
// its configuration, a worktree added or forgotten, a branch deleted), so that two never race on
// the lock files of git.
func (m *Manager) lockRepo(repo Repo) (func(), error) {
	paths, err := PathsOf(m.Paths, repo)
	if err != nil {
		return nil, err
	}
	return lockFile(filepath.Join(paths.Root, ".lock"), true)
}
