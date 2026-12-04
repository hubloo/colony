package memory_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/event"
	"github.com/hubloo/colony/internal/event/eventtest"
	"github.com/hubloo/colony/internal/event/memory"
)

func TestMemoryPassesTheContract(t *testing.T) {
	eventtest.Run(t, memory.New)
}

func TestNewKeepsRoomForOneEventAtLeast(t *testing.T) {
	b := memory.New(0)
	sub := b.Subscribe()
	defer sub.Close()

	b.Publish(eventtest.Event(0))

	assert.Len(t, sub.Events(), 1)
	assert.NoError(t, sub.Err())
}

func TestModuleProvidesTheBus(t *testing.T) {
	var got event.Bus
	fxtest.New(t, memory.Module, fx.Populate(&got)).RequireStart().RequireStop()

	assert.NotNil(t, got)
}
