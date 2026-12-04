// Package autostart starts the service with the session of the user. It is an option, never a
// prerequisite: a client starts the service anyway when nothing answers on its socket.
package autostart

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
)

// ErrInvalid is returned for a Service that cannot be started with the session.
var ErrInvalid = errors.New("INVALID_SERVICE")

// Service is the service that starts with the session.
type Service struct {
	// Program is the colony executable, run as `<Program> serve`; an absolute path.
	Program string
	// Root is the root the service serves; an absolute path.
	Root string
	// Log is the file the output of the service is appended to; an absolute path.
	Log string
}

// Check refuses a Service whose paths are not absolute: what starts the session knows no current
// folder.
func (s Service) Check() error {
	for name, path := range map[string]string{"program": s.Program, "root": s.Root, "log": s.Log} {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("%w: the %s %q is not an absolute path", ErrInvalid, name, path)
		}
	}
	return nil
}

// Autostart starts the service with the session of the user.
type Autostart interface {
	// Install makes the service start with each session of the user from the next one on,
	// replacing what an earlier Install wrote.
	Install(ctx context.Context, service Service) error
	// Uninstall undoes Install; nothing to undo is not an error.
	Uninstall(ctx context.Context) error
	// Installed tells whether the service starts with the session.
	Installed(ctx context.Context) (bool, error)
	// Where names what Install writes, for the messages.
	Where() string
}
