// Package files keeps the values generated for each workspace of the Mac in a file of its own,
// <workspace>.json in a folder of the service (colony/generated under the root), which only its
// owner reads and writes (0600). A file is written whole, then renamed into place, under a lock
// every process respects: the service, and the command line rotating a value a workspace shares.
package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/generated"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/rootlock"
)

// Module provides the Store of the values in their folder of the root (machine.Paths.Generated),
// once the root is held.
var Module = fx.Module("generated", fx.Provide(func(cfg config.Config, _ rootlock.Lock) generated.Store {
	return New(machine.Paths{Root: cfg.Root}.Generated())
}))

// lockPoll is how often a lock another process holds is tried again.
const lockPoll = 10 * time.Millisecond

// ErrInvalidWorkspace is returned for a workspace whose name cannot name a file of the folder.
var ErrInvalidWorkspace = errors.New("INVALID_WORKSPACE")

// workspacePattern is a name that names a file of the folder and nothing else: no separator, no
// dot first.
var workspacePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type files struct {
	dir string
}

// New returns the store of the values kept in dir, a folder created at the first value kept.
func New(dir string) generated.Store {
	return &files{dir: dir}
}

func (f *files) Read(ctx context.Context, workspace string) (generated.Kept, error) {
	path, err := f.path(workspace)
	if err != nil {
		return generated.Kept{}, err
	}
	if err := ctx.Err(); err != nil {
		return generated.Kept{}, fmt.Errorf("read the generated values of %s: %w", workspace, err)
	}
	return read(path, workspace)
}

func (f *files) Update(ctx context.Context, workspace string, change func(*generated.Kept) (bool, error)) error {
	path, err := f.path(workspace)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("keep the generated values of %s: %w", workspace, err)
	}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		return fmt.Errorf("create the folder of the generated values: %w", err)
	}
	// MkdirAll keeps the mode of a folder that already exists.
	if err := os.Chmod(f.dir, 0o700); err != nil { //nolint:gosec // a folder needs its execute bit
		return fmt.Errorf("restrict the folder of the generated values to its owner: %w", err)
	}
	unlock, err := lock(ctx, path+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	k, err := read(path, workspace)
	if err != nil {
		return err
	}
	changed, err := change(&k)
	if err != nil || !changed {
		return err
	}
	return write(path, workspace, k)
}

func (f *files) path(workspace string) (string, error) {
	if !workspacePattern.MatchString(workspace) {
		return "", fmt.Errorf("%w: %q", ErrInvalidWorkspace, workspace)
	}
	return filepath.Join(f.dir, workspace+".json"), nil
}

// lock takes the lock of path, waiting for another holder until ctx is done, and keeps it until
// the returned function releases it. The kernel releases it too when the process dies.
func lock(ctx context.Context, path string) (func(), error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // a file of the folder of the store
	if err != nil {
		return nil, fmt.Errorf("open the lock of the generated values: %w", err)
	}
	ticker := time.NewTicker(lockPoll)
	defer ticker.Stop()
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = file.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = file.Close()
			return nil, fmt.Errorf("lock the generated values: %w", err)
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, fmt.Errorf("wait for the lock of the generated values: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

// read reads the values of a workspace; an error never quotes the file, which holds them.
func read(path, workspace string) (generated.Kept, error) {
	k := generated.Kept{}
	data, err := os.ReadFile(path) //nolint:gosec // a file of the folder of the store
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return k, fmt.Errorf("read the generated values of %s: %w", workspace, err)
	default:
		if json.Unmarshal(data, &k) != nil {
			return generated.Kept{}, fmt.Errorf("read the generated values of %s: %s is not JSON", workspace, path)
		}
	}
	if k.Workspace == nil {
		k.Workspace = map[string]generated.Value{}
	}
	if k.Envs == nil {
		k.Envs = map[string]generated.Own{}
	}
	return k, nil
}

// write replaces the file of a workspace whole: a reader never sees half of it, and a crash leaves
// the one before.
func write(path, workspace string, k generated.Kept) error {
	data, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the generated values of %s: %w", workspace, err)
	}
	tmp := path + ".tmp"
	// A file left by a crash keeps its mode when written again: it is made anew.
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("write the generated values of %s: %w", workspace, err)
	}
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // a file of the folder of the store
	if err != nil {
		return fmt.Errorf("write the generated values of %s: %w", workspace, err)
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write the generated values of %s: %w", workspace, err)
	}
	return nil
}
