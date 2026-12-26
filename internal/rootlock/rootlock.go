// Package rootlock holds the root of Colony for the life of the service: one service per root, so
// that two never share a socket, a queue or a registry.
package rootlock

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"

	"go.uber.org/fx"
	"golang.org/x/sys/unix"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/share"
	"github.com/hubloo/colony/pkg/client"
)

// ErrServiceRunning is returned when another service already holds the root.
var ErrServiceRunning = errors.New("SERVICE_RUNNING")

// Module provides the Lock of the root of the configuration. Every module that reads or writes the
// root depends on the Lock, so that it is taken before any of them runs; its hook, appended first,
// releases it after every other module stopped.
var Module = fx.Module("rootlock", fx.Provide(New))

// Lock is the proof that this process holds the root. The modules that touch the root depend on
// it to be built after it.
type Lock struct {
	// Root is the root held.
	Root string
}

// New creates the folder of the service for its owner only, which the group of a shared root
// crosses to the socket without listing it, and locks the root without waiting,
// failing with ErrServiceRunning when another process holds it. The lock file holds the process id
// of its holder while it holds it, for the message of the next one. The lock is released when lc
// stops, its process id cleared first so that no one reads it as that of a service, and by the
// kernel when the process dies.
func New(lc fx.Lifecycle, cfg config.Config) (Lock, error) {
	file, err := acquire(cfg.Paths(), cfg.Group)
	if err != nil {
		return Lock{}, err
	}
	lc.Append(fx.Hook{OnStop: func(context.Context) error {
		cleared := file.Truncate(0)
		if err := errors.Join(cleared, file.Close()); err != nil {
			return fmt.Errorf("release the root: %w", err)
		}
		return nil
	}})
	return Lock{Root: cfg.Root}, nil
}

// acquire locks the root of paths until the returned file is closed.
func acquire(paths client.Paths, group string) (*os.File, error) {
	if err := os.MkdirAll(paths.Dir(), 0o700); err != nil {
		return nil, fmt.Errorf("create the folder of the service: %w", err)
	}
	// MkdirAll keeps the mode of a folder that already exists, created by hand.
	if err := os.Chmod(paths.Dir(), 0o700); err != nil { //nolint:gosec // a folder needs its execute bit
		return nil, fmt.Errorf("restrict the folder of the service to its owner: %w", err)
	}
	if group != "" {
		if err := share.Open(paths.Dir(), group, 0o710); err != nil {
			return nil, err
		}
	}
	file, err := os.OpenFile(paths.Lock(), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // under the root of the configuration
	if err != nil {
		return nil, fmt.Errorf("open the lock of the root: %w", err)
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("another colony service%s is running on %s: %w", holder(paths.Lock()), paths.Root, ErrServiceRunning)
		}
		return nil, fmt.Errorf("lock the root: %w", err)
	}
	if err := writePID(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func writePID(file *os.File) error {
	if err := file.Truncate(0); err != nil {
		return fmt.Errorf("write the process id in the lock of the root: %w", err)
	}
	if _, err := file.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		return fmt.Errorf("write the process id in the lock of the root: %w", err)
	}
	return nil
}

// holder names the process that holds the lock at path, as " (pid 123)", or nothing when the lock
// does not say.
func holder(path string) string {
	data, err := os.ReadFile(path) //nolint:gosec // under the root of the configuration
	if err != nil {
		return ""
	}
	pid, err := strconv.Atoi(string(bytes.TrimSpace(data)))
	if err != nil {
		return ""
	}
	return fmt.Sprintf(" (pid %d)", pid)
}
