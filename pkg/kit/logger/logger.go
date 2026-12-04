// Package logger builds the zerolog logger every process injects through Fx.
package logger

import (
	"fmt"
	"io"

	"github.com/rs/zerolog"
)

// New returns a logger writing JSON lines to w at the given level ("debug", "info", "warn",
// "error"), or human-readable lines when pretty is set.
func New(w io.Writer, level string, pretty bool) (zerolog.Logger, error) {
	lvl, err := zerolog.ParseLevel(level)
	if err != nil {
		return zerolog.Nop(), fmt.Errorf("parse the log level %q: %w", level, err)
	}
	if pretty {
		w = zerolog.ConsoleWriter{Out: w, TimeFormat: "15:04:05"}
	}
	return zerolog.New(w).Level(lvl).With().Timestamp().Logger(), nil
}
