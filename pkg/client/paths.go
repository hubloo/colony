package client

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrInvalidRoot is returned for a root the service cannot live in.
var ErrInvalidRoot = errors.New("INVALID_ROOT")

// MaxSocketPath is the longest path of a Unix socket macOS takes, in bytes: its address holds 104,
// the terminating zero included.
const MaxSocketPath = 103

// Paths are the files of the service under a root, on which the service and its clients agree.
type Paths struct {
	// Root is the root of Colony, absolute.
	Root string
}

// Dir is the folder of the service: its socket, its lock, its log and its state.
func (p Paths) Dir() string {
	return filepath.Join(p.Root, "colony")
}

// Socket is the Unix socket the service listens on.
func (p Paths) Socket() string {
	return filepath.Join(p.Dir(), "colony.sock")
}

// Lock is the file the service keeps locked while it runs, which holds its process id.
func (p Paths) Lock() string {
	return filepath.Join(p.Dir(), "colony.lock")
}

// StartLock is the file a client keeps locked while it starts the service, so that two clients
// never start two services.
func (p Paths) StartLock() string {
	return filepath.Join(p.Dir(), "start.lock")
}

// Log is the file the output of the service goes to when a client or the session starts it.
func (p Paths) Log() string {
	return filepath.Join(p.Dir(), "colony.log")
}

// DefaultRoot is the root of Colony when none is given: ~/.colony.
func DefaultRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the home folder for the root of colony: %w", err)
	}
	return filepath.Join(home, ".colony"), nil
}

// CheckRoot refuses a root the service cannot live in: a relative path, a path with a space,
// which build tools handle badly, or one too long for the path of its socket.
func CheckRoot(root string) error {
	switch {
	case !filepath.IsAbs(root):
		return fmt.Errorf("%w: the root %q is not an absolute path", ErrInvalidRoot, root)
	case strings.ContainsFunc(root, isSpace):
		return fmt.Errorf("%w: the root %q holds a space, which build tools handle badly", ErrInvalidRoot, root)
	}
	if socket := (Paths{Root: root}).Socket(); len(socket) > MaxSocketPath {
		return fmt.Errorf("%w: the socket of the root %q, %s, is %d bytes long, more than the %d a Unix socket takes: choose a shorter root",
			ErrInvalidRoot, root, socket, len(socket), MaxSocketPath)
	}
	return nil
}

func isSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r'
}
