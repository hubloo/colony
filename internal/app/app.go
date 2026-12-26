// Package app assembles the modules of the service into a process, and gives the command line its
// client of the service.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"

	"github.com/hubloo/colony/internal/api"
	"github.com/hubloo/colony/internal/base"
	"github.com/hubloo/colony/internal/cloner"
	"github.com/hubloo/colony/internal/cloner/apfs"
	copycloner "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/confinement/none"
	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/device/androidsdk"
	devicefiles "github.com/hubloo/colony/internal/device/files"
	"github.com/hubloo/colony/internal/device/simctl"
	"github.com/hubloo/colony/internal/env"
	registry "github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/event/memory"
	"github.com/hubloo/colony/internal/fetcher"
	"github.com/hubloo/colony/internal/gc"
	generatedfiles "github.com/hubloo/colony/internal/generated/files"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/user"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/machine/darwin"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/internal/prebuild"
	"github.com/hubloo/colony/internal/proc"
	procregistry "github.com/hubloo/colony/internal/proc/registry"
	"github.com/hubloo/colony/internal/resultkey"
	resultsstore "github.com/hubloo/colony/internal/results"
	"github.com/hubloo/colony/internal/rootlock"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/services"
	"github.com/hubloo/colony/internal/services/compose"
	"github.com/hubloo/colony/internal/strays"
	"github.com/hubloo/colony/internal/tool/mise"
	"github.com/hubloo/colony/internal/toolchain"
	"github.com/hubloo/colony/internal/toolchain/userpath"
	"github.com/hubloo/colony/internal/transport"
	"github.com/hubloo/colony/internal/transport/unixsocket"
	"github.com/hubloo/colony/internal/userenv/loginshell"
	worktreegit "github.com/hubloo/colony/internal/worktree/gitcli"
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
		generatedfiles.Module,
		mock.Module,
		loginshell.Module,
		fx.Provide(Toolchains),
		none.Module,
		worktreegit.Module,
		fx.Provide(runStrays, results, resultsSecret),
		run.Module,
		registry.Module,
		gitcli.Module,
		user.Module,
		fx.Provide(clonerOf),
		fetcher.Module,
		env.Module,
		compose.Module,
		services.Module,
		database.Module,
		fx.Provide(func(m *env.Manager) prebuild.Bases { return m }),
		prebuild.Module,
		proc.Module,
		procregistry.Module,
		jobs.Module,
		devicefiles.Module,
		simctl.Module,
		androidsdk.Module,
		device.Module,
		base.Module,
		gc.Module,
		api.Module,
		unixsocket.Module,
		transport.Module,
	)
}

// Toolchains finds the toolchains of the commands on the Mac of paths: the user's own version of
// each, else the one the root holds. The runs, the processes, the builds, colony doctor and colony
// can all find them through it, and agree.
func Toolchains(paths machine.Paths) toolchain.Toolchains {
	return userpath.NewWithOptions(userpath.Options{Root: mise.RootOf(paths)})
}

// runStrays marks the processes of each run with a mark of the root, which the next service
// finds what the runs of this one left by.
func runStrays(lock rootlock.Lock) run.Strays {
	return strays.NewMarks(lock.Root)
}

// results keeps the successes of the commands in the folder of the service, which no command
// writes: none can forge a success.
func results(paths machine.Paths) run.Results {
	return &resultsstore.Store{Dir: paths.Results()}
}

// resultsSecret keys the fingerprints of the variables a caller passes, in the key of the results.
func resultsSecret(paths machine.Paths) (resultkey.Secret, error) {
	return resultkey.LoadSecret(paths.Colony()) //nolint:wrapcheck // names what failed
}

// clonerOf clones folders with APFS where the volume of the root can, and copies them, slower,
// where it cannot, saying so.
func clonerOf(paths machine.Paths, log zerolog.Logger) (cloner.Cloner, error) {
	if err := os.MkdirAll(paths.Root, 0o750); err != nil {
		return nil, fmt.Errorf("the root of Colony: %w", err)
	}
	if apfs.Supported(paths.Root) {
		return apfs.New(), nil
	}
	log.Warn().Str("root", paths.Root).Msg("the volume of the root does not clone folders (not APFS): they are copied, slower")
	return copycloner.New(), nil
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
