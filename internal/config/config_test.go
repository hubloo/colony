package config_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/pkg/client"
)

func TestLoadTakesTheRootOfTheEnvironment(t *testing.T) {
	root := "/tmp/colony-root"
	t.Setenv("COLONY_ROOT", root)
	t.Setenv("COLONY_GROUP", "dev")
	t.Setenv("COLONY_LOG_LEVEL", "debug")
	t.Setenv("COLONY_LOG_PRETTY", "true")
	t.Setenv("COLONY_MOCKS_ADDR", "")

	cfg, err := config.Load()

	require.NoError(t, err)
	assert.Equal(t, config.Config{Root: root, Group: "dev", LogLevel: "debug", LogPretty: true, MocksAddr: "127.0.0.1:19990"}, cfg)
	assert.Equal(t, filepath.Join(root, "colony", "colony.sock"), cfg.Paths().Socket())
}

func TestLoadDefaultsToTheColonyFolderOfTheHome(t *testing.T) {
	home := "/Users/you"
	t.Setenv("HOME", home)
	t.Setenv("COLONY_ROOT", "")
	t.Setenv("COLONY_LOG_LEVEL", "")

	cfg, err := config.Load()

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, ".colony"), cfg.Root)
	assert.Equal(t, "info", cfg.LogLevel)
}

func TestLoadFailsWithoutAHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("COLONY_ROOT", "")

	_, err := config.Load()

	require.ErrorContains(t, err, "find the home folder")
}

func TestLoadRefusesARootTheServiceCannotLiveIn(t *testing.T) {
	for _, root := range []string{"relative", "/tmp/with space", "/tmp/" + strings.Repeat("r", 100)} {
		t.Setenv("COLONY_ROOT", root)

		_, err := config.Load()

		require.ErrorIs(t, err, client.ErrInvalidRoot, root)
	}
}

func TestLoadRefusesAMalformedValue(t *testing.T) {
	t.Setenv("COLONY_ROOT", "/tmp/colony-root")
	t.Setenv("COLONY_LOG_PRETTY", "maybe")

	_, err := config.Load()

	require.ErrorContains(t, err, "load the configuration")
}

func TestLoadTakesTheAddressOfTheMocks(t *testing.T) {
	t.Setenv("COLONY_ROOT", "/tmp/colony-root")
	t.Setenv("COLONY_MOCKS_ADDR", "127.0.0.1:0")

	cfg, err := config.Load()

	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:0", cfg.MocksAddr)
}

func TestLoadRefusesAnAddressOfTheMocksOffTheLoopback(t *testing.T) {
	t.Setenv("COLONY_ROOT", "/tmp/colony-root")
	for _, addr := range []string{"0.0.0.0:19990", "192.168.1.2:19990", "localhost:19990", "127.0.0.1", "127.0.0.1:http", "127.0.0.1:70000", "127.0.0.1:+80"} {
		t.Setenv("COLONY_MOCKS_ADDR", addr)

		_, err := config.Load()

		require.ErrorIs(t, err, config.ErrInvalidMocksAddr, addr)
	}
	for _, addr := range []string{"127.0.0.1:19990", "127.0.0.2:0", "[::1]:19990"} {
		require.NoError(t, config.CheckMocksAddr(addr), addr)
	}
}
