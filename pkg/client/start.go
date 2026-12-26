package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// exitRefused is the exit code of a service refused because another holds the root
	// (docs/conventions/go-style.md).
	exitRefused = 2
	// pollInterval is how often a client starting the service looks for its socket, and for the
	// start lock another client holds.
	pollInterval = 20 * time.Millisecond
	// refusedPause is how long a client waits for the service holding the root, which refused the
	// one it started, before it starts one again: that service may be stopping.
	refusedPause = 250 * time.Millisecond
	// probeTimeout bounds a dial that checks whether the socket answers.
	probeTimeout = time.Second
	// maxLogSize is the size past which the log of the service is moved to <log>.1 when a client
	// starts the service.
	maxLogSize = 10 << 20
)

// start starts the service and waits until it answers on its socket, within the start timeout.
// It holds the start lock meanwhile, so that clients starting the service at once start one: the
// others find it answering once they hold the lock. A service refused because another holds the
// root makes the client wait for that one, and start one again if it stopped instead. The service of
// a root another account serves is that account's to start (docs/shared-root.md): what this one
// started would run, and write there, as this account.
func (c *Client) start(ctx context.Context) error {
	if owner, other := ownedByAnother(c.paths.Dir()); other {
		return fmt.Errorf("%w: nothing answers on %s, and its service is started by the account it belongs to (%s)",
			ErrNotRunning, c.paths.Socket(), owner)
	}
	ctx, cancel := context.WithTimeout(ctx, c.startTimeout)
	defer cancel()
	if err := os.MkdirAll(c.paths.Dir(), 0o700); err != nil {
		return fmt.Errorf("%w: create the folder of the service: %w", ErrStartFailed, err)
	}
	unlock, err := lockFile(ctx, c.paths.StartLock())
	if err != nil && errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		return fmt.Errorf("%w: another client is starting the service, which does not answer on %s yet; its log is %s",
			ErrStartFailed, c.paths.Socket(), c.paths.Log())
	}
	if err != nil {
		return c.notStarted(ctx, fmt.Errorf("take the start lock: %w", err))
	}
	defer unlock()
	c.mu.Lock()
	c.checked = false
	c.mu.Unlock()

	socket := c.paths.Socket()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	var exited <-chan int
	next := time.Now()
	for {
		if answers(ctx, socket) {
			return nil
		}
		if exited == nil && !time.Now().Before(next) {
			if exited, err = c.spawn(); err != nil {
				return fmt.Errorf("%w: run %s serve: %w", ErrStartFailed, c.program, err)
			}
		}
		select {
		case <-ctx.Done():
			return c.notStarted(ctx, nil)
		case code := <-exited:
			if code != exitRefused {
				return fmt.Errorf("%w: the service exited with code %d as it started; its log is %s", ErrStartFailed, code, c.paths.Log())
			}
			exited, next = nil, time.Now().Add(refusedPause)
		case <-ticker.C:
		}
	}
}

// ownedByAnother tells whether path belongs to another account than this one, and names it. One that
// does not exist belongs to nobody yet.
func ownedByAnother(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) == os.Geteuid() {
		return "", false
	}
	uid := strconv.FormatUint(uint64(stat.Uid), 10)
	if owner, err := user.LookupId(uid); err == nil {
		return owner.Username, true
	}
	return uid, true
}

// notStarted says that the service did not answer in time, or that the caller gave up.
func (c *Client) notStarted(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		return fmt.Errorf("%w: the service did not answer on %s within %s; its log is %s",
			ErrStartFailed, c.paths.Socket(), c.startTimeout, c.paths.Log())
	}
	if err == nil {
		err = ctx.Err()
	}
	return fmt.Errorf("%w: %w", ErrStartFailed, err)
}

// answers tells whether the service answers on socket.
func answers(ctx context.Context, socket string) bool {
	conn, err := (&net.Dialer{Timeout: probeTimeout}).DialContext(ctx, "unix", socket)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// spawnService starts `<program> serve` detached, in a session of its own so that it outlives the
// client and the terminal, its output appended to the log of the service. Its exit code comes on
// the channel it returns; the goroutine that waits for it also reaps it.
func (c *Client) spawnService() (<-chan int, error) {
	logFile, err := openLog(c.paths.Log())
	if err != nil {
		return nil, err
	}
	defer func() { _ = logFile.Close() }()
	null, err := os.Open(os.DevNull)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", os.DevNull, err)
	}
	defer func() { _ = null.Close() }()
	//nolint:gosec,noctx // the program of the options; the service outlives the request that starts it
	cmd := exec.Command(c.program, "serve")
	cmd.Dir = c.paths.Root
	cmd.Env = withRoot(c.environ, c.paths.Root)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = null, logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start the service: %w", err)
	}
	exited := make(chan int, 1)
	go func() {
		_ = cmd.Wait()
		exited <- cmd.ProcessState.ExitCode()
	}()
	return exited, nil
}

// withRoot returns environ with COLONY_ROOT set to root, so that the service serves the root of
// the client whatever the environment says.
func withRoot(environ []string, root string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "COLONY_ROOT=") {
			out = append(out, entry)
		}
	}
	return append(out, "COLONY_ROOT="+root)
}

// openLog opens the log of the service for appending, readable by its owner alone. A log past
// maxLogSize is moved to <path>.1 first, replacing the one before.
func openLog(path string) (*os.File, error) {
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() > maxLogSize {
		if err := os.Rename(path, path+".1"); err != nil {
			return nil, fmt.Errorf("rotate the log of the service: %w", err)
		}
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) //nolint:gosec // under the root of the client
	if err != nil {
		return nil, fmt.Errorf("open the log of the service: %w", err)
	}
	return file, nil
}

// lockFile locks the file at path, created when missing, waiting while another process holds it
// until ctx ends. The returned function releases it.
func lockFile(ctx context.Context, path string) (func(), error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // under the root of the client
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() { _ = file.Close() }, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			_ = file.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, fmt.Errorf("wait for %s: %w", path, ctx.Err())
		case <-ticker.C:
		}
	}
}
