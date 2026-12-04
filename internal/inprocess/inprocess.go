// Package inprocess assembles the repositories, the environments and the cleanup of the root in
// the process of a command, with the technologies of this Mac: git by its command line, folders
// cloned by APFS (copied on a volume that cannot clone), the registry in files, and the identity
// and credentials of the user.
package inprocess

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/rs/zerolog"

	"github.com/hubloo/colony/internal/cloner"
	"github.com/hubloo/colony/internal/cloner/apfs"
	copycloner "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/gc"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/user"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/pkg/kit/logger"
)

// Environments opens the repositories and environments of the root COLONY_ROOT names, logging the
// warnings to stderr.
func Environments(ctx context.Context, stderr io.Writer) (*env.Manager, error) {
	c, err := Collector(ctx, stderr)
	if err != nil {
		return nil, err
	}
	return c.Envs, nil
}

// Collector opens the cleanup of the root COLONY_ROOT names, and its environments, logging the
// warnings to stderr.
func Collector(_ context.Context, stderr io.Writer) (*gc.Collector, error) {
	paths, err := machine.LoadPaths()
	if err != nil {
		return nil, fmt.Errorf("the root of Colony: %w", err)
	}
	log, err := logger.New(stderr, "warn", true)
	if err != nil {
		return nil, err //nolint:wrapcheck // names what failed
	}
	return Open(paths, log)
}

// Open assembles the environments and the cleanup of root.
func Open(root machine.Paths, log zerolog.Logger) (*gc.Collector, error) {
	if err := os.MkdirAll(root.Root, 0o750); err != nil {
		return nil, fmt.Errorf("the root of Colony: %w", err)
	}
	m := env.NewManager(root, files.NewRegistry(root.Registry()), gitcli.New(), clonerOf(root, log), user.NewIdentity(), user.NewCredentials())
	m.Log = log
	c := &gc.Collector{Paths: root, Envs: m, Disk: gc.DiskOf(root), Now: time.Now, Log: log}
	m.Room = c.Room
	return c, nil
}

// clonerOf clones with APFS where the volume of the root can, and copies, slower, where it
// cannot, saying so.
func clonerOf(root machine.Paths, log zerolog.Logger) cloner.Cloner {
	if apfs.Supported(root.Root) {
		return apfs.New()
	}
	log.Warn().Str("root", root.Root).Msg("the volume of the root does not clone folders (not APFS): they are copied, slower")
	return copycloner.New()
}
