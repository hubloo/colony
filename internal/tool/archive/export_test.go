package archive

import "github.com/hubloo/colony/internal/tool"

// WithPrograms is tools unpacking with the programs tar and ditto.
func WithPrograms(tools tool.Tools, tar, ditto string) tool.Tools {
	a := tools.(*archive) //nolint:forcetypeassert // the Tools of this package
	a.tar, a.ditto = tar, ditto
	return a
}
