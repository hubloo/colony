package doctor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// LockFile is the lock of the tools of a root, which colony doctor --fix holds while it installs.
const LockFile = ".lock"

// lockPoll is how often a fix waiting for the tools tries their lock again.
const lockPoll = 100 * time.Millisecond

// hold locks the tools folder, waiting while another process holds it and telling progress once;
// release unlocks it, and the kernel does when the process dies.
func hold(ctx context.Context, tools string, progress func(string)) (release func(), err error) {
	if err := os.MkdirAll(tools, 0o755); err != nil { //nolint:gosec // tools every command reads
		return nil, fmt.Errorf("lock the tools: %w", err)
	}
	file, err := os.OpenFile(filepath.Join(tools, LockFile), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the lock of the tools of the root
	if err != nil {
		return nil, fmt.Errorf("lock the tools: %w", err)
	}
	told := false
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() { _ = file.Close() }, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			_ = file.Close()
			return nil, fmt.Errorf("lock the tools: %w", err)
		}
		if !told {
			progress("waiting for another colony doctor --fix, which installs into " + tools)
			told = true
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, fmt.Errorf("lock the tools: %w", ctx.Err())
		case <-time.After(lockPoll):
		}
	}
}
