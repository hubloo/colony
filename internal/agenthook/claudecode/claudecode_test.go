package claudecode_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/agenthook"
	"github.com/hubloo/colony/internal/agenthook/agenthooktest"
	"github.com/hubloo/colony/internal/agenthook/claudecode"
	"github.com/hubloo/colony/internal/guard"
)

func TestTheContract(t *testing.T) {
	agenthooktest.Run(t, claudecode.New)
}

func newAgent(t *testing.T) (agenthook.Agent, string) {
	t.Helper()
	home := t.TempDir()
	return claudecode.New(agenthook.Folders{Home: home, Project: t.TempDir()}), filepath.Join(home, ".claude", "settings.json")
}

func TestItIsNamedClaudeCode(t *testing.T) {
	agent, _ := newAgent(t)

	assert.Equal(t, "claude-code", agent.Name())
}

func TestItReadsTheCommandOfTheBashTool(t *testing.T) {
	agent, _ := newAgent(t)
	input := `{"session_id":"abc","cwd":"/work/go","hook_event_name":"PreToolUse","tool_name":"Bash",` +
		`"tool_input":{"command":"go test ./...","description":"Run the tests","timeout":120000}}`

	req, ok, err := agent.Request(t.Context(), strings.NewReader(input))

	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, agenthook.Request{Command: "go test ./...", Dir: "/work/go"}, req)
}

func TestItLeavesTheOtherToolsAlone(t *testing.T) {
	agent, _ := newAgent(t)
	for _, input := range []string{
		`{"hook_event_name":"PreToolUse","tool_name":"Edit","tool_input":{"file_path":"a.go"}}`,
		`{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"make"}}`,
	} {
		_, ok, err := agent.Request(t.Context(), strings.NewReader(input))

		require.NoError(t, err, input)
		assert.False(t, ok, input)
	}
}

func TestABashRequestWithoutACommandFails(t *testing.T) {
	agent, _ := newAgent(t)
	for _, input := range []string{
		`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{}}`,
		`{"hook_event_name":"PreToolUse","tool_name":"Bash"}`,
		`{"tool_name":"Bash","tool_input":"make"}`,
	} {
		_, _, err := agent.Request(t.Context(), strings.NewReader(input))

		require.Error(t, err, input)
	}
}

func TestARefusalIsDeniedWithItsMessage(t *testing.T) {
	agent, _ := newAgent(t)
	var out bytes.Buffer

	err := agent.Answer(t.Context(), &out, guard.Verdict{Rule: guard.RuleHeavyTool, Message: "make runs in the queue && more → colony build"})

	require.NoError(t, err)
	assert.JSONEq(t, `{"hookSpecificOutput": {
		"hookEventName": "PreToolUse",
		"permissionDecision": "deny",
		"permissionDecisionReason": "Colony refuses this command: make runs in the queue && more → colony build"
	}}`, out.String())
	assert.Contains(t, out.String(), "&&")
}

func TestAnAllowedCommandGetsNoDecision(t *testing.T) {
	agent, _ := newAgent(t)
	var out bytes.Buffer

	err := agent.Answer(t.Context(), &out, guard.Verdict{Allowed: true})

	require.NoError(t, err)
	assert.Empty(t, out.String())
}

func TestAnAnswerThatCannotBeWrittenFails(t *testing.T) {
	agent, _ := newAgent(t)

	err := agent.Answer(t.Context(), failingWriter{}, guard.Verdict{Message: "no"})

	require.Error(t, err)
}

func TestInstallingWritesTheHook(t *testing.T) {
	agent, file := newAgent(t)

	change, err := agent.Install(t.Context(), agenthook.ScopeUser)

	require.NoError(t, err)
	assert.Equal(t, agenthook.Change{File: file, Changed: true}, change)
	//nolint:testifylint // the bytes, not only the JSON: the file is written as the agent writes it
	assert.Equal(t, `{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "colony hook claude-code",
            "timeout": 10
          }
        ]
      }
    ]
  }
}
`, read(t, file))
}

// settings are settings of Claude Code as it writes them, with hooks of their own.
const settings = `{
  "model": "opus",
  "permissions": {
    "allow": [
      "Bash(git status:*)"
    ]
  },
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Edit|Write",
        "hooks": [
          {
            "type": "command",
            "command": "check-edit && echo <ok>"
          }
        ]
      }
    ],
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "say done"
          }
        ]
      }
    ]
  },
  "env": {
    "LEVEL": 1.50
  }
}
`

func TestInstallingKeepsEverythingElse(t *testing.T) {
	agent, file := newAgent(t)
	write(t, file, settings)

	_, err := agent.Install(t.Context(), agenthook.ScopeUser)
	require.NoError(t, err)

	got := read(t, file)
	assert.True(t, strings.HasPrefix(got, `{
  "model": "opus",
  "permissions": {`), got)
	assert.Contains(t, got, `"command": "check-edit && echo <ok>"`)
	assert.Contains(t, got, `"LEVEL": 1.50`)
	assert.Contains(t, got, `"command": "colony hook claude-code"`)
	assert.Less(t, strings.Index(got, `"matcher": "Edit|Write"`), strings.Index(got, `"matcher": "Bash"`))
	assert.Less(t, strings.Index(got, `"colony hook claude-code"`), strings.Index(got, `"Stop"`))
}

