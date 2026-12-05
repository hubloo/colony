package mock

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// Opener opens the client of the service for one command: the service answers the mocks, and
// keeps their calls.
type Opener func() (*client.Client, error)

// Command is colony mock calls and colony mock clear: what the mocks of the environment of the
// current folder were asked, which the service keeps.
func Command(opener Opener, getwd func() (string, error)) *cobra.Command {
	cmd := &cobra.Command{Use: "mock", Short: "The mocks of the environment of the current folder: what they were asked"}
	var asJSON bool
	calls := &cobra.Command{
		Use:   "calls [mock]",
		Short: "The calls of a mock (every mock by default), oldest first: the route that answered, or none",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return ask(cmd, opener, getwd, func(ctx context.Context, c *client.Client, folder string) (string, error) {
				resp, err := c.MockCalls(ctx, &colonyv1.ListMockCallsRequest{Folder: folder, Mock: named(args)})
				if err != nil || !asJSON {
					return describeCalls(resp), err
				}
				data, err := marshal.Marshal(resp)
				if err != nil {
					return "", fmt.Errorf("encode the calls: %w", err)
				}
				return string(data) + "\n", nil
			})
		},
	}
	calls.Flags().BoolVar(&asJSON, "json", false, "Print every field of each call as JSON: its headers, its body")
	clear := &cobra.Command{
		Use:   "clear [mock]",
		Short: "Forget the calls of a mock (every mock by default)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return ask(cmd, opener, getwd, func(ctx context.Context, c *client.Client, folder string) (string, error) {
				resp, err := c.ClearMockCalls(ctx, &colonyv1.ClearMockCallsRequest{Folder: folder, Mock: named(args)})
				if err != nil {
					return "", err
				}
				return "forgot the calls of " + strings.Join(resp.GetMocks(), ", ") + "\n", nil
			})
		},
	}
	cmd.AddCommand(calls, clear)
	return cmd
}

// marshal writes the messages of the API as the API does: the names of the schema, every field.
var marshal = protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}

// named is the mock a command names, none when it names none.
func named(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// ask asks the service about the mocks of the environment of the current folder, and prints what
// it answered.
func ask(cmd *cobra.Command, opener Opener, getwd func() (string, error), do func(ctx context.Context, c *client.Client, folder string) (string, error)) error {
	folder, err := getwd()
	if err != nil {
		return &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf("read the current folder: %w", err)}
	}
	c, err := opener()
	if err != nil {
		return &cli.ExitError{Code: cli.ExitMachine, Err: err}
	}
	defer c.Close()
	out, err := do(cmd.Context(), c, folder)
	if err != nil {
		return &cli.ExitError{Code: client.ExitCode(err), Err: err}
	}
	if _, err := io.WriteString(cmd.OutOrStdout(), out); err != nil {
		return fmt.Errorf("write the output: %w", err)
	}
	return nil
}

// describeCalls writes the calls of each mock asked, oldest first, a line each: when, the method,
// the path and its query, the status, and the route that answered.
func describeCalls(resp *colonyv1.ListMockCallsResponse) string {
	var b strings.Builder
	for _, name := range resp.GetMocks() {
		var calls []*colonyv1.MockCall
		for _, c := range resp.GetCalls() {
			if c.GetMock() == name {
				calls = append(calls, c)
			}
		}
		_, _ = fmt.Fprintf(&b, "%s: %d call(s)\n", name, len(calls))
		for _, c := range calls {
			target := c.GetPath()
			if c.GetQuery() != "" {
				target += "?" + c.GetQuery()
			}
			route := c.GetRoute()
			if route == "" {
				route = "no route matches"
			}
			_, _ = fmt.Fprintf(&b, "  %s  %-6s %s  %d  %s\n", c.GetAt().AsTime().In(time.Local).Format("15:04:05"), c.GetMethod(), target, c.GetStatus(), route)
		}
	}
	return b.String()
}
