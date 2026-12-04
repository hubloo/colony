// Package api serves the routes of the service, versioned in their path (/v1/…), in JSON or binary
// protobuf for an answer, in JSON lines for a stream (docs/conventions/api-evolution.md).
package api

import (
	"net/http"
	"time"

	"github.com/rs/zerolog"
	"go.uber.org/fx"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hubloo/colony/internal/event"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/version"
)

// APIVersions are the versions of the API the service serves.
var APIVersions = []string{"v1"}

// Module provides the http.Handler of the service.
var Module = fx.Module("api", fx.Provide(New))

// Params are what the routes need.
type Params struct {
	fx.In

	Events event.Bus
	Log    zerolog.Logger
}

type api struct {
	events  event.Bus
	log     zerolog.Logger
	enc     encoder
	build   version.Build
	started time.Time
}

// New returns the handler of every route of the service.
func New(p Params) http.Handler {
	log := p.Log.With().Str("module", "api").Logger()
	a := &api{
		events:  p.Events,
		log:     log,
		enc:     encoder{log: log},
		build:   version.Current(),
		started: time.Now(),
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/version", a.only(http.MethodGet, a.version))
	mux.Handle("/v1/events", a.only(http.MethodGet, a.watchEvents))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		a.enc.error(w, r, http.StatusNotFound, "NOT_FOUND", "no route "+r.URL.Path)
	})
	return mux
}

// only serves the requests of method with h and refuses the others with the error of the API.
func (a *api) only(method string, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			w.Header().Set("Allow", method)
			a.enc.error(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", r.URL.Path+" answers "+method+" only")
			return
		}
		h(w, r)
	})
}

func (a *api) version(w http.ResponseWriter, r *http.Request) {
	a.enc.message(w, r, http.StatusOK, &colonyv1.GetVersionResponse{
		Version:     a.build.Version,
		Commit:      a.build.Commit,
		Go:          a.build.Go,
		ApiVersions: APIVersions,
	})
}

// watchEvents streams the events from the subscription on: a Hello, then each event as it is
// published, until the client leaves, the service stops, or the client falls behind, told by a
// Dropped.
func (a *api) watchEvents(w http.ResponseWriter, r *http.Request) {
	sub := a.events.Subscribe()
	defer sub.Close()
	out := startStream(w)
	hello := &colonyv1.Hello{Version: a.build.Version, Started: timestamppb.New(a.started)}
	if err := out.send(&colonyv1.WatchEventsResponse{Frame: &colonyv1.WatchEventsResponse_Hello{Hello: hello}}); err != nil {
		a.log.Debug().Err(err).Msg("write the hello of the events")
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-sub.Events():
			if !open {
				a.dropped(out, sub.Err())
				return
			}
			if err := out.send(&colonyv1.WatchEventsResponse{Frame: &colonyv1.WatchEventsResponse_Event{Event: ev}}); err != nil {
				a.log.Debug().Err(err).Msg("write an event")
				return
			}
		}
	}
}

// dropped tells a subscriber the bus dropped that it fell behind.
func (a *api) dropped(out *stream, err error) {
	a.log.Warn().Err(err).Msg("dropped a subscriber of the events that fell behind")
	frame := &colonyv1.WatchEventsResponse{Frame: &colonyv1.WatchEventsResponse_Dropped{Dropped: &colonyv1.Dropped{}}}
	if err := out.send(frame); err != nil {
		a.log.Debug().Err(err).Msg("tell a subscriber it fell behind")
	}
}
