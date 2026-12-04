// Package tool is what Colony installs into the tools of its root: the programs of its catalog,
// each pinned to a release and its checksum (Tools), and the versions of the toolchains the user
// lacks (Toolchains).
package tool

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Tool is a program Colony installs into the tools of its root, pinned to a release and its
// checksum.
type Tool struct {
	Version string
	// URL is the archive of the release, a .tar.gz or a .zip.
	URL string
	// SHA256 is the checksum of the archive, in hexadecimal.
	SHA256 string
	// Size is the size of the archive in bytes, as its release publishes it: a download never
	// takes more.
	Size int64
	// Binary is the program in the archive, linked from tools/bin under the name of the tool.
	Binary string
}

// Catalog are the tools Colony knows how to install, for macOS on arm64.
var Catalog = map[string]Tool{
	// mise installs the toolchains a Mac wants and the user lacks.
	"mise": {
		Version: "2026.10.25",
		URL:     "https://github.com/jdx/mise/releases/download/v2026.10.25/mise-v2026.10.25-macos-arm64.tar.gz",
		SHA256:  "774236e3247e48d78078c0bce79e5327d4e4479f1a94c8487827f178197ee39b",
		Size:    48325334,
		Binary:  "mise/bin/mise",
	},
	// simslim turns off the services an Apple simulator does not need, so that more of them boot.
	"simslim": {
		Version: "0.13.0",
		URL:     "https://github.com/MobAI-App/simslim/releases/download/v0.13.0/simslim-v0.13.0-macos-arm64.tar.gz",
		SHA256:  "76807efb5beb57b73b40959eea04defe21fc18265811a495db1509b5e7be07c1",
		Size:    4126700,
		Binary:  "simslim",
	},
	// sccache shares the compilations of rust between the worktrees.
	"sccache": {
		Version: "0.19.0",
		URL:     "https://github.com/mozilla/sccache/releases/download/v0.19.0/sccache-v0.19.0-aarch64-apple-darwin.tar.gz",
		SHA256:  "a35a0b7d622618774bc1bb8102d72562dfb21e619f88b153b370d7f89bc286af",
		Size:    8161190,
		Binary:  "sccache-v0.19.0-aarch64-apple-darwin/sccache",
	},
	"ast-grep": {
		Version: "0.51.0",
		URL:     "https://github.com/ast-grep/ast-grep/releases/download/0.51.0/app-aarch64-apple-darwin.zip",
		SHA256:  "e18e13c27ed6c4b3ec4de00745b0755dee9dc26c035e226f4dd5d147dca99cc8",
		Size:    8626879,
		Binary:  "ast-grep",
	},
	// The command-line tools of the Android SDK (sdkmanager, avdmanager), 21.0, named by Google
	// after their build; they install the rest of the SDK into tools/android-sdk.
	"android-cmdline-tools": {
		Version: "15641748",
		URL:     "https://dl.google.com/android/repository/commandlinetools-mac-15641748_latest.zip",
		SHA256:  "a2253766e128f6d4ff594d23857b67f52028a7e8773b2634dcc3d3e60d13b290",
		Size:    152127646,
		Binary:  "cmdline-tools/bin/sdkmanager",
	},
	// AXe reads the screens of the simulators through their accessibility, and taps, types and
	// swipes on them, with the frameworks next to it.
	"axe": {
		Version: "1.8.0",
		URL:     "https://github.com/cameroncooke/AXe/releases/download/v1.8.0/AXe-macOS-v1.8.0-universal.tar.gz",
		SHA256:  "7b76340b72e90d0f211bc7c4636f15009076eff07acef2f2b632b175debd8834",
		Size:    8432118,
		Binary:  "axe",
	},
	// maestro runs the end-to-end flows of the mobile apps, on java.
	"maestro": {
		Version: "2.12.0",
		URL:     "https://github.com/mobile-dev-inc/maestro/releases/download/cli-2.12.0/maestro.zip",
		SHA256:  "a6044a84542f522f434c5dc3d609e60c7446d423f3ed1b2ae513f5c48663ec5e",
		Size:    349408958,
		Binary:  "maestro/bin/maestro",
	},
}

var (
	// ErrUnknownTool is returned for a tool the catalog does not hold.
	ErrUnknownTool = errors.New("UNKNOWN_TOOL")
	// ErrChecksum is returned when an archive is not the one its tool is pinned to.
	ErrChecksum = errors.New("CHECKSUM_MISMATCH")
	// ErrTooLarge is returned when a download is larger than the archive its tool is pinned to.
	ErrTooLarge = errors.New("DOWNLOAD_TOO_LARGE")
)

// State is how a tool of the catalog is installed.
type State string

// The states of a tool.
const (
	// Absent: nothing is linked under its name.
	Absent State = "absent"
	// Broken: its link leads to nothing.
	Broken State = "broken"
	// Outdated: its link leads to another version than its pin, or is not a link Colony made.
	Outdated State = "outdated"
	// Current: its link leads to the program of its pinned version.
	Current State = "current"
)

// Tools installs the tools of a catalog into the tools of the root, each linked from tools/bin.
type Tools interface {
	// State says how a tool of the catalog is installed.
	State(name string) (State, error)
	// Install installs a tool of the catalog at its pin: it upgrades one linked to another version
	// and repairs a broken link; a current one is left as it is.
	Install(ctx context.Context, name string) error
	// Installed lists the tools of the catalog whose link leads to a program, at any version,
	// sorted.
	Installed() ([]string, error)
	// Path is the program of a tool as the commands reach it, its link in tools/bin.
	Path(name string) string
}

// Unknown is the error for a tool a catalog does not hold, naming those it holds.
func Unknown(catalog map[string]Tool, name string) error {
	return fmt.Errorf("%w: %s; Colony installs %s", ErrUnknownTool, name, strings.Join(slices.Sorted(maps.Keys(catalog)), ", "))
}
