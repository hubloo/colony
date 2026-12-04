// Package app assembles the modules of the service into a process, and gives the command line its
// client of the service.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"

	"github.com/hubloo/colony/internal/api"
	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/event/memory"
	"github.com/hubloo/colony/internal/generated/files"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/machine/darwin"
	"github.com/hubloo/colony/internal/rootlock"
	"github.com/hubloo/colony/internal/strays"
	"github.com/hubloo/colony/internal/transport"
	"github.com/hubloo/colony/internal/transport/unixsocket"
	"github.com/hubloo/colony/pkg/kit/cli"
	"github.com/hubloo/colony/pkg/kit/logger"
	"github.com/hubloo/colony/pkg/version"
)

// ErrServiceFailed is returned by Run when a module shut the service down because it failed.
var ErrServiceFailed = errors.New("SERVICE_FAILED")

// Modules are the modules of the service, wired around the configuration and the logger.
func Modules(cfg config.Config, log zerolog.Logger) fx.Option {
	return fx.Options(
		fx.Supply(cfg, log),
		fx.WithLogger(func() fxevent.Logger { return fxevent.NopLogger }),
		rootlock.Module,
		memory.Module,
		machine.Module,
		darwin.Module,
		strays.Module,
		files.Module,
		api.Module,
		unixsocket.Module,
		transport.Module,
	)
}

// Run starts the service, keeps it running until ctx is done or a module shuts it down, then stops
// it. A shutdown with a non-zero exit code is returned as an error. The options are added to the
// modules, for a test to decorate one of them.
func Run(ctx context.Context, cfg config.Config, log zerolog.Logger, opts ...fx.Option) error {
	app := fx.New(Modules(cfg, log), fx.Options(opts...))
	startCtx, cancelStart := context.WithTimeout(context.WithoutCancel(ctx), app.StartTimeout())
	defer cancelStart()
	if err := app.Start(startCtx); errors.Is(err, rootlock.ErrServiceRunning) {
		// The chain of the modules that could not be built says nothing to whoever ran serve twice.
		return &cli.ExitError{Code: cli.ExitRefused, Err: unwrapRunning(err)}
	} else if err != nil {
		return fmt.Errorf("start the service: %w", err)
	}
	log.Info().Msg("started")
	var signal fx.ShutdownSignal
	select {
	case <-ctx.Done():
	case signal = <-app.Wait():
	}
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), app.StopTimeout())
	defer cancel()
	if err := app.Stop(stopCtx); err != nil {
		return fmt.Errorf("stop the service: %w", err)
	}
	if signal.ExitCode != 0 {
		return fmt.Errorf("the service stopped with exit code %d: %w", signal.ExitCode, ErrServiceFailed)
	}
	log.Info().Msg("stopped")
	return nil
}

// unwrapRunning returns the error of the module that found another service on the root, rather
// than the chain of the modules Fx could not build because of it.
func unwrapRunning(err error) error {
	for e := err; e != nil; e = errors.Unwrap(e) {
		if errors.Unwrap(e) == rootlock.ErrServiceRunning { //nolint:errorlint // the error that wraps the sentinel itself
			return e
		}
	}
	return err
}

// ServeCommand is `colony serve`: it runs the service of the root until interrupted, logging to
// logs. Another service on the same root ends it with cli.ExitRefused, which a client that started
// it reads as a service already there.
func ServeCommand(logs io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Run the service of colony, which the other commands start on their own when it does not run",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err //nolint:wrapcheck // already says what failed
			}
			log, err := logger.New(logs, cfg.LogLevel, cfg.LogPretty)
			if err != nil {
				return err //nolint:wrapcheck // already says what failed
			}
			// The first line of a new process: what follows in the shared log is its own.
			log.Info().Str("version", version.Current().Version).Str("root", cfg.Root).Msg("starting")
			return Run(cmd.Context(), cfg, log)
		},
	}
}
