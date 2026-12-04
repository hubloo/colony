// Package transport serves the API of the service on the transport its clients reach it through.
package transport

import (
	"context"
	"errors"
	"fmt"
	stdlog "log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"go.uber.org/fx"
)

// Transport opens the listener the clients reach the service through.
type Transport interface {
	// Listen opens the listener.
	Listen(ctx context.Context) (net.Listener, error)
	// Address names where the service listens, for the logs.
	Address() string
}

// Module serves the http.Handler of the service on its Transport for the life of the process.
var Module = fx.Module("transport", fx.Invoke(Serve))

// ServeExitCode is the exit code of the process when its server stops on its own.
const ServeExitCode = 1

// idleTimeout closes a connection that waits that long between two requests. A stream, whose
// answer never ends, is not bound by it.
const idleTimeout = 2 * time.Minute

// Serve starts an HTTP server with handler on the transport when the process starts and stops it
// when the process stops. Stopping it ends the streams first: the context of every request is
// cancelled, so that a stream, which would never end on its own, returns. A server that fails
// while running shuts the process down with ServeExitCode: a service its clients cannot reach must
// not keep running as if it were healthy.
func Serve(lc fx.Lifecycle, shutdowner fx.Shutdowner, tr Transport, handler http.Handler, log zerolog.Logger) {
	requests, endRequests := context.WithCancel(context.Background())
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       idleTimeout,
		BaseContext:       func(net.Listener) context.Context { return requests },
		ErrorLog:          stdlog.New(serverLog{log: log}, "", 0),
	}
	srv.RegisterOnShutdown(endRequests)
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			ln, err := tr.Listen(ctx)
			if err != nil {
				return fmt.Errorf("listen on %s: %w", tr.Address(), err)
			}
			log.Info().Str("address", tr.Address()).Msg("listening")
			go func() {
				if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
					log.Error().Err(err).Msg("serve")
					if err := shutdowner.Shutdown(fx.ExitCode(ServeExitCode)); err != nil {
						log.Error().Err(err).Msg("shut down after the server failed")
					}
				}
			}()
			return nil
		},
		OnStop: func(ctx context.Context) error {
			defer endRequests()
			if err := srv.Shutdown(ctx); err != nil {
				return fmt.Errorf("stop the server: %w", err)
			}
			return nil
		},
	})
}

// serverLog writes what the HTTP server reports, such as a panic of a handler, to the logs of the
// service.
type serverLog struct {
	log zerolog.Logger
}

func (l serverLog) Write(p []byte) (int, error) {
	l.log.Error().Str("report", strings.TrimSpace(string(p))).Msg("the server reports")
	return len(p), nil
}
