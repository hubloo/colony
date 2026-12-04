// Package none runs the commands as they are, with the rights of the user: the confinement of a
// Mac whose agents trust one another.
package none

import (
	"context"
	"slices"

	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/confinement"
)

// Module provides the Confinement that wraps nothing.
var Module = fx.Module("none", fx.Provide(New))

type none struct{}

// New returns the Confinement that runs every command as it is.
func New() confinement.Confinement { return none{} }

func (none) Wrap(_ context.Context, _ confinement.Scope, argv []string) ([]string, error) {
	return slices.Clone(argv), nil
}

func (none) Sandboxed() bool { return false }
