package strays

import (
	"encoding/binary"
	"testing"

	"github.com/stretchr/testify/assert"
)

func procargs(argc uint32, fields ...string) []byte {
	raw := binary.LittleEndian.AppendUint32(nil, argc)
	for _, f := range fields {
		raw = append(append(raw, f...), 0)
	}
	return raw
}

func TestTheMarkIsReadInTheEnvironmentOnly(t *testing.T) {
	t.Parallel()
	mark := []byte("COLONY_RUN=abc.def")
	raw := procargs(2, "/bin/sleep", "", "", "sleep", "COLONY_RUN=abc.def", "HOME=/Users/you", "COLONY_RUN=abc.def")
	assert.True(t, inEnvironment(raw, mark, false))
	assert.True(t, inEnvironment(raw, []byte("COLONY_RUN=abc."), true), "the scope begins it")
	assert.False(t, inEnvironment(raw, []byte("COLONY_RUN=abc."), false), "a whole line only")

	arguments := procargs(2, "/bin/echo", "", "echo", "COLONY_RUN=abc.def", "HOME=/Users/you")
	assert.False(t, inEnvironment(arguments, mark, false), "an argument is no mark")
	assert.False(t, carries(-1, "COLONY_RUN=abc.def", false), "no such process")
}
