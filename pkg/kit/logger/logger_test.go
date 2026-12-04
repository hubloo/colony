package logger_test

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/pkg/kit/logger"
)

func TestNewWritesJSONAtTheLevel(t *testing.T) {
	var out bytes.Buffer
	log, err := logger.New(&out, "info", false)
	require.NoError(t, err)

	log.Debug().Msg("hidden")
	log.Info().Msg("shown")

	assert.NotContains(t, out.String(), "hidden")
	assert.Contains(t, out.String(), `"message":"shown"`)
}

func TestNewWritesPrettyLines(t *testing.T) {
	var out bytes.Buffer
	log, err := logger.New(&out, "debug", true)
	require.NoError(t, err)

	log.Info().Msg("hello")

	assert.Contains(t, out.String(), "hello")
	assert.NotContains(t, out.String(), `"message"`)
}

func TestNewRefusesAnUnknownLevel(t *testing.T) {
	_, err := logger.New(&bytes.Buffer{}, "loud", false)

	require.Error(t, err)
}
