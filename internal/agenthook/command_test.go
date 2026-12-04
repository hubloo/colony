package agenthook_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/agenthook"
	"github.com/hubloo/colony/internal/agenthook/claudecode"
	"github.com/hubloo/colony/internal/agenthook/mocks"
	"github.com/hubloo/colony/internal/guard"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// colony runs the commands of the hooks as the program does, its input given.
func colony(t *testing.T, stdin string, agents []agenthook.New, args ...string) (code int, out, errOut string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	root := cli.Program{Name: "colony", Commands: agenthook.Commands(agents...)}.Command()
	root.SetArgs(args)
	root.SetIn(strings.NewReader(stdin))
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	if err := root.ExecuteContext(t.Context()); err != nil {
		code = cli.Code(err)
		stderr.WriteString(err.Error())
	}
	return code, stdout.String(), stderr.String()
}

var claudeCode = []agenthook.New{claudecode.New}

// setUp gives the test a home, a root of Colony with an environment, and runs it in a project.
func setUp(t *testing.T) (home, env, project string) {
	t.Helper()
	home = t.TempDir()
	root, err := os.MkdirTemp("/tmp", "col")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	env = filepath.Join(root, "repos", "golang", "go", "envs", "fix-vet")
	project = t.TempDir()
	require.NoError(t, os.MkdirAll(env, 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(project, ".git"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(project, "src", "cmd"), 0o750))
	t.Setenv("HOME", home)
	t.Setenv("COLONY_ROOT", root)
	t.Chdir(filepath.Join(project, "src", "cmd"))
	return home, env, project
}

func bash(command, cwd string) string {
	return `{"hook_event_name":"PreToolUse","tool_name":"Bash","cwd":"` + cwd + `","tool_input":{"command":"` + command + `"}}`
}

func TestTheHookDeniesWhatTheGuardRefuses(t *testing.T) {
	_, env, _ := setUp(t)

	code, out, _ := colony(t, bash("go test ./...", env), claudeCode, "hook", "claude-code")

	assert.Equal(t, 0, code)
	assert.Contains(t, out, `"permissionDecision":"deny"`)
	assert.Contains(t, out, "colony test")
}

func TestTheHookLetsTheRestThrough(t *testing.T) {
	_, env, _ := setUp(t)
	for _, input := range []string{
		bash("git status", env),
		bash("go test ./...", "/tmp"),
		`{"hook_event_name":"PreToolUse","tool_name":"Read","tool_input":{"file_path":"a"}}`,
	} {
		code, out, errOut := colony(t, input, claudeCode, "hook", "claude-code")

		assert.Equal(t, 0, code, input)
		assert.Empty(t, out, input)
		assert.Empty(t, errOut, input)
	}
}

func TestTheHookJudgesInTheCurrentFolderWhenTheAgentNamesNone(t *testing.T) {
	_, env, _ := setUp(t)
	t.Chdir(env)

	_, out, _ := colony(t, bash("make", ""), claudeCode, "hook", "claude-code")

	assert.Contains(t, out, `"deny"`)
}

func TestTheHookRefusesWhatItCannotRead(t *testing.T) {
	setUp(t)

	code, out, _ := colony(t, "not json", claudeCode, "hook", "claude-code")

	assert.Equal(t, 0, code)
	assert.Contains(t, out, `"deny"`)
	assert.Contains(t, out, "Colony refuses this command: it cannot be judged (read the request of claude-code")
}

func TestTheHookRefusesWithoutAHome(t *testing.T) {
	_, env, _ := setUp(t)
	agent := mocks.NewAgent(t)
	agent.EXPECT().Name().Return("demo")
	agent.EXPECT().Request(mock.Anything, mock.Anything).Return(agenthook.Request{Command: "ls", Dir: env}, true, nil)
	agent.EXPECT().Answer(mock.Anything, mock.Anything, mock.MatchedBy(func(v guard.Verdict) bool {
		return !v.Allowed && strings.Contains(v.Message, "home")
	})).Return(nil)
	t.Setenv("HOME", "")
	t.Setenv("COLONY_ROOT", "")

	code, _, _ := colony(t, "", []agenthook.New{func(agenthook.Folders) agenthook.Agent { return agent }}, "hook", "demo")

	assert.Equal(t, 0, code)
}

func TestTheHookSaysWhenItCannotAnswer(t *testing.T) {
	_, env, _ := setUp(t)
	agent := mocks.NewAgent(t)
	agent.EXPECT().Name().Return("demo")
	agent.EXPECT().Request(mock.Anything, mock.Anything).Return(agenthook.Request{Command: "make", Dir: env}, true, nil)
	agent.EXPECT().Answer(mock.Anything, mock.Anything, mock.Anything).Return(errors.New("closed"))

	code, _, errOut := colony(t, "", []agenthook.New{func(agenthook.Folders) agenthook.Agent { return agent }}, "hook", "demo")

	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, errOut, "answer demo: closed")
}

