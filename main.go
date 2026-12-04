// Command colony is the execution platform for coding agents on one Mac: `colony version` prints
// its version, its commit and the Go that built it.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/pkg/kit/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	program := cli.Program{
		Name:  "colony",
		Short: "All your coding agents on one Mac, organized like a colony",
		Commands: []*cobra.Command{
			colonyfile.ValidateCommand(os.Getwd),
		},
	}
	code := program.Execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
