// Package confinement wraps the commands Colony runs: what decides what a command may reach. On a
// Mac whose agents trust one another, a command runs with the rights of the user; isolation
// between agents comes as another implementation, without touching what runs the commands.
package confinement

import "context"

// Scope is what a command runs for.
type Scope struct {
	// Env is the name of the environment.
	Env string
	// Repo is the repository of the environment, owner/name.
	Repo string
	// Worktree is the folder the command runs in.
	Worktree string
	// Trusted is base/, whose install and builds the environments are given.
	Trusted bool
}

// Confinement is what wraps a command.
type Confinement interface {
	// Wrap returns the program and arguments that run argv confined to what a command of scope
	// may reach, in the folder and with the environment its caller gives.
	Wrap(ctx context.Context, scope Scope, argv []string) ([]string, error)
	// Sandboxed says whether the commands run in a sandbox: macOS applies none inside another,
	// so the tools that sandbox their own work (SwiftPM, the macros of Swift) must turn it off.
	Sandboxed() bool
}
