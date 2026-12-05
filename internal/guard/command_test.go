package guard_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/guard"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// colony runs the commands of the guard as the program does.
func colony(t *testing.T, args ...string) (code int, out, errOut string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	program := cli.Program{Name: "colony", Commands: guard.Commands()}
	code = program.Execute(t.Context(), args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// shortRoot returns a root whose socket stays under the length limit of a Unix socket, which the
// configuration of Colony requires of a root.
func shortRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "col")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// inAnEnvironment makes a root of Colony with an environment, and runs the test in it.
func inAnEnvironment(t *testing.T) {
	t.Helper()
	root := shortRoot(t)
	dir := filepath.Join(root, "repos", "golang", "go", "envs", "fix-vet")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	t.Setenv("COLONY_ROOT", root)
	t.Chdir(dir)
}

func TestGuardAllowsACommand(t *testing.T) {
	inAnEnvironment(t)

	code, out, errOut := colony(t, "guard", "--", "git", "status")

	assert.Equal(t, 0, code)
	assert.Equal(t, "allowed\n", out)
	assert.Empty(t, errOut)
}

func TestGuardRefusesACommandAndSaysWhatToRun(t *testing.T) {
	inAnEnvironment(t)

	code, out, errOut := colony(t, "guard", "--", "go test -race ./...")

	assert.Equal(t, cli.ExitRefused, code)
	assert.True(t, strings.HasPrefix(out, "refused: go test runs in the queue of Colony"), out)
	assert.Contains(t, out, "colony test")
	assert.Equal(t, "colony: COMMAND_REFUSED (heavy-tool)\n", errOut)
}

func TestGuardTakesTheFlagsOfTheCommand(t *testing.T) {
	inAnEnvironment(t)

	code, out, _ := colony(t, "guard", "make", "-j8", "--json")

	assert.Equal(t, cli.ExitRefused, code)
	assert.Contains(t, out, "refused: make runs in the queue of Colony")
}

func TestGuardAnswersInJSON(t *testing.T) {
	inAnEnvironment(t)

	code, out, _ := colony(t, "guard", "--json", "--", "git pull")

	assert.Equal(t, cli.ExitRefused, code)
	var v guard.Verdict
	require.NoError(t, json.Unmarshal([]byte(out), &v))
	assert.False(t, v.Allowed)
	assert.Equal(t, guard.RuleGitSync, v.Rule)
	assert.Equal(t, []string{"colony sync"}, v.Instead)

	code, out, _ = colony(t, "guard", "--json", "--", "ls")

	assert.Equal(t, 0, code)
	assert.JSONEq(t, `{"allowed": true}`, out)
}

func TestGuardAllowsEverythingOutsideAnEnvironment(t *testing.T) {
	inAnEnvironment(t)
	t.Chdir(t.TempDir())

	code, out, _ := colony(t, "guard", "--", "make test")

	assert.Equal(t, 0, code)
	assert.Equal(t, "allowed\n", out)
}

func TestGuardNeedsACommand(t *testing.T) {
	code, _, errOut := colony(t, "guard")

	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, errOut, "requires at least 1 arg")
}

func TestGuardSaysWhenItCannotFindTheRoot(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("COLONY_ROOT", "")

	code, _, errOut := colony(t, "guard", "--", "ls")

	assert.Equal(t, cli.ExitMachine, code)
	assert.Contains(t, errOut, "home")
}

func TestGuardKeepsTheRulesOfTheRoot(t *testing.T) {
	t.Setenv("COLONY_ROOT", "/tmp/a root with spaces")

	code, _, errOut := colony(t, "guard", "--", "ls")

	assert.Equal(t, cli.ExitMachine, code)
	assert.Contains(t, errOut, "INVALID_ROOT")
}

func TestGuardReportsAWriterThatFails(t *testing.T) {
	inAnEnvironment(t)
	root := cli.Program{Name: "colony", Commands: guard.Commands()}.Command()
	root.SetArgs([]string{"guard", "--", "ls"})
	root.SetOut(failingWriter{})

	err := root.ExecuteContext(t.Context())

	require.ErrorContains(t, err, "write the verdict")
}

