package tool_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/tool"
)

func TestTheCatalogIsPinned(t *testing.T) {
	t.Parallel()
	sha256 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for name, pinned := range tool.Catalog {
		assert.Regexp(t, sha256, pinned.SHA256, name)
		assert.Contains(t, pinned.URL, pinned.Version, name)
		assert.True(t, strings.HasPrefix(pinned.URL, "https://"), name)
		assert.NotEmpty(t, pinned.Binary, name)
		assert.Positive(t, pinned.Size, name)
	}
}

func TestTheCatalogHoldsTheToolsOfTheMac(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"mise", "simslim", "sccache", "ast-grep", "maestro", "axe", "android-cmdline-tools"} {
		assert.Contains(t, tool.Catalog, name)
	}
}

func TestAnUnknownToolNamesTheOthers(t *testing.T) {
	t.Parallel()
	err := tool.Unknown(map[string]tool.Tool{"b": {}, "a": {}}, "c")

	require.ErrorIs(t, err, tool.ErrUnknownTool)
	assert.EqualError(t, err, "UNKNOWN_TOOL: c; Colony installs a, b")
}
