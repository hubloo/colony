package agenthook

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/internal/guard"
	"github.com/hubloo/colony/pkg/kit/cli"
	"github.com/hubloo/colony/pkg/kit/config"
)

// Commands returns colony hook, which an agent runs before each shell command, and colony hooks,
// which installs it, for the agents given.
func Commands(agents ...New) []*cobra.Command {
	return []*cobra.Command{hookCommand(agents), hooksCommand(agents)}
}

func names(agents []New) []string {
	out := make([]string, 0, len(agents))
	for _, a := range agents {
		out = append(out, a(Folders{}).Name())
	}
	return out
}

// find returns how to make the agent named name.
func find(agents []New, name string) (New, error) {
	for _, a := range agents {
		if a(Folders{}).Name() == name {
			return a, nil
		}
	}
	return nil, &cli.ExitError{
		Code: cli.ExitRefused,
		Err:  fmt.Errorf("%w: %q, not one of %s", ErrUnknownAgent, name, strings.Join(names(agents), ", ")),
	}
}

func currentFolders() (Folders, error) {
	home, err := config.Home()
	if err != nil {
		return Folders{}, err //nolint:wrapcheck // already says what failed
	}
	dir, err := os.Getwd()
	if err != nil {
		return Folders{}, fmt.Errorf("read the current folder: %w", err)
	}
	return Folders{Home: home, Project: project(dir)}, nil
}

// project returns the root of the git repository dir is in, or dir when it is in none.
func project(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

func hookCommand(agents []New) *cobra.Command {
	return &cobra.Command{
		Use:       "hook <agent>",
		Short:     "Judge the shell command an agent asks to run, as the agent's hook (" + strings.Join(names(agents), ", ") + ")",
		Args:      cobra.ExactArgs(1),
		ValidArgs: names(agents),
		RunE: func(cmd *cobra.Command, args []string) error {
			newAgent, err := find(agents, args[0])
			if err != nil {
				return err
			}
			// Answering reads no settings: the hook needs no folders.
			return answer(cmd, newAgent(Folders{}))
		},
	}
}

// answer judges what the agent asks. It fails closed: what cannot be read or judged is refused,
// in the agent's own words.
func answer(cmd *cobra.Command, agent Agent) error {
	ctx := cmd.Context()
	v, err := judge(cmd, agent)
	if err != nil {
		v = &guard.Verdict{Rule: guard.RuleUnreadable, Message: "it cannot be judged (" + err.Error() + ")"}
	}
	if v == nil {
		return nil
	}
	if err := agent.Answer(ctx, cmd.OutOrStdout(), *v); err != nil {
		return fmt.Errorf("answer %s: %w", agent.Name(), err)
	}
	return nil
}

// judge returns the verdict of the guard on what the agent asks, or none when it asks to run no
// shell command.
func judge(cmd *cobra.Command, agent Agent) (*guard.Verdict, error) {
	req, ok, err := agent.Request(cmd.Context(), cmd.InOrStdin())
	if err != nil {
		return nil, fmt.Errorf("read the request of %s: %w", agent.Name(), err)
	}
	if !ok {
		return nil, nil
	}
	dir := req.Dir
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return nil, fmt.Errorf("read the current folder: %w", err)
		}
	}
	c, err := guard.NewContext(dir)
	if err != nil {
		return nil, err //nolint:wrapcheck // already says what failed
	}
	v := guard.Check(req.Command, c)
	return &v, nil
}

func hooksCommand(agents []New) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hooks",
		Short: "Install or remove the hook of the guard in the settings of an agent",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(
		changeCommand(agents, "install", "Add the hook of the guard to the settings of an agent", Agent.Install),
		changeCommand(agents, "uninstall", "Remove the hook of the guard from the settings of an agent", Agent.Uninstall),
	)
	return cmd
}

func changeCommand(agents []New, use, short string, change func(Agent, context.Context, Scope) (Change, error)) *cobra.Command {
	var agentName, scopeName string
	cmd := &cobra.Command{
		Use:   use + " --agent <agent> [--scope user|project]",
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			scope, err := ParseScope(scopeName)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitRefused, Err: fmt.Errorf("%w: %q, not user nor project", err, scopeName)}
			}
			newAgent, err := find(agents, agentName)
			if err != nil {
				return err
			}
			folders, err := currentFolders()
			if err != nil {
				return &cli.ExitError{Code: cli.ExitMachine, Err: err}
			}
			agent := newAgent(folders)
			done, err := change(agent, cmd.Context(), scope)
			if err != nil {
				return fmt.Errorf("%s the hook of %s: %w", use, agent.Name(), err)
			}
			return report(cmd.OutOrStdout(), use, agent.Name(), done)
		},
	}
	cmd.Flags().StringVar(&agentName, "agent", "", "the agent: "+strings.Join(names(agents), ", "))
	cmd.Flags().StringVar(&scopeName, "scope", string(ScopeUser), "the settings: user (every project) or project (the current one)")
	_ = cmd.MarkFlagRequired("agent")
	return cmd
}

func report(w io.Writer, use, agent string, done Change) error {
	var line string
	switch {
	case use == "install" && done.Changed:
		line = fmt.Sprintf("installed the hook of %s in %s\n", agent, done.File)
	case use == "install":
		line = fmt.Sprintf("the hook of %s is already in %s\n", agent, done.File)
	case done.Changed:
		line = fmt.Sprintf("removed the hook of %s from %s\n", agent, done.File)
	default:
		line = fmt.Sprintf("the hook of %s is not in %s\n", agent, done.File)
	}
	if _, err := io.WriteString(w, line); err != nil {
		return fmt.Errorf("write the report: %w", err)
	}
	return nil
}
