package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"google.golang.org/protobuf/proto"
)

// ContentTypeStream is the media type of a stream: one JSON message per line.
const ContentTypeStream = "application/x-ndjson"

// sendTimeout bounds the write of a line of a stream: a client that reads nothing for that long is
// cut off rather than holding its stream open for ever.
var sendTimeout = 10 * time.Second

// stream writes the answer of a route that streams, as /v1/events does and the output of a run
// does: one message per line, in JSON, each flushed as it is written so that the client reads it
// as soon as it is known.
type stream struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

// startStream answers the request with a stream.
func startStream(w http.ResponseWriter) *stream {
	w.Header().Set("Content-Type", ContentTypeStream)
	w.WriteHeader(http.StatusOK)
	return &stream{w: w, rc: http.NewResponseController(w)}
}

// send writes msg as the next line and flushes it, within sendTimeout.
func (s *stream) send(msg proto.Message) error {
	// Compact JSON holds no newline: a line is a message.
	line, err := jsonOptions.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode a line: %w", err)
	}
	if err := s.deadline(time.Now().Add(sendTimeout)); err != nil {
		return err
	}
	if _, err := s.w.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("write a line: %w", err)
	}
	if err := s.rc.Flush(); err != nil {
		return fmt.Errorf("flush a line: %w", err)
	}
	// A stream waiting for its next line is not bound.
	return s.deadline(time.Time{})
}

func (s *stream) deadline(t time.Time) error {
	if err := s.rc.SetWriteDeadline(t); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return fmt.Errorf("bound the write of a line: %w", err)
	}
	return nil
}
