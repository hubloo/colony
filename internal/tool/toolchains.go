package tool

import (
	"context"
	"errors"
)

// ErrToolchain is returned when a version of a toolchain could not be installed.
var ErrToolchain = errors.New("TOOLCHAIN_INSTALL_FAILED")

// Toolchains are the versions of the toolchains (node, go, java…) Colony installs under its root
// for a Mac whose user lacks them. Xcode is not one of them: it is an app the user installs.
type Toolchains interface {
	// Find is the folder of a version installed whole; false when it is absent, or when an
	// install of it began and never finished.
	Find(name, version string) (string, bool)
	// Install installs a version of a toolchain, unless it is installed whole already: an install
	// that never finished is made again.
	Install(ctx context.Context, name, version string) error
	// Installed lists the versions installed whole, by toolchain, each list sorted.
	Installed() map[string][]string
}
