// Package agenthook plugs the guard into the coding agents. The guard knows no agent: each agent
// has an implementation of Agent, in a package named after it, which reads what the agent asks
// before it runs a shell command, answers with the verdict of the guard in the agent's own format,
// and installs the hook in the agent's settings (docs/guard.md).
package agenthook

import (
	"context"
	"errors"
	"io"

	"github.com/hubloo/colony/internal/guard"
)

// ErrUnknownScope is returned for a scope of settings that is neither user nor project.
var ErrUnknownScope = errors.New("UNKNOWN_SCOPE")

// ErrUnknownAgent is returned for an agent Colony has no hook for.
var ErrUnknownAgent = errors.New("UNKNOWN_AGENT")

// Scope is which settings of an agent a hook goes in.
type Scope string

const (
	// ScopeUser is the settings of the user, for every project.
	ScopeUser Scope = "user"
	// ScopeProject is the settings of the project of the current folder.
	ScopeProject Scope = "project"
)

// ParseScope reads a scope.
func ParseScope(s string) (Scope, error) {
	switch scope := Scope(s); scope {
	case ScopeUser, ScopeProject:
		return scope, nil
	default:
		return "", ErrUnknownScope
	}
}

// Folders are where the settings of an agent live.
type Folders struct {
	// Home is the home folder of the user.
	Home string
	// Project is the root of the project of the current folder: its git repository, or the
	// folder itself.
	Project string
}

// Request is a shell command an agent asks to run.
type Request struct {
	Command string
	// Dir is the folder the agent runs it in; empty when the agent does not say.
	Dir string
}

// Change says what installing or removing a hook did.
type Change struct {
	// File is the file of settings it read.
	File string
	// Changed says whether it wrote that file.
	Changed bool
}

// Agent plugs the guard into one coding agent.
type Agent interface {
	// Name is the name the command line knows the agent by: claude-code.
	Name() string
	// Request reads what the agent asks its hook. It is false when the agent runs no shell
	// command, which the guard has nothing to say about.
	Request(ctx context.Context, r io.Reader) (Request, bool, error)
	// Answer writes the verdict of the guard as the agent reads it: an allowed command goes on as
	// the agent would run it, a refused one is denied with the message of the guard.
	Answer(ctx context.Context, w io.Writer, v guard.Verdict) error
	// Install adds the hook to the settings of the agent at scope, keeping everything else in
	// them; installing it again changes nothing.
	Install(ctx context.Context, scope Scope) (Change, error)
	// Uninstall removes the hook from the settings of the agent at scope.
	Uninstall(ctx context.Context, scope Scope) (Change, error)
}

// New makes the Agent of one coding agent, its settings in folders.
type New func(folders Folders) Agent

// HookCommand is the command line an agent runs as the hook of the guard: colony hook <agent>.
func HookCommand(agent string) string {
	return "colony hook " + agent
}
