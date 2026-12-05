package jobs

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// ProcessCommands are colony start, ps, logs and stop: the processes of the environment of the
// current folder, which the service runs, never the agent.
func ProcessCommands(d Deps) []*cobra.Command {
	start := &cobra.Command{
		Use:   "start [process]",
		Short: "Start a process of colony.yaml (all those of start: auto without one), and wait until it is ready",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return processAction(cmd, d, func(c *client.Client, folder string) (string, error) {
				started, err := c.StartProcesses(cmd.Context(), &colonyv1.StartProcessesRequest{Folder: folder, Name: processName(args)})
				return describeProcesses(started, time.Now()), err
			})
		},
	}
	var asJSON bool
	ps := &cobra.Command{
		Use:   "ps",
		Short: "The processes of the environment: their state, their address, their log",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return processAction(cmd, d, func(c *client.Client, folder string) (string, error) {
				all, err := c.Processes(cmd.Context(), &colonyv1.ListProcessesRequest{Folder: folder})
				switch {
				case err != nil:
					return "", err
				case asJSON:
					data, err := marshal.Marshal(&colonyv1.ListProcessesResponse{Processes: all})
					if err != nil {
						return "", fmt.Errorf("encode the processes: %w", err)
					}
					return string(data) + "\n", nil
				case len(all) == 0:
					return "no process: colony start\n", nil
				}
				return describeProcesses(all, time.Now()), nil
			})
		},
	}
	ps.Flags().BoolVar(&asJSON, "json", false, "Print the processes as JSON")
	var lines int
	logs := &cobra.Command{
		Use:   "logs <process>",
		Short: "The last lines of the log of a process of the environment",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return processAction(cmd, d, func(c *client.Client, folder string) (string, error) {
				text, err := c.ProcessLog(cmd.Context(), &colonyv1.GetProcessLogRequest{Folder: folder, Name: args[0], Lines: int32(lines)}) //nolint:gosec // a count of lines fits
				if text != "" && !strings.HasSuffix(text, "\n") {
					text += "\n"
				}
				return text, err
			})
		},
	}
	logs.Flags().IntVarP(&lines, "lines", "n", DefaultLogLines, "How many lines")
	stop := &cobra.Command{
		Use:   "stop [process]",
		Short: "Stop a process of the environment (all of them without one)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return processAction(cmd, d, func(c *client.Client, folder string) (string, error) {
				stopped, err := c.StopProcesses(cmd.Context(), &colonyv1.StopProcessesRequest{Folder: folder, Name: processName(args)})
				if len(stopped) == 0 {
					return "nothing to stop\n", err
				}
				return "stopped " + strings.Join(stopped, ", ") + "\n", err
			})
		},
	}
	return []*cobra.Command{start, ps, logs, stop}
}

// processName is the process a command names, none when it names none.
func processName(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// processAction asks the service about the processes of the environment of the current folder,
// and prints what it answered.
func processAction(cmd *cobra.Command, d Deps, ask func(c *client.Client, folder string) (string, error)) error {
	c, folder, err := open(d)
	if err != nil {
		return err
	}
	defer c.Close()
	out, err := ask(c, folder)
	if err != nil {
		return &cli.ExitError{Code: client.ExitCode(err), Err: err}
	}
	return write(cmd.OutOrStdout(), out)
}

// describeProcesses writes a line per process: its name, its state, its address, since when, how
// many times it was started again, its log, and why it crashed.
func describeProcesses(all []*colonyv1.Process, now time.Time) string {
	var b strings.Builder
	for _, p := range all {
		_, _ = fmt.Fprintf(&b, "%-14s %-9s", p.GetName(), p.GetState())
		if p.GetPort() != 0 {
			_, _ = fmt.Fprintf(&b, " http://localhost:%d", p.GetPort())
		}
		_, _ = fmt.Fprintf(&b, "  since %s", now.Sub(p.GetSince().AsTime()).Round(time.Second))
		if p.GetRestarts() > 0 {
			_, _ = fmt.Fprintf(&b, "  restarted %d times", p.GetRestarts())
		}
		b.WriteString("  log: " + p.GetLog() + "\n")
		if p.GetReason() != "" && p.GetState() == proc.Crashed {
			b.WriteString("  " + strings.ReplaceAll(p.GetReason(), "\n", "\n  ") + "\n")
		}
	}
	return b.String()
}
