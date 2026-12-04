package cli

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/hubloo/colony/pkg/version"
)

func TestTheVersionLineNamesTheCommitWhenThereIsOne(t *testing.T) {
	build := version.Build{Version: "v0.1.0", Commit: "0123456", Go: "go1.27.1"}

	assert.Equal(t, "colony v0.1.0 (0123456, go1.27.1)\n", versionLine("colony", build))
}

func TestTheVersionLineLeavesOutAnUnknownCommit(t *testing.T) {
	build := version.Build{Version: "v0.1.0", Go: "go1.27.1"}

	assert.Equal(t, "colony v0.1.0 (go1.27.1)\n", versionLine("colony", build))
}
