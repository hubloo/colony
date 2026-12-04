// Package cli builds the command line of a binary: a root command named after the program, its
// subcommands, and a version command every binary answers.
package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/pkg/version"
)

// Program describes a binary: its name, its one-line summary and its subcommands.
type Program struct {
	Name     string
	Short    string
	Commands []*cobra.Command
}

// Command returns the root command of the program, with the version command and its subcommands.
func (p Program) Command() *cobra.Command {
	root := &cobra.Command{
		Use:           p.Name,
		Short:         p.Short,
		SilenceUsage:  true,
		SilenceErrors: true,
		// An argument that names no subcommand is refused rather than ignored.
		Args: cobra.NoArgs,
		// The --version flag is the program's own rather than cobra's, so that it prints the same
		// line as the version command.
		RunE: func(cmd *cobra.Command, _ []string) error {
			if printVersion, _ := cmd.Flags().GetBool("version"); printVersion {
				return p.printVersion(cmd.OutOrStdout())
			}
			return cmd.Help() //nolint:wrapcheck // the writer's error, as it is
		},
	}
	root.Flags().BoolP("version", "v", false, "Print the version of "+p.Name)
	root.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the version of " + p.Name + ", its commit and the Go that built it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return p.printVersion(cmd.OutOrStdout())
		},
	})
	root.AddCommand(p.Commands...)
	return root
}

// Execute runs the program with args and returns the exit code: 0, or 1 after writing the error
// to stderr.
func (p Program) Execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	root := p.Command()
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	if err := root.ExecuteContext(ctx); err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", p.Name, err)
		return 1
	}
	return 0
}

func (p Program) printVersion(w io.Writer) error {
	if _, err := io.WriteString(w, versionLine(p.Name, version.Current())); err != nil {
		return fmt.Errorf("write the version: %w", err)
	}
	return nil
}

// versionLine reads "colony v0.1.0 (0123456, go1.27.1)", without the commit when the build
// recorded none.
func versionLine(name string, build version.Build) string {
	details := build.Go
	if build.Commit != "" {
		details = build.Commit + ", " + details
	}
	return fmt.Sprintf("%s %s (%s)\n", name, build.Version, details)
}
