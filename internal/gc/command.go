package gc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// Opener opens the collector of the root for one command, logging to stderr.
type Opener func(ctx context.Context, stderr io.Writer) (*Collector, error)

func open(cmd *cobra.Command, opener Opener) (*Collector, error) {
	c, err := opener(cmd.Context(), cmd.ErrOrStderr())
	if err != nil {
		return nil, &cli.ExitError{Code: cli.ExitMachine, Err: err}
	}
	return c, nil
}

// removal is what colony gc --json prints.
type removal struct {
	DryRun bool   `json:"dry_run"`
	Items  []Item `json:"items"`
	Bytes  int64  `json:"bytes"`
	Freed  int64  `json:"freed"`
}

// Command is colony gc, which keeps the root within bounds now, or lists what it would remove with
// --dry-run. Run from a command line, it does not know which environments run something, and takes
// every one as busy.
func Command(opener Opener) *cobra.Command {
	var dryRun, asJSON bool
	cmd := &cobra.Command{
		Use:   "gc",
		Short: "Remove what the root no longer needs: what environments gone left, old results and builds, build folders of idle environments when the disk is short",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := open(cmd, opener)
			if err != nil {
				return err
			}
			c.Busy = nil
			out := removal{DryRun: dryRun, Items: []Item{}}
			var passErr error
			if dryRun {
				reconciled, err := c.Reconcile(cmd.Context(), true)
				if err != nil {
					return &cli.ExitError{Code: cli.ExitMachine, Err: err}
				}
				items, err := c.Plan(cmd.Context())
				if err != nil {
					return &cli.ExitError{Code: cli.ExitMachine, Err: err}
				}
				out.Items = append(append(out.Items, reconciled...), items...)
			} else {
				var items []Item
				items, out.Freed, passErr = c.Pass(cmd.Context())
				out.Items = append(out.Items, items...)
			}
			for _, it := range out.Items {
				out.Bytes += it.Bytes
			}
			if err := report(cmd.OutOrStdout(), out, asJSON); err != nil {
				return err
			}
			if passErr != nil {
				return &cli.ExitError{Code: cli.ExitMachine, Err: passErr}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "List what a pass removes, removing nothing")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print what is removed as JSON")
	return cmd
}

func report(w io.Writer, out removal, asJSON bool) error {
	if asJSON {
		return printJSON(w, out)
	}
	var b strings.Builder
	for _, it := range out.Items {
		_, _ = fmt.Fprintf(&b, "%8s  %s  (%s)\n", colonyfile.Memory(it.Bytes), it.Path, it.Reason)
	}
	if out.DryRun {
		_, _ = fmt.Fprintf(&b, "%d to remove, %s\n", len(out.Items), colonyfile.Memory(out.Bytes))
	} else {
		_, _ = fmt.Fprintf(&b, "%d removed, freed %s\n", len(out.Items), colonyfile.Memory(out.Freed))
	}
	return write(w, b.String())
}

// usage is what colony du --json prints.
type usage struct {
	Parts []part `json:"parts"`
	Free  int64  `json:"free"`
	Total int64  `json:"total"`
}

type part struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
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
			c, err := open(cmd, opener)
			if err != nil {
				return err
			}
			out := usage{}
			for _, top := range []string{c.Paths.Tools(), c.Paths.Cache(), c.Paths.TrustedCache(), c.Paths.Colony()} {
				out.Parts = append(out.Parts, part{Name: filepath.Base(top), Bytes: Size(top)})
			}
			repos, err := c.Envs.AllRepos()
			if err != nil {
				return &cli.ExitError{Code: cli.ExitMachine, Err: err}
			}
			for _, r := range repos {
				p, err := env.PathsOf(c.Paths, r)
				if err != nil {
					return &cli.ExitError{Code: cli.ExitMachine, Err: err}
				}
				for _, kind := range []string{"git", "envs", "cache", "cache-trusted", "logs", "artifacts", "homes", "builds"} {
					out.Parts = append(out.Parts, part{Name: r.String() + " " + kind, Bytes: Size(filepath.Join(p.Root, kind))})
				}
			}
			slices.SortFunc(out.Parts, func(a, b part) int { return strings.Compare(a.Name, b.Name) })
			if c.Disk != nil {
				if disk, err := c.Disk(); err == nil {
					out.Free, out.Total = int64(disk.Free), int64(disk.Total)
				}
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), out)
			}
			var b strings.Builder
			for _, p := range out.Parts {
				_, _ = fmt.Fprintf(&b, "%8s  %s\n", colonyfile.Memory(p.Bytes), p.Name)
			}
			if out.Total > 0 {
				_, _ = fmt.Fprintf(&b, "free %s of %s\n", colonyfile.Memory(out.Free), colonyfile.Memory(out.Total))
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

func printJSON(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode the output: %w", err)
	}
	return write(w, string(data)+"\n")
}
