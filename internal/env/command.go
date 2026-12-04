package env

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// Opener opens the repositories and environments of the root for one command, logging to stderr.
type Opener func(ctx context.Context, stderr io.Writer) (*Manager, error)

// refused are the errors of a request Colony refuses, as it is: exit code 2. Any other is a
// problem of the Mac (git, the disk): exit code 4.
var refused = []error{
	ErrInvalidName, ErrInvalidRepo, ErrUnknownRepo, ErrEnvExists, ErrEnvNotFound, ErrRepoExists,
	ErrInvalidBranch, ErrInvalidBase, ErrInvalidURL, ErrInvalidWorkspace, ErrUncommitted, ErrUnpushed,
	ErrEnvBusy, ErrNotYetSupported, ErrDependency, ErrUnsafePath, ErrBranchCheckedOut, colonyfile.ErrNoFile,
	colonyfile.ErrInvalidFile, colonyfile.ErrProblems,
}

// ExitOf gives an error of the repositories or the environments its exit code; one that has its
// code keeps it.
func ExitOf(err error) error {
	if _, ok := errors.AsType[*cli.ExitError](err); ok {
		return err
	}
	code := cli.ExitMachine
	if slices.ContainsFunc(refused, func(target error) bool { return errors.Is(err, target) }) {
		code = cli.ExitRefused
	}
	return &cli.ExitError{Code: code, Err: err}
}

// open opens the manager of a command, its failure a problem of the Mac.
func open(cmd *cobra.Command, opener Opener) (*Manager, error) {
	m, err := opener(cmd.Context(), cmd.ErrOrStderr())
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitMachine, Err: err}
	}
	return m, nil
}

// RepoCommand is colony repo, the repositories of the Mac: colony repo add.
func RepoCommand(opener Opener) *cobra.Command {
	cmd := &cobra.Command{Use: "repo", Short: "The repositories of this Mac"}
	var workspace string
	add := &cobra.Command{
		Use:   "add <owner/name> [url]",
		Short: "Clone a repository for Colony, bare, from its origin (https://github.com/<owner>/<name>.git by default)",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			repo, err := ParseRepo(args[0])
			if err != nil {
				return ExitOf(err)
			}
			url := "https://github.com/" + repo.String() + ".git"
			if len(args) == 2 {
				url = args[1]
			}
			m, err := open(cmd, opener)
			if err != nil {
				return err
			}
			if err := m.AddRepo(cmd.Context(), repo, url, workspace); err != nil {
				return ExitOf(err)
			}
			return write(cmd.OutOrStdout(), repo.String()+" added\n")
		},
	}
	add.Flags().StringVar(&workspace, "workspace", DefaultWorkspace, "The workspace of the repository: its repositories share the services")
	cmd.AddCommand(add)
	return cmd
}

// SyncCommand is colony sync, which fetches a repository for every environment.
func SyncCommand(opener Opener) *cobra.Command {
	return &cobra.Command{
		Use:   "sync <owner/name>",
		Short: "Fetch a repository from its origin, for every environment",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			repo, err := ParseRepo(args[0])
			if err != nil {
				return ExitOf(err)
			}
			m, err := open(cmd, opener)
			if err != nil {
				return err
			}
			if err := m.Sync(cmd.Context(), repo); err != nil {
				return ExitOf(err)
			}
			return write(cmd.OutOrStdout(), repo.String()+" fetched\n")
		},
	}
}

// Command is colony env, the environments of the Mac: new, show, ls and rm. getwd gives the
// folder a command runs in, whose environment show shows.
func Command(opener Opener, getwd func() (string, error)) *cobra.Command {
	cmd := &cobra.Command{Use: "env", Short: "The environments of this Mac"}
	cmd.AddCommand(newCommand(opener), showCommand(opener, getwd), listCommand(opener), removeCommand(opener))
	return cmd
}

func newCommand(opener Opener) *cobra.Command {
	var req Request
	var repo string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "new --repo <owner/name> --name <name>",
		Short: "Make an environment: its worktree on its own branch, its install from base/, its ports",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			r, err := ParseRepo(repo)
			if err != nil {
				return ExitOf(err)
			}
			req.Repo = r
			m, err := open(cmd, opener)
			if err != nil {
				return err
			}
			start := time.Now()
			rec, err := m.New(cmd.Context(), req)
			if err != nil {
				return ExitOf(err)
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), rec)
			}
			return write(cmd.OutOrStdout(), fmt.Sprintf("env %s ready in %.1fs\n", rec.Name, time.Since(start).Seconds())+describe(rec))
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "The repository, owner/name")
	cmd.Flags().StringVar(&req.Name, "name", "", "The name of the environment")
	cmd.Flags().StringVar(&req.Branch, "branch", "", "Its branch: one of origin is taken up where it is (colony/<name> from the default branch by default)")
	cmd.Flags().StringVar(&req.Base, "base", "", "The branch of origin its new branch starts from and colony check compares with, origin/<branch> (the default branch by default)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the environment as JSON")
	_ = cmd.MarkFlagRequired("repo")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