func TestAnUnknownAgentIsRefused(t *testing.T) {
	setUp(t)

	code, _, errOut := colony(t, "", claudeCode, "hook", "codex")

	assert.Equal(t, cli.ExitRefused, code)
	assert.Contains(t, errOut, "UNKNOWN_AGENT")
	assert.Contains(t, errOut, "claude-code")
}

func TestHooksInstallAndUninstallInTheSettingsOfTheUser(t *testing.T) {
	home, _, _ := setUp(t)
	file := filepath.Join(home, ".claude", "settings.json")

	steps := []struct {
		args []string
		out  string
	}{
		{[]string{"hooks", "install", "--agent", "claude-code"}, "installed the hook of claude-code in " + file},
		{[]string{"hooks", "install", "--agent", "claude-code", "--scope", "user"}, "the hook of claude-code is already in " + file},
		{[]string{"hooks", "uninstall", "--agent", "claude-code"}, "removed the hook of claude-code from " + file},
		{[]string{"hooks", "uninstall", "--agent", "claude-code"}, "the hook of claude-code is not in " + file},
	}
	for _, step := range steps {
		code, out, errOut := colony(t, "", claudeCode, step.args...)

		assert.Equal(t, 0, code, errOut)
		assert.Equal(t, step.out+"\n", out)
	}
}

func TestHooksInstallInTheProjectOfTheCurrentFolder(t *testing.T) {
	_, _, project := setUp(t)

	code, out, _ := colony(t, "", claudeCode, "hooks", "install", "--agent", "claude-code", "--scope", "project")

	assert.Equal(t, 0, code)
	assert.Contains(t, out, filepath.Join(filepath.Base(project), ".claude", "settings.json"))
	assert.FileExists(t, filepath.Join(project, ".claude", "settings.json"))
}

func TestHooksInstallInTheCurrentFolderOutsideARepository(t *testing.T) {
	setUp(t)
	dir := t.TempDir()
	t.Chdir(dir)

	_, out, _ := colony(t, "", claudeCode, "hooks", "install", "--agent", "claude-code", "--scope", "project")

	assert.Contains(t, out, filepath.Join(filepath.Base(dir), ".claude", "settings.json"))
}

func TestHooksRefuseWhatTheyDoNotKnow(t *testing.T) {
	setUp(t)

	scope, _, scopeErr := colony(t, "", claudeCode, "hooks", "install", "--agent", "claude-code", "--scope", "system")
	agent, _, agentErr := colony(t, "", claudeCode, "hooks", "uninstall", "--agent", "codex")
	missing, _, missingErr := colony(t, "", claudeCode, "hooks", "install")

	assert.Equal(t, cli.ExitRefused, scope)
	assert.Contains(t, scopeErr, "UNKNOWN_SCOPE")
	assert.Equal(t, cli.ExitRefused, agent)
	assert.Contains(t, agentErr, "UNKNOWN_AGENT")
	assert.Equal(t, cli.ExitFailed, missing)
	assert.Contains(t, missingErr, `"agent" not set`)
}

func TestHooksSayWhenTheSettingsCannotBeChanged(t *testing.T) {
	home, _, _ := setUp(t)
	require.NoError(t, os.WriteFile(filepath.Join(home, ".claude"), nil, 0o600))

	code, _, errOut := colony(t, "", claudeCode, "hooks", "install", "--agent", "claude-code")

	assert.Equal(t, cli.ExitFailed, code)
	assert.Contains(t, errOut, "install the hook of claude-code")
}

func TestHooksNeedAHome(t *testing.T) {
	setUp(t)
	t.Setenv("HOME", "")

	code, _, errOut := colony(t, "", claudeCode, "hooks", "install", "--agent", "claude-code")

	assert.Equal(t, cli.ExitMachine, code)
	assert.Contains(t, errOut, "home")
}

func TestHooksReportAWriterThatFails(t *testing.T) {
	setUp(t)
	root := cli.Program{Name: "colony", Commands: agenthook.Commands(claudeCode...)}.Command()
	root.SetArgs([]string{"hooks", "install", "--agent", "claude-code"})
	root.SetOut(failingWriter{})

	err := root.ExecuteContext(t.Context())

	require.ErrorContains(t, err, "write the report")
}

func TestParseScope(t *testing.T) {
	user, userErr := agenthook.ParseScope("user")
	project, projectErr := agenthook.ParseScope("project")
	_, err := agenthook.ParseScope("")

	require.NoError(t, userErr)
	require.NoError(t, projectErr)
	assert.Equal(t, agenthook.ScopeUser, user)
	assert.Equal(t, agenthook.ScopeProject, project)
	require.ErrorIs(t, err, agenthook.ErrUnknownScope)
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }
