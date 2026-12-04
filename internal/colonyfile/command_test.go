package colonyfile_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/pkg/kit/cli"
)

const valid = `version: 1
commands:
  lint: { run: pnpm lint, cpu: 1, memory: 1g }
  check: [lint]
`

// validate runs colony validate in dir and returns its exit code, its output and its errors.
func validate(t *testing.T, dir string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	program := cli.Program{
		Name:     "colony",
		Commands: []*cobra.Command{colonyfile.ValidateCommand(func() (string, error) { return dir, nil })},
	}
	var out, errOut bytes.Buffer
	code = program.Execute(t.Context(), append([]string{"validate"}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

// write writes a colony.yaml in a new folder and returns the folder.
func write(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, colonyfile.FileName), []byte(content), 0o600))
	return dir
}

func TestValidateTheFileOfTheFolder(t *testing.T) {
	t.Parallel()
	dir := write(t, valid)

	code, out, errOut := validate(t, dir)

	assert.Equal(t, 0, code)
	assert.Equal(t, filepath.Join(dir, "colony.yaml")+": valid\n", out)
	assert.Empty(t, errOut)
}

func TestValidateTheFileItNames(t *testing.T) {
	t.Parallel()
	path := filepath.Join("testdata", "go.yaml")

	code, out, _ := validate(t, t.TempDir(), path)

	assert.Equal(t, 0, code)
	assert.Equal(t, path+": valid\n", out)
}

func TestValidateReportsProblems(t *testing.T) {
	t.Parallel()
	dir := write(t, "version: 1\n")

	code, out, errOut := validate(t, dir)

	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, out, "1 problem(s)\n  commands.check: is required")
	assert.Equal(t, "colony: COLONY_FILE_PROBLEMS: 1 in "+filepath.Join(dir, "colony.yaml")+"\n", errOut)
}

func TestValidateRefusesTheKeysOfALaterVersionWithTheirLine(t *testing.T) {
	t.Parallel()
	dir := write(t, valid+"services:\n  search: { type: container, image: getmeili/meilisearch:v1.20.0, port: 7700, memory: 1g, isolation: per-env }\n")

	code, out, _ := validate(t, dir)

	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, out, "1 problem(s)\n  [6:3] services.search: NOT_YET_SUPPORTED: a container isolated per environment")
}

func TestValidateReportsAnUnknownKeyWithItsLine(t *testing.T) {
	t.Parallel()
	dir := write(t, "version: 1\ncommands:\n  test:\n    run: x\n    bogus: 1\n")

	code, out, _ := validate(t, dir)

	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, out, `INVALID_COLONY_FILE: [5:5] unknown field "bogus"`)
}

