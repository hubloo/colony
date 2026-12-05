package darwin_test

import (
	"testing"

	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/machine/darwin"
	"github.com/hubloo/colony/internal/machine/machinetest"
)

func TestTheMacPassesTheContract(t *testing.T) {
	t.Parallel()
	machinetest.Run(t, func(_ *testing.T, paths machine.Paths) machine.Machine {
		return darwin.New(paths)
	})
}

func TestOrbStackProgramFallsBackToItsName(t *testing.T) {
	t.Parallel()
	if got := darwin.OrbStackProgram("colony-no-such-program"); got != "colony-no-such-program" {
		t.Fatalf("got %s", got)
	}
}

func TestTheMacIsMeasuredWithoutAPath(t *testing.T) {
	t.Setenv("PATH", "")
	observed, err := darwin.New(machine.Paths{Root: t.TempDir()}).Observe(t.Context())
	if err != nil {
		t.Fatalf("measure without a PATH: %v", err)
	}
	if observed.CPU <= 0 || observed.Memory <= 0 {
		t.Fatalf("got %d cores and %s", observed.CPU, observed.Memory)
	}
}
