// Package userenv gives the commands Colony runs the environment of the user, as a terminal has it,
// whoever started the service: an agent, another program, or launchd, which gives a handful of
// variables and a PATH of the system folders alone, where the tools the user installed are
// missing.
package userenv

import "context"

// Environment is the environment of the user the commands start from.
type Environment interface {
	// Environ returns the environment of the user as KEY=value entries, never empty, the same
	// whoever started the service. Before the first resolution ends, it waits for it while ctx
	// lets it, then falls back to the environment a login shell starts from, the usual folders of
	// tools first in PATH.
	Environ(ctx context.Context) []string
}