func TestAgentsPrintsTheInstructions(t *testing.T) {
	code, out, _ := colony(t, "agents")

	assert.Equal(t, 0, code)
	assert.Equal(t, guard.Instructions(), out)
	assert.Contains(t, out, "colony test")
	assert.Contains(t, out, "`git stash`")
	assert.Contains(t, out, "`go build|test|run|generate|vet`")
}

func TestAgentsReportsAWriterThatFails(t *testing.T) {
	root := cli.Program{Name: "colony", Commands: guard.Commands()}.Command()
	root.SetArgs([]string{"agents"})
	root.SetOut(failingWriter{})

	err := root.ExecuteContext(t.Context())

	require.ErrorContains(t, err, "write the instructions")
}

func TestNewContextDefaultsTheRootToTheHome(t *testing.T) {
	home := shortRoot(t)
	t.Setenv("HOME", home)
	t.Setenv("COLONY_ROOT", "")

	c, err := guard.NewContext("src/../src")

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, ".colony"), c.Root)
	assert.Equal(t, home, c.Home)
	assert.True(t, filepath.IsAbs(c.Dir))
	assert.Equal(t, "src", filepath.Base(c.Dir))
}

func TestNewContextTakesTheRootOfTheEnvironment(t *testing.T) {
	root := shortRoot(t)
	t.Setenv("COLONY_ROOT", root)

	c, err := guard.NewContext("/")

	require.NoError(t, err)
	assert.Equal(t, root, c.Root)
}

func TestNewContextNeedsNoHomeForAGivenRoot(t *testing.T) {
	t.Setenv("COLONY_ROOT", shortRoot(t))
	t.Setenv("HOME", "")

	c, err := guard.NewContext("/")

	require.NoError(t, err)
	assert.Empty(t, c.Home)
}

func TestARootReachedThroughALinkIsTheSame(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "colony")
	require.NoError(t, os.Symlink(real, link))
	dir := filepath.Join(real, "repos", "golang", "go", "envs", "fix-vet")

	v := guard.Check("make", guard.Context{Root: link, Dir: dir})

	assert.False(t, v.Allowed)
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestGuardNamesTheCommandsOfTheColonyFileOfTheEnvironment(t *testing.T) {
	inAnEnvironment(t)
	dir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "colony.yaml"), []byte(`version: 1
install: { run: pnpm install --frozen-lockfile }
commands:
  lint: { run: "golangci-lint run ./..." }
  check: [lint]
extra:
  vet: { run: go vet ./... }
`), 0o600))

	_, out, _ := colony(t, "guard", "--json", "--", "golangci-lint run")
	var v guard.Verdict
	require.NoError(t, json.Unmarshal([]byte(out), &v))
	assert.Equal(t, []string{"colony lint"}, v.Instead)

	_, out, _ = colony(t, "guard", "--json", "--", "go vet ./internal/...")
	require.NoError(t, json.Unmarshal([]byte(out), &v))
	assert.Equal(t, []string{"colony run vet"}, v.Instead, "a command of extra runs through colony run")

	_, out, _ = colony(t, "guard", "--json", "--", "pnpm install")
	require.NoError(t, json.Unmarshal([]byte(out), &v))
	assert.Equal(t, []string{"colony install"}, v.Instead)

	_, out, _ = colony(t, "guard", "--", "cargo build")
	assert.Contains(t, out, "no command of colony.yaml runs it: declare it under extra:", "a tool colony.yaml does not run")
}

func TestTheCommandsDeclaredOutsideAnEnvironmentOrInABrokenFile(t *testing.T) {
	root := shortRoot(t)
	dir := filepath.Join(root, "repos", "golang", "go", "envs", "fix-vet")
	require.NoError(t, os.MkdirAll(dir, 0o750))

	assert.Empty(t, guard.Declared(root, t.TempDir()), "outside an environment")
	assert.Empty(t, guard.Declared(root, dir), "no colony.yaml")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "colony.yaml"), []byte("version: [\n"), 0o600))
	assert.Empty(t, guard.Declared(root, filepath.Join(dir, "src")), "a colony.yaml that does not read")
}