// describe writes what an environment holds, a line per part.
func describe(rec Record) string {
	var b strings.Builder
	for _, c := range rec.Checkouts {
		mode := ""
		if c.ReadOnly {
			mode = " (read only)"
		}
		_, _ = fmt.Fprintf(&b, "  repo   %s  %s  (%s, from %s)%s\n", c.Repo, c.Path, c.Branch, short(c.Start), mode)
	}
	if len(rec.Ports) > 0 {
		var ports []string
		for _, name := range slices.Sorted(maps.Keys(rec.Ports)) {
			ports = append(ports, fmt.Sprintf("%s=%d", name, rec.Ports[name]))
		}
		b.WriteString("  ports  " + strings.Join(ports, "  ") + "\n")
	}
	return b.String()
}

func showCommand(opener Opener, getwd func() (string, error)) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show [name]",
		Short: "Everything about an environment, the one of the current folder by default",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := open(cmd, opener)
			if err != nil {
				return err
			}
			var rec Record
			if len(args) == 1 {
				rec, err = m.Registry.Load(args[0])
			} else {
				var wd string
				if wd, err = getwd(); err != nil {
					return &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf("read the current folder: %w", err)}
				}
				rec, err = m.Find(wd)
			}
			if err != nil {
				return ExitOf(err)
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), rec)
			}
			return write(cmd.OutOrStdout(), fmt.Sprintf("env %s, %s since %s\n", rec.Name, rec.State, rec.Since.Format(time.RFC3339))+describe(rec))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the environment as JSON")
	return cmd
}

func listCommand(opener Opener) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "The environments of this Mac",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, err := open(cmd, opener)
			if err != nil {
				return err
			}
			records, err := m.Registry.List()
			if err != nil {
				return ExitOf(err)
			}
			if asJSON {
				if records == nil {
					records = []Record{}
				}
				return printJSON(cmd.OutOrStdout(), records)
			}
			if len(records) == 0 {
				return write(cmd.OutOrStdout(), "no environment\n")
			}
			var b strings.Builder
			for _, rec := range records {
				var repos []string
				for _, c := range rec.Checkouts {
					repos = append(repos, c.Repo)
				}
				_, _ = fmt.Fprintf(&b, "%s  %s  %s\n", rec.Name, rec.State, strings.Join(repos, ","))
			}
			return write(cmd.OutOrStdout(), b.String())
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the environments as JSON")
	return cmd
}

func removeCommand(opener Opener) *cobra.Command {
	var discard bool
	cmd := &cobra.Command{
		Use:   "rm <name>",
		Short: "Remove an environment: its runs, its part of the services, its worktree and its branch, its ports",
		Long: "Remove an environment: its runs stop, its part of the services is given back, its worktree and its local branch go, " +
			"and its ports are free again. Its logs stay.\n\n" +
			"An environment whose worktree holds changes not committed (" + ErrUncommitted.Error() + "), or whose branch holds commits " +
			"origin lacks (" + ErrUnpushed.Error() + "), is kept: a commit counts as saved when a branch of origin holds it, or when " +
			"its change is in the default branch of origin (a pull request merged by rebase). --discard removes it all the same.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := open(cmd, opener)
			if err != nil {
				return err
			}
			if err := m.Remove(cmd.Context(), args[0], discard); err != nil {
				return ExitOf(err)
			}
			return write(cmd.OutOrStdout(), "env "+args[0]+" removed\n")
		},
	}
	cmd.Flags().BoolVar(&discard, "discard", false, "Remove the environment even when it holds work origin lacks, which is lost")
	return cmd
}

func write(w io.Writer, s string) error {
	if _, err := io.WriteString(w, s); err != nil {
		return fmt.Errorf("write the output: %w", err)
	}
	return nil
}

func printJSON(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode the output: %w", err)
	}
	return write(w, string(data)+"\n")
}
