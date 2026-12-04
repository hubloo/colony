// Package version holds the build metadata of colony: set at link time with -ldflags by make
// build, read otherwise from what the Go toolchain records in every binary it builds, as go install
// does.
package version

import (
	"runtime"
	"runtime/debug"
)

// Version is the version make build gives the binary: a release tag, or the short commit of a
// development build. Empty in a binary built without it.
var Version string

// Commit is the commit make build gives the binary. Empty in a binary built without it.
var Commit string

// shortCommit is the length of a commit as git rev-parse --short prints it, as make build does.
const shortCommit = 7

// Build is the build metadata of the running binary.
type Build struct {
	// Version is the version given at link time, else the version of the module go install
	// recorded (a tag, or a pseudo-version), else "dev".
	Version string
	// Commit is the short commit given at link time, else the one the toolchain recorded from the
	// checkout it built; empty when neither did, as for a module go install downloaded.
	Commit string
	// Go is the version of the toolchain that built the binary.
	Go string
}

// Current returns the build metadata of the running binary.
func Current() Build {
	info, _ := debug.ReadBuildInfo()
	return resolve(Version, Commit, info)
}

// resolve prefers what the link gave, then what the toolchain recorded; info is nil for a binary
// built without module support.
func resolve(version, commit string, info *debug.BuildInfo) Build {
	build := Build{Version: version, Commit: commit, Go: runtime.Version()}
	if info != nil {
		if build.Version == "" && info.Main.Version != "(devel)" {
			build.Version = info.Main.Version
		}
		if build.Commit == "" {
			build.Commit = recordedCommit(info)
		}
	}
	if build.Version == "" {
		build.Version = "dev"
	}
	return build
}

func recordedCommit(info *debug.BuildInfo) string {
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value[:min(len(setting.Value), shortCommit)]
		}
	}
	return ""
}
