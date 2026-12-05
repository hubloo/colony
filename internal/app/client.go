package app

import (
	"context"
	"fmt"
	"os"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/database"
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
	return client.New(client.Options{Root: cfg.Root, Program: program}) //nolint:wrapcheck // already says what failed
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
