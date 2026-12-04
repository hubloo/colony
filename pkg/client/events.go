package client

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"google.golang.org/protobuf/proto"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// maxLine bounds a line of a stream of the service.
const maxLine = 16 << 20

// Events is a subscription to the events of the service.
type Events struct {
	// Hello is the first line of the stream: the version of the service and when it started.
	Hello *colonyv1.Hello

	ctx   context.Context //nolint:containedctx // the context of the request the stream answers
	body  io.ReadCloser
	lines *lines
}

// Events subscribes to the events of the service. It returns once the service listens for this
// subscriber: every event published from then on reaches it. A hello that tells the service started
// again since the last one the client read makes it check the API again. The subscription lasts
// until ctx ends or Close.
func (c *Client) Events(ctx context.Context) (*Events, error) {
	if err := c.checkAPI(ctx); err != nil {
		return nil, err
	}
	resp, err := c.request(ctx, http.MethodGet, "/v1/events") //nolint:bodyclose // Events.Close closes it
	if err != nil {
		return nil, err
	}
	events := &Events{ctx: ctx, body: resp.Body, lines: newLines(resp.Body)}
	var first colonyv1.WatchEventsResponse
	if err := events.lines.next(&first); err != nil {
		_ = events.Close()
		return nil, events.ended(err)
	}
	if events.Hello = first.GetHello(); events.Hello == nil {
		_ = events.Close()
		return nil, fmt.Errorf("%w: the stream of the events did not start with a hello", ErrIncompatibleAPI)
	}
	// A service started again by someone else, a session or an update, may serve another API.
	if c.restarted(events.Hello.GetStarted().AsTime()) {
		if err := c.checkAPI(ctx); err != nil {
			_ = events.Close()
			return nil, err
		}
	}
	return events, nil
}

// Next returns the next event, waiting for it. It skips the frames and the kinds of event a newer
// service sends that this client does not know. Once the stream ended, it returns an error:
// ErrDropped when the subscriber fell behind, ErrServiceLost when the service went away, or the
// error of the context.
func (e *Events) Next() (*colonyv1.Event, error) {
	for {
		var frame colonyv1.WatchEventsResponse
		if err := e.lines.next(&frame); err != nil {
			return nil, e.ended(err)
		}
		if frame.GetDropped() != nil {
			return nil, fmt.Errorf("%w: the service dropped this subscriber, which fell behind", ErrDropped)
		}
		if event := frame.GetEvent(); event != nil && event.GetKind() != nil {
			return event, nil
		}
	}
}

// Close ends the subscription.
func (e *Events) Close() error {
	if err := e.body.Close(); err != nil {
		return fmt.Errorf("close the stream of the events: %w", err)
	}
	return nil
}

// ended says why the stream ended with err.
func (e *Events) ended(err error) error {
	if ctxErr := e.ctx.Err(); ctxErr != nil {
		return fmt.Errorf("the stream of the events: %w", ctxErr)
	}
	if errors.Is(err, io.EOF) || lost(err) {
		return fmt.Errorf("%w: the stream of the events ended", ErrServiceLost)
	}
	return fmt.Errorf("the stream of the events: %w", err)
}

// lines reads a stream of the service: one message per line, in JSON.
type lines struct {
	scanner *bufio.Scanner
}

func newLines(r io.Reader) *lines {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), maxLine)
	return &lines{scanner: scanner}
}

// next reads the next line into msg; io.EOF when the stream ended between two lines.
func (l *lines) next(msg proto.Message) error {
	if !l.scanner.Scan() {
		if err := l.scanner.Err(); err != nil {
			return fmt.Errorf("read the stream: %w", err)
		}
		return io.EOF
	}
	if err := unmarshal.Unmarshal(l.scanner.Bytes(), msg); err != nil {
		return fmt.Errorf("read a line of the stream: %w", err)
	}
	return nil
}
