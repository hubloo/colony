// Package cli builds the command line of a binary: a root command named after the program, its
// subcommands, and a version command every binary answers.
package cli

import (
	"context"
	"errors"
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
	// Components returns the versions of what the program works with, which the version command
	// prints after the version of the program; nil when there is nothing more to print.
	Components func(ctx context.Context) ([]Component, error)
}

// Component is a piece the program works with, and its version.
type Component struct {
	Name    string
	Version string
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
		// lines as the version command.
		RunE: func(cmd *cobra.Command, _ []string) error {
			if printVersion, _ := cmd.Flags().GetBool("version"); printVersion {
				return p.printVersions(cmd.Context(), cmd.OutOrStdout())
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
			return p.printVersions(cmd.Context(), cmd.OutOrStdout())
		},
	})
	root.AddCommand(p.Commands...)
	return root
}

// Execute runs the program with args and returns the exit code: 0, or the code of the error (Code)
// after writing it to stderr.
func (p Program) Execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	root := p.Command()
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	if err := root.ExecuteContext(ctx); err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", p.Name, err)
		return Code(err)
	}
	return 0
}

// The exit codes of a command other than 0, the same for every command of a program.
const (
	ExitFailed  = 1 // the command failed
	ExitRefused = 2 // the command was refused
	ExitGaveUp  = 3 // a wait was given up
	ExitMachine = 4 // a problem of the Mac
)

// ExitError is an error a command ends with, and the exit code it stands for.
type ExitError struct {
	Code int
	Err  error
}

// Error is the text of the error the command ended with.
func (e *ExitError) Error() string { return e.Err.Error() }

// Unwrap is the error the command ended with, for errors.Is and errors.As.
func (e *ExitError) Unwrap() error { return e.Err }

// Code is the exit code of an error: 0 for none, the code of the ExitError it holds, ExitFailed
// otherwise.
func Code(err error) int {
	if err == nil {
		return 0
	}
	if exit, ok := errors.AsType[*ExitError](err); ok {
		return exit.Code
	}
	return ExitFailed
}

// printVersions writes the version of the program first, so that it shows even when the versions
// of its components cannot be read.
func (p Program) printVersions(ctx context.Context, w io.Writer) error {
	if _, err := io.WriteString(w, versionLine(p.Name, version.Current())); err != nil {
		return fmt.Errorf("write the version: %w", err)
	}
	if p.Components == nil {
		return nil
	}
	components, err := p.Components(ctx)
	if err != nil {
		return fmt.Errorf("read the versions of the components: %w", err)
	}
	for _, component := range components {
		if _, err := fmt.Fprintf(w, "%s %s\n", component.Name, component.Version); err != nil {
			return fmt.Errorf("write the version: %w", err)
		}
	}
	return nil
}

// versionLine reads "colony v0.1.0 (0123456, go1.27.1)", without the commit when the build
// recorded none.
func versionLine(name string, build version.Build) string {
	return fmt.Sprintf("%s %s\n", name, Describe(build))
}

// Describe reads a build as "v0.1.0 (0123456, go1.27.1)", without the commit when the build
// recorded none.
func Describe(build version.Build) string {
	details := build.Go
	if build.Commit != "" {
		details = build.Commit + ", " + details
	}
	return fmt.Sprintf("%s (%s)", build.Version, details)
}
