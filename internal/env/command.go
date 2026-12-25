package env

import (
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// Opener opens the client of the service for one command: the repositories and the environments
// are the service's, which the commands ask.
type Opener func() (*client.Client, error)

// open opens the client of a command, its failure a problem of the Mac.
func open(opener Opener) (*client.Client, error) {
	c, err := opener()
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitMachine, Err: err}
	}
	return c, nil
}

// exitOf gives an error of the service the exit code it stands for: 2 refused, 4 a problem of the
// Mac.
func exitOf(err error) error {
	return &cli.ExitError{Code: client.ExitCode(err), Err: err}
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
				return &cli.ExitError{Code: cli.ExitRefused, Err: err}
			}
			req := &colonyv1.AddRepositoryRequest{Repository: repo.String(), Workspace: workspace}
			if len(args) == 2 {
				req.Url = args[1]
			}
			c, err := open(opener)
			if err != nil {
				return err
			}
			defer c.Close()
			if err := c.AddRepository(cmd.Context(), req); err != nil {
				return exitOf(err)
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
		Short: "Fetch a repository from its origin, for every environment, and move its base/",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			repo, err := ParseRepo(args[0])
			if err != nil {
				return &cli.ExitError{Code: cli.ExitRefused, Err: err}
			}
			c, err := open(opener)
			if err != nil {
				return err
			}
			defer c.Close()
			if err := c.SyncRepository(cmd.Context(), &colonyv1.SyncRepositoryRequest{Repository: repo.String()}); err != nil {
				return exitOf(err)
			}
			return write(cmd.OutOrStdout(), repo.String()+" fetched\n")
		},
	}
}

// Command is colony env, the environments of the Mac: new, show, ls and rm. getwd gives the
// folder a command runs in, whose environment show shows and which the link of new is relative to.
func Command(opener Opener, getwd func() (string, error)) *cobra.Command {
	cmd := &cobra.Command{Use: "env", Short: "The environments of this Mac"}
	cmd.AddCommand(newCommand(opener, getwd), showCommand(opener, getwd), listCommand(opener), removeCommand(opener))
	return cmd
}

func newCommand(opener Opener, getwd func() (string, error)) *cobra.Command {
	req := &colonyv1.CreateEnvironmentRequest{}
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "new --repo <owner/name> --name <name>",
		Short: "Make an environment: its worktree on its own branch, its install from base/, its ports",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := ParseRepo(req.GetRepository()); err != nil {
				return &cli.ExitError{Code: cli.ExitRefused, Err: err}
			}
			if link := req.GetLink(); link != "" && !filepath.IsAbs(link) {
				wd, err := getwd()
				if err != nil {
					return &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf("read the current folder: %w", err)}
				}
				req.Link = filepath.Join(wd, link)
			}
			c, err := open(opener)
			if err != nil {
				return err
			}
			defer c.Close()
			start := time.Now()
			e, err := c.CreateEnvironment(cmd.Context(), req)
			if err != nil {
				return exitOf(err)
			}
			if req.GetLink() != "" && e.GetLink() == "" {
				// A service that does not know the link ignores it.
				return &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf(
					"env %s is made without its link: the service that runs is older than this command (colony version), stop it and the next command starts a new one", e.GetName())}
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), e)
			}
			return write(cmd.OutOrStdout(), fmt.Sprintf("env %s ready in %.1fs\n", e.GetName(), time.Since(start).Seconds())+describe(e))
		},
	}
	cmd.Flags().StringVar(&req.Repository, "repo", "", "The repository, owner/name")
	cmd.Flags().StringVar(&req.Name, "name", "", "The name of the environment")
	cmd.Flags().StringVar(&req.Branch, "branch", "", "Its branch: one of origin is taken up where it is (colony/<name> from the default branch by default)")
	cmd.Flags().StringVar(&req.Base, "base", "", "The branch of origin its new branch starts from and colony check compares with, origin/<branch> (the default branch by default)")
	cmd.Flags().StringVar(&req.From, "from", "", "An environment of the same repository whose last commit its new branch starts from, and whose base it takes")
	cmd.Flags().StringVar(&req.Link, "link", "", "Where to make a link to its worktree, for a tool that looks for it there: a free path or an empty folder. It goes with the environment")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the environment as JSON")
	_ = cmd.MarkFlagRequired("repo")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

// describe writes what an environment holds, a line per part.
func describe(e *colonyv1.Environment) string {
	var b strings.Builder
	for _, c := range e.GetCheckouts() {
		mode := ""
		if c.GetReadOnly() {
			mode = " (read only)"
		}
		_, _ = fmt.Fprintf(&b, "  repo   %s  %s  (%s, from %s)%s\n", c.GetRepository(), c.GetPath(), c.GetBranch(), short(c.GetStart()), mode)
	}
	if link := e.GetLink(); link != "" {
		b.WriteString("  link   " + link + "\n")
	}
	if ports := e.GetPorts(); len(ports) > 0 {
		var named []string
		for _, name := range slices.Sorted(maps.Keys(ports)) {
			named = append(named, fmt.Sprintf("%s=%d", name, ports[name]))
		}
		b.WriteString("  ports  " + strings.Join(named, "  ") + "\n")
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
			folder := ""
			if len(args) == 0 {
				wd, err := getwd()
				if err != nil {
					return &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf("read the current folder: %w", err)}
				}
				folder = wd
			}
			c, err := open(opener)
			if err != nil {
				return err
			}
			defer c.Close()
			var e *colonyv1.Environment
			if folder != "" {
				e, err = c.FindEnvironment(cmd.Context(), folder)
			} else {
				e, err = c.Environment(cmd.Context(), args[0])
			}
			if err != nil {
				return exitOf(err)
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), e)
			}
			return write(cmd.OutOrStdout(), fmt.Sprintf("env %s, %s since %s\n", e.GetName(), e.GetState(), e.GetSince().AsTime().Format(time.RFC3339))+describe(e))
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
			c, err := open(opener)
			if err != nil {
				return err
			}
			defer c.Close()
			envs, err := c.Environments(cmd.Context())
			if err != nil {
				return exitOf(err)
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), &colonyv1.ListEnvironmentsResponse{Environments: envs})
			}
			if len(envs) == 0 {
				return write(cmd.OutOrStdout(), "no environment\n")
			}
			var b strings.Builder
			for _, e := range envs {
				var repos []string
				for _, c := range e.GetCheckouts() {
					repos = append(repos, c.GetRepository())
				}
				_, _ = fmt.Fprintf(&b, "%s  %s  %s\n", e.GetName(), e.GetState(), strings.Join(repos, ","))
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
			c, err := open(opener)
			if err != nil {
				return err
			}
			defer c.Close()
			if err := c.RemoveEnvironment(cmd.Context(), &colonyv1.RemoveEnvironmentRequest{Name: args[0], Discard: discard}); err != nil {
				return exitOf(err)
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

// marshal writes the messages of the API as the API does: the names of the schema, every field.
var marshal = protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}

func printJSON(w io.Writer, msg proto.Message) error {
	data, err := marshal.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode the output: %w", err)
	}
	return write(w, string(data)+"\n")
}
