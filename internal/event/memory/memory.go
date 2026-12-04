// Package memory is the bus of the events of one process: they go from publisher to subscriber
// through bounded channels.
package memory

import (
	"sync"

	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/event"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// Backlog is how many events a subscription holds before it is dropped. It covers the bursts of a
// busy queue while the subscriber reads, and bounds the memory a stuck subscriber holds.
const Backlog = 1024

// Module provides the in-memory Bus.
var Module = fx.Module("memory", fx.Provide(func() event.Bus { return New(Backlog) }))

type memory struct {
	backlog int
	// mu guards subscriptions and every send to or close of their channels, so that no event is
	// sent on a closed channel.
	mu            sync.Mutex
	subscriptions map[*subscription]struct{}
}

// New returns a bus whose subscriptions hold backlog events each.
func New(backlog int) event.Bus {
	return &memory{backlog: max(backlog, 1), subscriptions: map[*subscription]struct{}{}}
}

func (m *memory) Publish(ev *colonyv1.Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for sub := range m.subscriptions {
		select {
		case sub.events <- ev:
		default:
			m.remove(sub, event.ErrOverflow)
		}
	}
}

func (m *memory) Subscribe() event.Subscription {
	sub := &subscription{bus: m, events: make(chan *colonyv1.Event, m.backlog)}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subscriptions[sub] = struct{}{}
	return sub
}

// remove ends sub with err; the caller holds mu.
func (m *memory) remove(sub *subscription, err error) {
	if _, ok := m.subscriptions[sub]; !ok {
		return
	}
	delete(m.subscriptions, sub)
	sub.err = err
	close(sub.events)
}

type subscription struct {
	bus    *memory
	events chan *colonyv1.Event
	// err is written under the mutex of the bus, before events is closed.
	err error
}

func (s *subscription) Events() <-chan *colonyv1.Event {
	return s.events
}

func (s *subscription) Err() error {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	return s.err
}

func (s *subscription) Close() {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	s.bus.remove(s, nil)
}
