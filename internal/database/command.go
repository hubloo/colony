package database

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/internal/services"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// Client asks the service for an action on the database of the environment of a folder, and gives
// what to print (Database.Do). An error it gives carries the exit code the service said
// (cli.ExitError).
type Client interface {
	Database(ctx context.Context, dir, action, arg string) (string, error)
}

// Connect gives the client of the service a command asks.
type Connect func(ctx context.Context) (Client, error)

// Command is colony db: migrate, reset, snapshot, restore and sql, on the database of the
// environment of the current folder.
func Command(getwd func() (string, error), connect Connect) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "db",
		Short: "The database of the environment of the current folder",
		// A word that names no action is refused rather than ignored.
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help() //nolint:wrapcheck // the writer's error, as it is
		},
	}
	action := func(use, short, name string, args cobra.PositionalArgs) *cobra.Command {
		return &cobra.Command{
			Use:   use,
			Short: short,
			Args:  args,
			RunE: func(cmd *cobra.Command, args []string) error {
				// The words of a statement given unquoted make it again.
				out, err := ask(cmd.Context(), getwd, connect, name, strings.Join(args, " "))
				if err != nil {
					return err
				}
				return write(cmd.OutOrStdout(), out)
			},
		}
	}
	sql := action("sql <statement>", "Run one statement on its database, read only, and print the rows", ActionSQL, cobra.MinimumNArgs(1))
	sql.Long = fmt.Sprintf(`Run one statement on the database of the environment of the current folder, and on no
other: in a read-only transaction, rolled back after it, stopped after %.0f seconds. It prints
the rows under the names of their columns, NULL for a null: at most %d rows and %d MiB of
text, the spaces lining up its columns included, the first %d characters of a value. A
statement that writes (insert, update, delete, create, alter, drop...), or several statements,
is refused: exit 1, and nothing changed.`,
		services.QueryTimeout.Seconds(), services.QueryRows, services.QueryBytes>>20, services.QueryValue)
	sql.Example = `  colony db sql "select count(*) from orders"
  colony db sql "select id, state from orders order by id desc limit 5"`
	cmd.AddCommand(
		action("migrate", "Apply the migrations of the worktree to its database", ActionMigrate, cobra.NoArgs),
		action("reset [scenario]", "Copy its database again from the template of its scenario (or another)", ActionReset, cobra.MaximumNArgs(1)),
		action("snapshot <name>", "Keep its database as it is, to restore it later", ActionSnapshot, cobra.ExactArgs(1)),
		action("restore <name>", "Put back its database as a snapshot kept it", ActionRestore, cobra.ExactArgs(1)),
		sql,
	)
	return cmd
}

// DataCommand is colony data [kind]: what the seed of the database of the environment of the
// current folder made, from its catalog (colony data accounts: the logins and what each holds).
func DataCommand(getwd func() (string, error), connect Connect) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "data [kind]",
		Short: "What the seed made, from " + services.CatalogTable + " (data accounts: the logins and what each holds)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			kind := ""
			if len(args) == 1 {
				kind = args[0]
			}
			raw, err := ask(cmd.Context(), getwd, connect, ActionData, kind)
			if err != nil {
				return err
			}
			if asJSON {
				return write(cmd.OutOrStdout(), raw)
			}
			return printCatalog(cmd.OutOrStdout(), raw)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the catalog as JSON")
	return cmd
}

// ask asks the service for an action on the database of the environment of the current folder.
func ask(ctx context.Context, getwd func() (string, error), connect Connect, action, arg string) (string, error) {
	wd, err := getwd()
	if err != nil {
		return "", &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf("current folder: %w", err)}
	}
	client, err := connect(ctx)
	if err != nil {
		return "", err
	}
	return client.Database(ctx, wd, action, arg)
}

// printCatalog writes a line per entry of the catalog: an account with its login, password and
// what it holds, anything else with its data.
func printCatalog(w io.Writer, raw string) error {
	var entries []struct {
		Kind string         `json:"kind"`
		Name string         `json:"name"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	if len(entries) == 0 {
		return write(w, "the catalog is empty: the seed of this scenario made nothing (colony db reset default)\n")
	}
	var b strings.Builder
	for _, e := range entries {
		if e.Kind == "account" {
			field := func(key string) any {
				if v, ok := e.Data[key]; ok && v != nil {
					return v
				}
				return "-"
			}
			_, _ = fmt.Fprintf(&b, "%-10s %-28v %-18v %v\n", e.Name, field("email"), field("password"), field("about"))
			continue
		}
		data, _ := json.Marshal(e.Data)
		_, _ = fmt.Fprintf(&b, "%-10s %-14s %s\n", e.Kind, e.Name, data)
	}
	return write(w, b.String())
}

func write(w io.Writer, s string) error {
	if _, err := io.WriteString(w, s); err != nil {
		return fmt.Errorf("print: %w", err)
	}
	return nil
}
