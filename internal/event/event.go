// Package event carries the events of the service, live, from what happens to the subscribers of
// /v1/events. A subscriber that falls behind is dropped rather than holding back the service: it
// subscribes again.
package event

import (
	"errors"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// ErrOverflow ends a subscription that fell too far behind.
var ErrOverflow = errors.New("SUBSCRIBER_OVERFLOW")

// Bus publishes the events of the service to its subscriptions.
type Bus interface {
	// Publish hands event to every subscription without waiting for any of them. The event is
	// shared: nobody changes it once published.
	Publish(event *colonyv1.Event)
	// Subscribe receives the events published from now on, until the subscription is closed.
	Subscribe() Subscription
}

// Subscription is one subscriber of the events.
type Subscription interface {
	// Events delivers the events in the order they were published; it is closed when the
	// subscription ends, once the events published before are read.
	Events() <-chan *colonyv1.Event
	// Err tells why Events was closed: ErrOverflow when the subscriber fell behind, nil when it
	// closed the subscription itself.
	Err() error
	// Close ends the subscription; it may be called more than once.
	Close()
}
