package colonyfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hubloo/colony/pkg/kit/cli"
)

// RepositoryCheck checks what a colony.yaml names in its repository, whose root is the folder of
// the file: the routes of its mocks.
type RepositoryCheck func(root string, f *File) []Problem

// ValidateCommand is colony validate: it checks a colony.yaml, the one of the current folder
// (getwd) unless it names another, then what it names in its repository with checks, and exits 0
// when the file is valid, 1 when it has problems, which it lists, 2 when there is no file, 4 when
// the file or the current folder cannot be read.
func ValidateCommand(getwd func() (string, error), checks ...RepositoryCheck) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "validate [file]",
		Short: "Check a " + FileName + ", the one of the current folder by default",
		Long: "Check a " + FileName + ", the one of the current folder unless a file is named, and list its problems.\n\n" +
			"Exit codes: 0 the file is valid; 1 it has problems; 2 there is no file (" + ErrNoFile.Error() + "); " +
			"4 the file or the current folder cannot be read.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := filePath(getwd, args)
			if err != nil {
				return &cli.ExitError{Code: cli.ExitMachine, Err: err}
			}
			return validate(cmd.OutOrStdout(), path, asJSON, checks)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the result as JSON")
	return cmd
}

// filePath is the file a command names, or the colony.yaml of the current folder.
func filePath(getwd func() (string, error), args []string) (string, error) {
	if len(args) == 1 {
		return args[0], nil
	}
	wd, err := getwd()
	if err != nil {
		return "", fmt.Errorf("read the current folder: %w", err)
	}
	return filepath.Join(wd, FileName), nil
}

type validation struct {
	File     string   `json:"file"`
	Valid    bool     `json:"valid"`
	Problems []string `json:"problems"`
}

func validate(w io.Writer, path string, asJSON bool, checks []RepositoryCheck) error {
	data, err := os.ReadFile(path) //nolint:gosec // the file its caller names
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return unread(w, path, asJSON, &cli.ExitError{Code: cli.ExitRefused, Err: fmt.Errorf("%w: %s", ErrNoFile, path)})
	case err != nil:
		return unread(w, path, asJSON, &cli.ExitError{Code: cli.ExitMachine, Err: err})
	}
	result := validation{File: path, Problems: []string{}}
	f, problems, err := Check(data)
	if err != nil {
		result.Problems = append(result.Problems, err.Error())
	}
	if f != nil {
		for _, check := range checks {
			problems = append(problems, check(filepath.Dir(path), f)...)
		}
	}
	for _, p := range problems {
		result.Problems = append(result.Problems, p.String())
	}
	result.Valid = len(result.Problems) == 0
	if err := report(w, result, asJSON); err != nil {
		return err
	}
	if !result.Valid {
		return &cli.ExitError{Code: cli.ExitFailed, Err: fmt.Errorf("%w: %d in %s", ErrProblems, len(result.Problems), path)}
	}
	return nil
}

// unread ends the command on a file it could not read: as JSON, with a verdict naming why, so that
// a reader of the output always has one; otherwise with the error alone, which the program prints.
func unread(w io.Writer, path string, asJSON bool, exit *cli.ExitError) error {
	if asJSON {
		if err := report(w, validation{File: path, Problems: []string{exit.Error()}}, true); err != nil {
			return err
		}
	}
	return exit
}

func report(w io.Writer, result validation, asJSON bool) error {
	if asJSON {
		encoder := json.NewEncoder(w)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(result); err != nil {
			return fmt.Errorf("write the result: %w", err)
		}
		return nil
	}
	var b strings.Builder
	if result.Valid {
		b.WriteString(result.File + ": valid\n")
	} else {
		_, _ = fmt.Fprintf(&b, "%s: %d problem(s)\n", result.File, len(result.Problems))
		for _, p := range result.Problems {
			b.WriteString("  " + p + "\n")
		}
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return fmt.Errorf("write the result: %w", err)
	}
	return nil
}
