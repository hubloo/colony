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