func TestUninstallingGivesBackTheSettings(t *testing.T) {
	agent, file := newAgent(t)
	write(t, file, settings)
	_, err := agent.Install(t.Context(), agenthook.ScopeUser)
	require.NoError(t, err)

	change, err := agent.Uninstall(t.Context(), agenthook.ScopeUser)

	require.NoError(t, err)
	assert.True(t, change.Changed)
	assert.Equal(t, settings, read(t, file)) //nolint:testifylint // the bytes: nothing else moved
}

func TestUninstallingTheOnlyHookRemovesTheHooks(t *testing.T) {
	agent, file := newAgent(t)
	write(t, file, `{"model": "opus"}`)
	_, err := agent.Install(t.Context(), agenthook.ScopeUser)
	require.NoError(t, err)

	_, err = agent.Uninstall(t.Context(), agenthook.ScopeUser)

	require.NoError(t, err)
	assert.Equal(t, "{\n  \"model\": \"opus\"\n}\n", read(t, file)) //nolint:testifylint // the bytes: nothing else moved
}

func TestTheHookIsFoundWhereverItIs(t *testing.T) {
	agent, file := newAgent(t)
	write(t, file, `{"hooks": {"PreToolUse": [
		"not a group",
		{"matcher": "Bash", "hooks": [
			{"type": "command", "command": "audit-bash"},
			{"type": "command", "command": "/opt/go/bin/colony hook claude-code"},
			"not a handler"
		]}
	]}}`)

	installed, err := agent.Install(t.Context(), agenthook.ScopeUser)
	require.NoError(t, err)
	removed, err := agent.Uninstall(t.Context(), agenthook.ScopeUser)
	require.NoError(t, err)

	assert.False(t, installed.Changed)
	assert.True(t, removed.Changed)
	got := read(t, file)
	assert.Contains(t, got, `"not a group"`)
	assert.Contains(t, got, `"audit-bash"`)
	assert.NotContains(t, got, "colony hook")
}

func TestAnEmptyFileIsEmptySettings(t *testing.T) {
	agent, file := newAgent(t)
	write(t, file, "\n")

	change, err := agent.Install(t.Context(), agenthook.ScopeUser)

	require.NoError(t, err)
	assert.True(t, change.Changed)
	assert.Contains(t, read(t, file), "colony hook claude-code")
}

func TestSettingsOfTheWrongShapeAreRefused(t *testing.T) {
	for _, content := range []string{`[]`, `{"hooks": []}`, `{"hooks": {"PreToolUse": {}}}`, `{"a": }`} {
		agent, file := newAgent(t)
		write(t, file, content)

		_, err := agent.Install(t.Context(), agenthook.ScopeUser)

		require.Error(t, err, content)
		assert.Equal(t, content, read(t, file))
	}
}

func TestTheModeOfTheSettingsIsKept(t *testing.T) {
	agent, file := newAgent(t)
	write(t, file, "{}")
	require.NoError(t, os.Chmod(file, 0o644))

	_, err := agent.Install(t.Context(), agenthook.ScopeUser)

	require.NoError(t, err)
	info, err := os.Stat(file)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
}

func TestLinkedSettingsAreWrittenWhereTheyLive(t *testing.T) {
	agent, file := newAgent(t)
	dotfiles := filepath.Join(t.TempDir(), "settings.json")
	write(t, dotfiles, "{}")
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o750))
	require.NoError(t, os.Symlink(dotfiles, file))

	_, err := agent.Install(t.Context(), agenthook.ScopeUser)

	require.NoError(t, err)
	info, err := os.Lstat(file)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink, "the link was replaced")
	assert.Contains(t, read(t, dotfiles), "colony hook claude-code")
}

func TestSettingsThatCannotBeReadFail(t *testing.T) {
	agent, file := newAgent(t)
	require.NoError(t, os.MkdirAll(file, 0o750))

	_, err := agent.Install(t.Context(), agenthook.ScopeUser)

	require.Error(t, err)
}

func TestSettingsThatCannotBeWrittenFail(t *testing.T) {
	home := t.TempDir()
	agent := claudecode.New(agenthook.Folders{Home: home})
	require.NoError(t, os.WriteFile(filepath.Join(home, ".claude"), nil, 0o600))

	_, err := agent.Install(t.Context(), agenthook.ScopeUser)

	require.Error(t, err)
}

func read(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Clean(file))
	require.NoError(t, err)
	return string(data)
}

func write(t *testing.T, file, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o750))
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }
