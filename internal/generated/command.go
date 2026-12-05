package generated

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// Opener opens the client of the service for one command: the service keeps the values.
type Opener func() (*client.Client, error)

// Command is colony generated ls and colony generated rotate: the names of the values Colony
// generated for the environment of the current folder and its workspace, never a value, and a
// value made again at its next need.
func Command(opener Opener, getwd func() (string, error)) *cobra.Command {
	cmd := &cobra.Command{Use: "generated", Short: "The values Colony generates for colony.yaml: their names, never a value"}
	var asJSON bool
	ls := &cobra.Command{
		Use:   "ls",
		Short: "The names of the values of the workspace of the environment, and of the environment alone",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return ask(cmd, opener, getwd, func(ctx context.Context, c *client.Client, folder func() (string, error)) (string, error) {
				dir, err := folder()
				if err != nil {
					return "", err
				}
				resp, err := c.Generated(ctx, &colonyv1.ListGeneratedRequest{Folder: dir})
				switch {
				case err != nil:
					return "", err
				case asJSON:
					data, err := marshal.Marshal(resp)
					if err != nil {
						return "", fmt.Errorf("encode the names: %w", err)
					}
					return string(data) + "\n", nil
				}
				return fmt.Sprintf("%s: %s\n%s alone: %s\n", resp.GetWorkspace(), listOrNone(resp.GetShared()),
					resp.GetEnvironment(), listOrNone(resp.GetOwn())), nil
			})
		},
	}
	ls.Flags().BoolVar(&asJSON, "json", false, "Print the names as JSON")
	var workspace string
	rotate := &cobra.Command{
		Use:   "rotate <NAME>",
		Short: "Make a value of this environment again at its next need (--workspace: one the environments of a workspace share)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return ask(cmd, opener, getwd, func(ctx context.Context, c *client.Client, folder func() (string, error)) (string, error) {
				req := &colonyv1.RotateGeneratedRequest{Workspace: workspace, Name: args[0]}
				if workspace == "" {
					dir, err := folder()
					if err != nil {
						return "", err
					}
					req.Folder = dir
				}
				resp, err := c.RotateGenerated(ctx, req)
				switch {
				case err != nil:
					return "", err
				case workspace != "":
					return fmt.Sprintf("%s made again at its next need, for every environment of %s; the databases seeded "+
						"with the old one keep it until they are made again (colony db reset)\n", args[0], workspace), nil
				}
				return fmt.Sprintf("%s made again at its next need, for %s alone\n", args[0], resp.GetEnvironment()), nil
			})
		},
	}
	rotate.Flags().StringVar(&workspace, "workspace", "", "Rotate a value the environments of this workspace share, for every one of them")
	cmd.AddCommand(ls, rotate)
	return cmd
}

// marshal writes the messages of the API as the API does: the names of the schema, every field.
var marshal = protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}

func listOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// ask asks the service about the values generated, from the current folder when the command needs
// it, and prints what it answered. An error the service did not answer, the current folder that
// cannot be read among them, is a problem of the Mac (client.ExitCode).
func ask(cmd *cobra.Command, opener Opener, getwd func() (string, error), do func(ctx context.Context, c *client.Client, folder func() (string, error)) (string, error)) error {
	c, err := opener()
	if err != nil {
		return &cli.ExitError{Code: cli.ExitMachine, Err: err}
	}
	defer c.Close()
	folder := func() (string, error) {
		dir, err := getwd()
		if err != nil {
			return "", fmt.Errorf("read the current folder: %w", err)
		}
		return dir, nil
	}
	out, err := do(cmd.Context(), c, folder)
	if err != nil {
		return &cli.ExitError{Code: client.ExitCode(err), Err: err}
	}
	if _, err := io.WriteString(cmd.OutOrStdout(), out); err != nil {
		return fmt.Errorf("write the output: %w", err)
	}
	return nil
}
