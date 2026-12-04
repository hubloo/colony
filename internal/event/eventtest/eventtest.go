// Package eventtest is the contract every implementation of event.Bus passes.
package eventtest

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/event"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// Event returns an event that tells n apart from the others: the start of the run n.
func Event(n int) *colonyv1.Event {
	return &colonyv1.Event{Kind: &colonyv1.Event_RunStarted{RunStarted: &colonyv1.RunStarted{
		Run: &colonyv1.Run{Id: runID(n)},
	}}}
}

func runID(n int) string {
	return "run-" + strconv.Itoa(n)
}

// Run checks the contract of the bus newBus returns with subscriptions of backlog events.
func Run(t *testing.T, newBus func(backlog int) event.Bus) {
	t.Helper()

	t.Run("delivers in order to every subscriber", func(t *testing.T) {
		b := newBus(8)
		first, second := b.Subscribe(), b.Subscribe()
		defer first.Close()
		defer second.Close()

		for n := range 3 {
			b.Publish(Event(n))
		}

		for _, sub := range []event.Subscription{first, second} {
			assert.Equal(t, []string{runID(0), runID(1), runID(2)}, receive(t, sub, 3))
		}
	})

	t.Run("delivers only what is published after the subscription", func(t *testing.T) {
		b := newBus(8)
		b.Publish(Event(0))
		sub := b.Subscribe()
		defer sub.Close()

		b.Publish(Event(1))

		assert.Equal(t, []string{runID(1)}, receive(t, sub, 1))
		assert.Empty(t, sub.Events())
	})

	t.Run("publishes to nobody without failing", func(*testing.T) {
		newBus(8).Publish(Event(0))
	})

	t.Run("closes the events of a closed subscription", func(t *testing.T) {
		b := newBus(8)
		sub := b.Subscribe()

		sub.Close()
		sub.Close()
		b.Publish(Event(0))

		_, open := <-sub.Events()
		assert.False(t, open)
		require.NoError(t, sub.Err())
	})

	t.Run("drops a subscriber that falls behind once it read what it holds", func(t *testing.T) {
		b := newBus(2)
		slow, fast := b.Subscribe(), b.Subscribe()
		defer fast.Close()

		for n := range 3 {
			b.Publish(Event(n))
			assert.Equal(t, []string{runID(n)}, receive(t, fast, 1))
		}

		assert.Equal(t, []string{runID(0), runID(1)}, receive(t, slow, 2))
		_, open := <-slow.Events()
		assert.False(t, open)
		require.ErrorIs(t, slow.Err(), event.ErrOverflow)
		slow.Close()
		require.ErrorIs(t, slow.Err(), event.ErrOverflow, "closing a dropped subscription keeps why it ended")
	})

	t.Run("never makes a publisher wait for a stuck subscriber", func(t *testing.T) {
		b := newBus(1)
		stuck := b.Subscribe()
		defer stuck.Close()
		done := make(chan struct{})

		go func() {
			defer close(done)
			for n := range 10_000 {
				b.Publish(Event(n))
			}
		}()

		select {
		case <-done:
		case <-time.After(10 * time.Second):
			require.Fail(t, "the publisher waited for the subscriber")
		}
	})

	t.Run("bears publishers and subscribers at once", func(t *testing.T) {
		b := newBus(64)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for n := range 200 {
					b.Publish(Event(n))
				}
			})
			wg.Go(func() {
				for range 20 {
					sub := b.Subscribe()
					for range len(sub.Events()) {
						<-sub.Events()
					}
					sub.Close()
				}
			})
		}
		wg.Wait()
	})
}

// receive reads n events of sub and returns the identifiers of their runs.
func receive(t *testing.T, sub event.Subscription, n int) []string {
	t.Helper()
	ids := make([]string, 0, n)
	for range n {
		select {
		case ev, open := <-sub.Events():
			require.True(t, open, "the subscription ended early")
			ids = append(ids, ev.GetRunStarted().GetRun().GetId())
		case <-time.After(10 * time.Second):
			require.Fail(t, "no event arrived")
		}
	}
	return ids
}
