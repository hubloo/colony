package version

import (
	"runtime"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTheLinkWinsOverWhatTheToolchainRecorded(t *testing.T) {
	info := &debug.BuildInfo{
		Main:     debug.Module{Version: "v0.0.0-20261204120000-0123456789ab"},
		Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "0123456789abcdef"}},
	}

	build := resolve("1.2.0", "fedcba9", info)

	assert.Equal(t, Build{Version: "1.2.0", Commit: "fedcba9", Go: runtime.Version()}, build)
}

func TestGoInstallOfACheckoutGivesTheModuleVersionAndTheCommit(t *testing.T) {
	info := &debug.BuildInfo{
		Main: debug.Module{Version: "v0.0.0-20261204120000-0123456789ab"},
		Settings: []debug.BuildSetting{
			{Key: "vcs", Value: "git"},
			{Key: "vcs.revision", Value: "0123456789abcdef0123456789abcdef01234567"},
		},
	}

	build := resolve("", "", info)

	assert.Equal(t, "v0.0.0-20261204120000-0123456789ab", build.Version)
	assert.Equal(t, "0123456", build.Commit)
}

func TestGoInstallOfAReleaseGivesItsTagWithoutACommit(t *testing.T) {
	info := &debug.BuildInfo{Main: debug.Module{Version: "v0.1.0"}}

	build := resolve("", "", info)

	assert.Equal(t, Build{Version: "v0.1.0", Go: runtime.Version()}, build)
}

func TestARevisionShorterThanACommitIsKeptWhole(t *testing.T) {
	info := &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abc"}}}

	assert.Equal(t, "abc", resolve("", "", info).Commit)
}

func TestABuildWithoutVersionIsDev(t *testing.T) {
	info := &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}

	assert.Equal(t, Build{Version: "dev", Go: runtime.Version()}, resolve("", "", info))
	assert.Equal(t, Build{Version: "dev", Go: runtime.Version()}, resolve("", "", nil))
}

func TestCurrentReadsTheRunningBinary(t *testing.T) {
	build := Current()

	assert.NotEmpty(t, build.Version)
	assert.Equal(t, runtime.Version(), build.Go)
}
