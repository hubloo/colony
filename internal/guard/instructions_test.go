package guard

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTheInstructionsNameEveryFamily(t *testing.T) {
	t.Parallel()
	text := Instructions()

	for _, f := range families {
		assert.Contains(t, text, f.label)
	}
	words := strings.Join(strings.Fields(text), " ")
	for _, p := range pendings {
		assert.Equal(t, p.on, strings.Contains(words, p.label), p.label)
	}
	assert.NotContains(t, text, "{refused}")
	assert.NotContains(t, text, "'")
	for _, line := range strings.Split(text, "\n") {
		assert.LessOrEqual(t, len(line), 100, line)
	}
}