func TestValidateReportsSyntaxAsJSON(t *testing.T) {
	t.Parallel()
	dir := write(t, "version: 1\nbogus: true\n")

	code, out, _ := validate(t, dir, "--json", filepath.Join(dir, "colony.yaml"))

	assert.Equal(t, cli.ExitFailed, code)
	var got struct {
		Valid    bool     `json:"valid"`
		Problems []string `json:"problems"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.False(t, got.Valid)
	require.Len(t, got.Problems, 1)
	assert.Contains(t, got.Problems[0], `unknown field "bogus"`)
	assert.Contains(t, got.Problems[0], ">  2 | bogus: true", "the excerpt of the file, unescaped")
}

func TestValidateAsJSON(t *testing.T) {
	t.Parallel()
	dir := write(t, valid)

	code, out, _ := validate(t, dir, "--json")

	assert.Equal(t, 0, code)
	assert.JSONEq(t, `{"file":"`+filepath.Join(dir, "colony.yaml")+`","valid":true,"problems":[]}`, out)
}

func TestValidateWithoutFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	code, out, errOut := validate(t, dir)

	assert.Equal(t, cli.ExitRefused, code)
	assert.Empty(t, out)
	assert.Equal(t, "colony: NO_COLONY_FILE: "+filepath.Join(dir, "colony.yaml")+"\n", errOut)
}

func TestValidateWithoutFileAsJSON(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "colony.yaml")

	code, out, errOut := validate(t, t.TempDir(), "--json", path)

	assert.Equal(t, cli.ExitRefused, code)
	assert.JSONEq(t, `{"file":"`+path+`","valid":false,"problems":["NO_COLONY_FILE: `+path+`"]}`, out)
	assert.Equal(t, "colony: NO_COLONY_FILE: "+path+"\n", errOut)
}

func TestValidateAFileItCannotRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	code, out, errOut := validate(t, dir, dir)

	assert.Equal(t, cli.ExitMachine, code, "a problem of the Mac, not of the file")
	assert.Empty(t, out)
	assert.Equal(t, "colony: read "+dir+": is a directory\n", errOut)

	code, out, _ = validate(t, dir, "--json", dir)

	assert.Equal(t, cli.ExitMachine, code)
	assert.JSONEq(t, `{"file":"`+dir+`","valid":false,"problems":["read `+dir+`: is a directory"]}`, out)
}

func TestValidateSaysItsExitCodes(t *testing.T) {
	t.Parallel()
	code, out, _ := validate(t, t.TempDir(), "--help")

	assert.Equal(t, 0, code)
	assert.Contains(t, out, "Exit codes: 0 the file is valid; 1 it has problems; 2 there is no file (NO_COLONY_FILE)")
}

func TestValidateWithoutFolder(t *testing.T) {
	t.Parallel()
	program := cli.Program{
		Name:     "colony",
		Commands: []*cobra.Command{colonyfile.ValidateCommand(func() (string, error) { return "", errors.New("gone") })},
	}
	var errOut bytes.Buffer

	code := program.Execute(t.Context(), []string{"validate"}, &bytes.Buffer{}, &errOut)

	assert.Equal(t, cli.ExitMachine, code)
	assert.Equal(t, "colony: read the current folder: gone\n", errOut.String())
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestValidateReportsAWriteFailure(t *testing.T) {
	t.Parallel()
	dir := write(t, valid)
	missing := filepath.Join(t.TempDir(), "colony.yaml")
	for _, args := range [][]string{{"validate"}, {"validate", "--json"}, {"validate", "--json", missing}} {
		program := cli.Program{
			Name:     "colony",
			Commands: []*cobra.Command{colonyfile.ValidateCommand(func() (string, error) { return dir, nil })},
		}
		var errOut bytes.Buffer

		code := program.Execute(t.Context(), args, failingWriter{}, &errOut)

		assert.Equal(t, cli.ExitFailed, code, args)
		assert.Equal(t, "colony: write the result: closed\n", errOut.String(), args)
	}
}

func TestValidateChecksWhatTheFileNamesInItsRepository(t *testing.T) {
	t.Parallel()
	dir := write(t, valid)
	var roots []string
	routes := func(root string, _ *colonyfile.File) []colonyfile.Problem {
		roots = append(roots, root)
		return []colonyfile.Problem{{Path: "services.sms.routes", Message: "INVALID_MOCK_ROUTES: a.yaml: line 1: not a list of routes"}}
	}
	program := cli.Program{
		Name:     "colony",
		Commands: []*cobra.Command{colonyfile.ValidateCommand(func() (string, error) { return dir, nil }, routes)},
	}
	var out, errOut bytes.Buffer

	code := program.Execute(t.Context(), []string{"validate"}, &out, &errOut)

	assert.Equal(t, cli.ExitFailed, code)
	assert.Equal(t, filepath.Join(dir, "colony.yaml")+": 1 problem(s)\n"+
		"  services.sms.routes: INVALID_MOCK_ROUTES: a.yaml: line 1: not a list of routes\n", out.String())
	assert.Equal(t, []string{dir}, roots, "the repository is the folder of the file")

	require.NoError(t, os.WriteFile(filepath.Join(dir, colonyfile.FileName), []byte("version: [\n"), 0o600))
	out.Reset()
	code = program.Execute(t.Context(), []string{"validate"}, &out, &errOut)

	assert.Equal(t, cli.ExitFailed, code)
	assert.Len(t, roots, 1, "a file that does not read names nothing to check")
}
