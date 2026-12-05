package simctl_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/device/simctl"
	"github.com/hubloo/colony/internal/machine"
)

func TestTheSimulatorsAreThoseOfTheToolsOfTheRoot(t *testing.T) {
	t.Parallel()
	paths := machine.Paths{Root: t.TempDir()}
	var logs strings.Builder

	assert.Nil(t, simctl.ForRoot(paths, nil, zerolog.New(&logs)), "no simslim yet")
	assert.Contains(t, logs.String(), "colony doctor --fix")

	simslim := filepath.Join(paths.Tools(), "bin", "simslim")
	require.NoError(t, os.MkdirAll(filepath.Dir(simslim), 0o750))
	require.NoError(t, os.WriteFile(simslim, []byte("#!/bin/sh\nexit 1\n"), 0o700)) //nolint:gosec // a program never run
	var sim device.Simulator
	fxtest.New(t, fx.Supply(paths, zerolog.Nop()), simctl.Module, fx.Populate(&sim)).RequireStart().RequireStop()
	assert.NotNil(t, sim, "found by its files alone: nothing runs")
}
