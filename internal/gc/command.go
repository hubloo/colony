package gc

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// Opener opens the client of the service for one command: the service keeps the root within
// bounds, knowing which environments run something.
type Opener func() (*client.Client, error)

func open(opener Opener) (*client.Client, error) {
	c, err := opener()
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitMachine, Err: err}
	}
	return c, nil
}

// Command is colony gc, which keeps the root within bounds now, or lists what it would remove with
// --dry-run.
func Command(opener Opener) *cobra.Command {
	var dryRun, asJSON bool
	cmd := &cobra.Command{
		Use:   "gc",
		Short: "Remove what the root no longer needs: what environments gone left, old results and builds, build folders of idle environments when the disk is short",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := open(opener)
			if err != nil {
				return err
			}
			defer c.Close()
			out, err := c.CollectGarbage(cmd.Context(), &colonyv1.CollectGarbageRequest{DryRun: dryRun})
			if err != nil {
				return &cli.ExitError{Code: client.ExitCode(err), Err: err}
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), out)
			}
			return report(cmd.OutOrStdout(), out)
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "List what a pass removes, removing nothing")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print what is removed as JSON")
	return cmd
}

func report(w io.Writer, out *colonyv1.CollectGarbageResponse) error {
	var b strings.Builder
	for _, it := range out.GetRemovals() {
		_, _ = fmt.Fprintf(&b, "%8s  %s  (%s)\n", colonyfile.Memory(it.GetBytes()), it.GetPath(), it.GetReason())
	}
	if out.GetDryRun() {
		_, _ = fmt.Fprintf(&b, "%d to remove, %s\n", len(out.GetRemovals()), colonyfile.Memory(out.GetBytes()))
	} else {
		_, _ = fmt.Fprintf(&b, "%d removed, freed %s\n", len(out.GetRemovals()), colonyfile.Memory(out.GetFreedBytes()))
	}
	return write(w, b.String())
}

// DuCommand is colony du, which says what the root holds: by repository, its clone, its
// environments, caches, logs, artifacts, homes and builds; for the Mac, the tools, the caches and
// the state of Colony; and the free space of its volume.
func DuCommand(opener Opener) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "du",
		Short: "What the root holds: by repository, its clone, environments, caches, logs; the tools and caches of the Mac",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := open(opener)
			if err != nil {
				return err
			}
			defer c.Close()
			out, err := c.DiskUsage(cmd.Context())
			if err != nil {
				return &cli.ExitError{Code: client.ExitCode(err), Err: err}
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), out)
			}
			var b strings.Builder
			for _, p := range out.GetParts() {
				_, _ = fmt.Fprintf(&b, "%8s  %s\n", colonyfile.Memory(p.GetBytes()), p.GetName())
			}
			if out.GetTotalBytes() > 0 {
				_, _ = fmt.Fprintf(&b, "free %s of %s\n", colonyfile.Memory(out.GetFreeBytes()), colonyfile.Memory(out.GetTotalBytes()))
			}
			return write(cmd.OutOrStdout(), b.String())
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print what the root holds as JSON")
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
