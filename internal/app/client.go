package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// Client is the client of the service of the root of the configuration, for a command: it starts
// the service, with this very colony, when nothing answers on its socket.
func Client() (*client.Client, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err //nolint:wrapcheck // already says what failed
	}
	program, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find the colony that starts the service: %w", err)
	}
	return client.New(client.Options{Root: cfg.Root, Program: program, Fetch: Fetch(cfg.Root)}) //nolint:wrapcheck // already says what failed
}

// ErrUnknownClone refuses to fetch a folder that is no clone of the root of the configuration.
var ErrUnknownClone = errors.New("UNKNOWN_CLONE")

// Fetch fetches the clones of a shared root for its service, with the credentials the account that
// runs the command has in its git: those of the repositories of root, and no other folder. git
// refuses to work in a clone of another account, that of the service here, unless told to trust it.
func Fetch(root string) func(ctx context.Context, clone string) error {
	return func(ctx context.Context, clone string) error {
		// The service may name the root by another path to it, and git trusts a folder by its real
		// one.
		real, err := filepath.EvalSymlinks(clone)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrUnknownClone, err)
		}
		realRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrUnknownClone, err)
		}
		if !isClone(machine.Paths{Root: realRoot}, real) {
			return fmt.Errorf("%w: %s is the clone of no repository of %s", ErrUnknownClone, clone, root)
		}
		return gitcli.New().Fetch(ctx, real, []string{ //nolint:wrapcheck // the error of git names what failed
			"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=" + real,
		})
	}
}

// isClone tells whether path is where the clone of a repository of the root is.
func isClone(paths machine.Paths, path string) bool {
	name, err := filepath.Rel(paths.Repos(), filepath.Dir(path))
	if err != nil {
		return false
	}
	repo, err := env.ParseRepo(name)
	if err != nil {
		return false
	}
	of, err := env.PathsOf(paths, repo)
	return err == nil && of.Git() == path
}

// Database is the client of the databases of the service, for colony db and colony data: an error
// carries the exit code the service says.
func Database(context.Context) (database.Client, error) {
	c, err := Client()
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitMachine, Err: err}
	}
	return databaseOf(c), nil
}

// databaseOf is the client of the databases of the service c reaches.
func databaseOf(c *client.Client) database.Client { return databaseClient{c} }

type databaseClient struct{ c *client.Client }

// Database prints what the migrations and the seeds printed, then what the action gives.
func (d databaseClient) Database(ctx context.Context, dir, action, arg string) (string, error) {
	resp, err := d.c.Database(ctx, &colonyv1.AskDatabaseRequest{Folder: dir, Action: action, Arg: arg})
	if err != nil {
		return "", &cli.ExitError{Code: client.ExitCode(err), Err: err}
	}
	return resp.GetOutput() + resp.GetResult(), nil
}
