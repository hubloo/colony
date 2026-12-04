package machine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// ErrCannotRun is returned when the Mac cannot run the work of a repository.
var ErrCannotRun = errors.New("CANNOT_RUN")

// CanCommand is colony can: it says whether this Mac can run the work of a repository, given its
// colony.yaml (the one of the current folder, getwd, unless it names another): its exact
// toolchains, the root's or the user's (userHas), OrbStack for its services, the runtimes and the
// images of its devices, the tools that drive them, and room in the budget for its largest run.
// It prints its verdict, and exits 0 when the Mac can, 4 when it cannot or cannot be measured, 2
// when the file cannot be read or has problems.
func CanCommand(getwd func() (string, error), loadPaths func() (Paths, error), newMachine func(Paths) Machine, userHas UserHas) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "can [file]",
		Short: "Say whether this Mac can run the work of a repository, and what it lacks",
		Long: "Say whether this Mac can run the work of the repository of a " + colonyfile.FileName + ", the one of the\n" +
			"current folder unless a file is named, and what it lacks.\n\n" +
			"Exit codes: 0 the Mac can; 2 the file cannot be read or has problems; 4 the Mac cannot run it\n" +
			"(" + ErrCannotRun.Error() + "), or the Mac or the current folder cannot be read.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := canFile(getwd, args)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitMachine, Err: err}
			}
			f, err := colonyfile.Load(path)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return &cli.ExitError{Code: cli.ExitRefused, Err: fmt.Errorf("%w: %s", colonyfile.ErrNoFile, path)}
			case err != nil:
				return &cli.ExitError{Code: cli.ExitRefused, Err: err}
			}
			if problems := colonyfile.Validate(f); len(problems) > 0 {
				return &cli.ExitError{Code: cli.ExitRefused, Err: fmt.Errorf("%w: %d in %s, see colony validate", colonyfile.ErrProblems, len(problems), path)}
			}
			paths, err := loadPaths()
			if err != nil {
				return &cli.ExitError{Code: cli.ExitMachine, Err: err}
			}
			observed, wanted, err := measure(cmd, newMachine(paths), paths)
			if err != nil {
				return err
			}
			pinned := map[string][]string{}
			for name, version := range f.Toolchain {
				pinned[name] = []string{version}
			}
			r := canReport{File: path, Lacks: Can(f, observed.WithUser(cmd.Context(), pinned, userHas), Budget(wanted, observed))}
			r.Can = len(r.Lacks) == 0
			if r.Lacks == nil {
				r.Lacks = []string{}
			}
			if err := printCan(cmd.OutOrStdout(), r, asJSON); err != nil {
				return err
			}
			if !r.Can {
				return &cli.ExitError{Code: cli.ExitMachine, Err: fmt.Errorf("%w: %s", ErrCannotRun, strings.Join(r.Lacks, ", "))}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the result as JSON")
	return cmd
}

// canFile is the file colony can names, or the colony.yaml of the current folder.
func canFile(getwd func() (string, error), args []string) (string, error) {
	if len(args) == 1 {
		return args[0], nil
	}
	wd, err := getwd()
	if err != nil {
		return "", fmt.Errorf("read the current folder: %w", err)
	}
	return filepath.Join(wd, colonyfile.FileName), nil
}

type canReport struct {
	File  string   `json:"file"`
	Can   bool     `json:"can"`
	Lacks []string `json:"lacks"`
}

func printCan(w io.Writer, r canReport, asJSON bool) error {
	if asJSON {
		if err := json.NewEncoder(w).Encode(r); err != nil {
			return fmt.Errorf("print: %w", err)
		}
		return nil
	}
	var b strings.Builder
	if r.Can {
		b.WriteString("this Mac can run " + r.File + "\n")
	} else {
		b.WriteString("this Mac cannot run " + r.File + ", it lacks:\n")
		for _, l := range r.Lacks {
			b.WriteString("  " + l + "\n")
		}
		b.WriteString("→ add them to the install of " + WantedFile + ", then colony doctor --fix\n")
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return fmt.Errorf("print: %w", err)
	}
	return nil
}
