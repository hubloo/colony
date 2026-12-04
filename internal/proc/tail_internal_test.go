package proc

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheEndOfALogIsReadFromItsEnd(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "api.log")
	var b strings.Builder
	for i := range 40000 {
		b.WriteString("line " + strconv.Itoa(i) + "\n")
	}
	require.NoError(t, os.WriteFile(path, []byte(b.String()), 0o600))
	assert.Equal(t, "line 39997\nline 39998\nline 39999", tail(path, 3))
	lines := strings.Split(tail(path, 1<<20), "\n")
	assert.Less(t, len(lines), 40000, "a long log is read from its end alone")
	assert.True(t, strings.HasPrefix(lines[0], "line "), "never a line cut")
	assert.Equal(t, "line 39999", lines[len(lines)-1])
	assert.Empty(t, tail(filepath.Join(t.TempDir(), "none.log"), 3))
	assert.False(t, logged(filepath.Join(t.TempDir(), "none.log"), 0, "up"))
}
