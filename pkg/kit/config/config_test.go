package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/pkg/kit/config"
)

type sample struct {
	Name  string `env:"KIT_TEST_NAME" envDefault:"fallback"`
	Count int    `env:"KIT_TEST_COUNT"`
}

func TestLoadReadsTheEnvironment(t *testing.T) {
	t.Setenv("KIT_TEST_NAME", "given")
	t.Setenv("KIT_TEST_COUNT", "3")

	cfg, err := config.Load[sample]()

	require.NoError(t, err)
	assert.Equal(t, sample{Name: "given", Count: 3}, cfg)
}

func TestLoadAppliesTheDefaults(t *testing.T) {
	cfg, err := config.Load[sample]()

	require.NoError(t, err)
	assert.Equal(t, "fallback", cfg.Name)
}

func TestLoadRefusesAMalformedValue(t *testing.T) {
	t.Setenv("KIT_TEST_COUNT", "three")

	_, err := config.Load[sample]()

	require.Error(t, err)
}

func TestEnvironReturnsTheWholeEnvironment(t *testing.T) {
	t.Setenv("KIT_TEST_NAME", "given")

	assert.Contains(t, config.Environ(), "KIT_TEST_NAME=given")
}

func TestHomeReadsTheHomeFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	got, err := config.Home()

	require.NoError(t, err)
	assert.Equal(t, home, got)
}

func TestHomeFailsWithoutOne(t *testing.T) {
	t.Setenv("HOME", "")

	_, err := config.Home()

	require.Error(t, err)
}
