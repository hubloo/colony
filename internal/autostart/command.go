package autostart

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/internal/config"
)

// Command is `colony service`: `install` makes the service start with the session of the user,
// `uninstall` stops that. open returns the Autostart of the user.
func Command(open func() (Autostart, error)) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Start the service of colony with your session, or stop doing so",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "install",
		Short: "Start the service of colony with your session, from your next login on",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err //nolint:wrapcheck // already says what failed
			}
			program, err := os.Executable()
			if err != nil {
				return fmt.Errorf("find the colony that runs: %w", err)
			}
			a, err := open()
			if err != nil {
				return err
			}
			paths := cfg.Paths()
			// launchd appends the output of the service to its log there, and creates no folder.
			if err := os.MkdirAll(paths.Dir(), 0o700); err != nil {
				return fmt.Errorf("create the folder of the service: %w", err)
			}
			if err := a.Install(cmd.Context(), Service{Program: program, Root: cfg.Root, Log: paths.Log()}); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(),
				"The service of colony starts with your session from your next login on (%s).\n"+
					"Until then, any colony command starts it when it does not run.\n", a.Where())
			return err //nolint:wrapcheck // the writer's error, as it is
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "uninstall",
		Short: "Stop starting the service of colony with your session",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := open()
			if err != nil {
				return err
			}
			installed, err := a.Installed(cmd.Context())
			if err != nil {
				return err
			}
			if !installed {
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "The service of colony does not start with your session: nothing to remove (%s).\n", a.Where())
				return err //nolint:wrapcheck // the writer's error, as it is
			}
			if err := a.Uninstall(cmd.Context()); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(),
				"The service of colony no longer starts with your session (removed %s).\n"+
					"A service that runs keeps running; any colony command starts it when it does not.\n", a.Where())
			return err //nolint:wrapcheck // the writer's error, as it is
		},
	})
	return cmd
}
