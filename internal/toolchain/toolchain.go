// Package toolchain finds the toolchains a repository pins (toolchain: of colony.yaml) for its
// commands: a command runs on the versions its repository pins, never on another one.
package toolchain

import (
	"context"
	"errors"
)

// ErrMissingToolchain is returned when the user runs another version of a toolchain a repository
// pins, or none, and the root of Colony holds no such version either.
var ErrMissingToolchain = errors.New("MISSING_TOOLCHAIN")

// Found is what the commands of a repository run on.
type Found struct {
	// Environ is the environment the commands run with, their toolchains first.
	Environ []string
	// Versions are the versions found, by toolchain, as the commands run them: what the cache of
	// results is keyed by, never only what the file declares.
	Versions map[string]string
}

// Root is environ set to run a version of a toolchain Colony installed under its root, for a user
// who lacks it: false when the root holds no such version whole.
type Root func(name, version string, environ []string) ([]string, bool)

// Toolchains finds the versions of the toolchains of the commands.
type Toolchains interface {
	// Find checks each toolchain of pinned (name and version) against what a command run in dir
	// with environ runs, and returns the environment that runs on them with the versions found.
	// ErrMissingToolchain names each toolchain missing or of another version.
	Find(ctx context.Context, dir string, pinned map[string]string, environ []string) (Found, error)
}
