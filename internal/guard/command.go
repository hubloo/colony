package guard

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/pkg/kit/cli"
	kitconfig "github.com/hubloo/colony/pkg/kit/config"
)

// NewContext returns the context of a command run in dir: the root of Colony, as the configuration
// of Colony reads it and with its rules, the home folder of the user, for ~ and $HOME, when there
// is one, and the commands the colony.yaml of the environment of dir declares (Declared).
func NewContext(dir string) (Context, error) {
	cfg, err := config.Load()
	if err != nil {
		return Context{}, err //nolint:wrapcheck // already says what failed
	}
	home, _ := kitconfig.Home()
	root := clean(cfg.Root)
	return Context{Root: root, Home: home, Dir: clean(dir), Commands: Declared(root, dir)}, nil
}

// Commands returns the commands of the guard: colony guard, and colony agents.
func Commands() []*cobra.Command {
	return []*cobra.Command{guardCommand(), agentsCommand()}
}

func guardCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "guard [--json] -- <command>",
		Short: "Say whether an agent may run a shell command here, and what to run through Colony instead",
		Long: "Judge a shell command as an agent would run it in the current folder: in an environment of\n" +
			"Colony, the heavy tools, git fetch, git pull, git stash and git worktree are refused, with the\n" +
			"colony command to run instead; outside, everything is allowed. Exits 2 when it refuses.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := os.Getwd()
			if err != nil {
				return &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf("read the current folder: %w", err)}
			}
			c, err := NewContext(dir)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitMachine, Err: err}
			}
			v := Check(strings.Join(args, " "), c)
			if err := writeVerdict(cmd.OutOrStdout(), v, asJSON); err != nil {
				return err
			}
			if !v.Allowed {
				return &cli.ExitError{Code: cli.ExitRefused, Err: fmt.Errorf("%w (%s)", ErrCommandRefused, v.Rule)}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the verdict as JSON")
	// Everything after the command's first word is the command judged, its flags included.
	cmd.Flags().SetInterspersed(false)
	return cmd
}

// writeVerdict writes a verdict in words, or as JSON.
func writeVerdict(w io.Writer, v Verdict, asJSON bool) error {
	var err error
	switch {
	case asJSON:
		err = json.NewEncoder(w).Encode(v)
	case v.Allowed:
		_, err = io.WriteString(w, "allowed\n")
	default:
		_, err = io.WriteString(w, "refused: "+v.Message+"\n")
	}
	if err != nil {
		return fmt.Errorf("write the verdict: %w", err)
	}
	return nil
}

func agentsCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "agents",
		Short: "Print the paragraph that tells agents to go through Colony, for AGENTS.md",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := io.WriteString(cmd.OutOrStdout(), Instructions()); err != nil {
				return fmt.Errorf("write the instructions: %w", err)
			}
			return nil
		},
	}
}
