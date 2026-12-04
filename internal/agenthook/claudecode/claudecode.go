// Package claudecode is the hook of the guard for Claude Code: its PreToolUse hook gives each
// command of the Bash tool to the guard, and denies the ones the guard refuses with its message,
// which the model reads.
package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/hubloo/colony/internal/agenthook"
	"github.com/hubloo/colony/internal/guard"
)

const (
	// name is the name the command line knows Claude Code by.
	name = "claude-code"
	// event is the hook Claude Code runs before a tool.
	event = "PreToolUse"
	// tool is the tool of Claude Code that runs shell commands, which the hook matches.
	tool = "Bash"
	// timeout is how many seconds Claude Code gives the hook; the guard answers in milliseconds.
	timeout = 10
)

// errNoCommand is returned for a request of the Bash tool that holds no command.
var errNoCommand = errors.New("the Bash tool gives no command")

type claudeCode struct {
	folders agenthook.Folders
}

// New returns the hook of Claude Code, its settings in folders.
func New(folders agenthook.Folders) agenthook.Agent {
	return &claudeCode{folders: folders}
}

func (c *claudeCode) Name() string {
	return name
}

// input is what Claude Code gives its PreToolUse hook on its standard input.
type input struct {
	HookEventName string          `json:"hook_event_name"`
	ToolName      string          `json:"tool_name"`
	ToolInput     json.RawMessage `json:"tool_input"`
	// Cwd is the folder of the session, which follows its cd.
	Cwd string `json:"cwd"`
}

func (c *claudeCode) Request(_ context.Context, r io.Reader) (agenthook.Request, bool, error) {
	var in input
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return agenthook.Request{}, false, fmt.Errorf("read the input of the hook: %w", err)
	}
	if (in.HookEventName != "" && in.HookEventName != event) || in.ToolName != tool {
		return agenthook.Request{}, false, nil
	}
	var bash struct {
		Command *string `json:"command"`
	}
	if err := json.Unmarshal(in.ToolInput, &bash); err != nil || bash.Command == nil {
		return agenthook.Request{}, false, errNoCommand
	}
	return agenthook.Request{Command: *bash.Command, Dir: in.Cwd}, true, nil
}

// output is the answer of a PreToolUse hook that decides.
type output struct {
	HookSpecificOutput decision `json:"hookSpecificOutput"`
}

type decision struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason"`
}

// Answer denies a refused command with the message of the guard. An allowed one gets no answer,
// which leaves it to the permissions of Claude Code as if there were no hook: the guard redirects,
// it never approves.
func (c *claudeCode) Answer(_ context.Context, w io.Writer, v guard.Verdict) error {
	if v.Allowed {
		return nil
	}
	data, err := marshal(output{HookSpecificOutput: decision{
		HookEventName:            event,
		PermissionDecision:       "deny",
		PermissionDecisionReason: "Colony refuses this command: " + v.Message,
	}})
	if err != nil {
		return err
	}
	if _, err := w.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write the answer: %w", err)
	}
	return nil
}

// ours says whether a handler of a hook is the one of the guard: colony hook claude-code, colony
// written by its path or not.
func ours(handler object) bool {
	raw, ok := handler.get("command")
	if !ok {
		return false
	}
	var command string
	if json.Unmarshal(raw, &command) != nil {
		return false
	}
	command = strings.TrimSpace(command)
	want := agenthook.HookCommand(name)
	return command == want || strings.HasSuffix(command, "/"+want)
}
