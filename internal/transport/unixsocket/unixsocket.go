// Package unixsocket is the transport of the service on its Mac: a Unix socket only its owner can
// open, and the group of a shared root.
package unixsocket

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"

	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/rootlock"
	"github.com/hubloo/colony/internal/share"
	"github.com/hubloo/colony/internal/transport"
	"github.com/hubloo/colony/pkg/client"
)

// probeTimeout bounds the dial that checks whether a socket left behind still answers.
const probeTimeout = time.Second

// Module provides the socket of the root of the configuration as the Transport, once the root is
// held: no other service of this build can be listening on it then.
var Module = fx.Module("unixsocket", fx.Provide(
	func(cfg config.Config, _ rootlock.Lock) transport.Transport {
		return NewShared(cfg.Paths().Socket(), cfg.Group)
	},
))

type socket struct {
	path string
	// group opens the socket too, unless it is empty.
	group string
}

// New returns the transport listening on the Unix socket at path.
func New(path string) transport.Transport {
	return &socket{path: path}
}

// NewShared returns the transport listening on the Unix socket at path, that of a root its group
// shares; the socket of its owner alone when group is empty.
func NewShared(path, group string) transport.Transport {
	return &socket{path: path, group: group}
}

func (s *socket) Address() string {
	return "unix:" + s.path
}

// Listen creates the folder of the socket for its owner only, replaces the socket a service that
// died left, and opens the socket for its owner only, then for its group.
func (s *socket) Listen(ctx context.Context) (net.Listener, error) {
	if len(s.path) > client.MaxSocketPath {
		return nil, fmt.Errorf("the socket %s is %d bytes long, more than the %d a Unix socket takes: choose a shorter root",
			s.path, len(s.path), client.MaxSocketPath)
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return nil, fmt.Errorf("create the folder of the socket: %w", err)
	}
	if err := removeStale(ctx, s.path); err != nil {
		return nil, err
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", s.path)
	if err != nil {
		return nil, fmt.Errorf("open the socket: %w", err)
	}
	if err := os.Chmod(s.path, 0o600); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("restrict the socket to its owner: %w", err)
	}
	if s.group != "" {
		if err := share.Open(s.path, s.group, 0o660); err != nil {
			_ = ln.Close()
			return nil, err
		}
	}
	return ln, nil
}

// removeStale removes the socket a service that died left behind, and refuses to remove anything
// else, or a socket that still answers. The lock of the root keeps out another service of this
// build; the dial also keeps out one that holds no lock, such as a build without it.
func removeStale(ctx context.Context, path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect the path of the socket: %w", err)
	}
	if info.Mode()&fs.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if conn, err := (&net.Dialer{}).DialContext(probeCtx, "unix", path); err == nil {
		_ = conn.Close()
		return fmt.Errorf("another colony service answers on %s: %w", path, rootlock.ErrServiceRunning)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove the socket left behind: %w", err)
	}
	return nil
}
