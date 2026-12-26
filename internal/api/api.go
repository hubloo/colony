// Package api serves the routes of the service, versioned in their path (/v1/…), in JSON or binary
// protobuf for an answer, in JSON lines for a stream (docs/conventions/api-evolution.md).
package api

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"go.uber.org/fx"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hubloo/colony/internal/base"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/event"
	"github.com/hubloo/colony/internal/fetcher"
	"github.com/hubloo/colony/internal/gc"
	"github.com/hubloo/colony/internal/generated"
	"github.com/hubloo/colony/internal/jobs"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/internal/queue"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/version"
)

// APIVersions are the versions of the API the service serves.
var APIVersions = []string{"v1"}

// Module provides the http.Handler of the service.
var Module = fx.Module("api", fx.Provide(New))

// Params are what the routes need. The routes of a part of the service absent are not served: a
// test serves the parts it needs.
type Params struct {
	fx.In

	Events event.Bus
	Log    zerolog.Logger
	// Jobs run the commands of the environments.
	Jobs *jobs.Jobs `optional:"true"`
	// Queue is the queue of the Mac.
	Queue *queue.Queue `optional:"true"`
	// Envs are the repositories and the environments of the root.
	Envs *env.Manager `optional:"true"`
	// Base keeps the base/ of the repositories on their default branch.
	Base *base.Keeper `optional:"true"`
	// Cleanup keeps the root within bounds.
	Cleanup *gc.Collector `optional:"true"`
	// Mocks answers the mocks of the environments, and keeps their calls.
	Mocks *mock.Listener `optional:"true"`
	// Generated keeps the values generated for the workspaces and their environments.
	Generated generated.Store `optional:"true"`
	// Fetchers are the clients that fetch the repositories of a shared root; nil when the root is
	// not shared.
	Fetchers *fetcher.Fetchers `optional:"true"`
}

type api struct {
	events  event.Bus
	jobs    *jobs.Jobs
	queue   *queue.Queue
	envs    *env.Manager
	base    *base.Keeper
	cleanup *gc.Collector
	mocks   *mock.Listener
	// generated keeps the values generated, of which the routes give the names alone.
	generated generated.Store
	fetchers  *fetcher.Fetchers
	log       zerolog.Logger
	enc       encoder
	build     version.Build
	started   time.Time
}

// New returns the handler of every route of the service.
func New(p Params) http.Handler {
	log := p.Log.With().Str("module", "api").Logger()
	a := &api{
		events:    p.Events,
		jobs:      p.Jobs,
		queue:     p.Queue,
		envs:      p.Envs,
		base:      p.Base,
		cleanup:   p.Cleanup,
		mocks:     p.Mocks,
		generated: p.Generated,
		fetchers:  p.Fetchers,
		log:       log,
		enc:       encoder{log: log},
		build:     version.Current(),
		started:   time.Now(),
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/version", a.only(http.MethodGet, a.version))
	mux.Handle("/v1/events", a.only(http.MethodGet, a.watchEvents))
	if a.jobs != nil {
		mux.Handle("/v1/runs", a.only(http.MethodPost, a.runCommand))
		mux.Handle("/v1/runs/wait", a.only(http.MethodPost, a.waitRun))
		mux.Handle("/v1/environments:find", a.only(http.MethodPost, a.findEnvironment))
		mux.Handle("/v1/database", a.only(http.MethodPost, a.askDatabase))
		mux.Handle("/v1/processes:start", a.only(http.MethodPost, a.startProcesses))
		mux.Handle("/v1/processes:list", a.only(http.MethodPost, a.listProcesses))
		mux.Handle("/v1/processes:log", a.only(http.MethodPost, a.processLog))
		mux.Handle("/v1/processes:stop", a.only(http.MethodPost, a.stopProcesses))
		mux.Handle("/v1/devices", a.only(http.MethodPost, a.askDevice))
	}
	if a.queue != nil {
		mux.Handle("/v1/queue", a.only(http.MethodGet, a.getQueue))
	}
	if a.envs != nil {
		mux.Handle("/v1/environments", a.methods(map[string]http.HandlerFunc{
			http.MethodGet: a.listEnvironments, http.MethodPost: a.createEnvironment,
		}))
		mux.Handle("/v1/environments/{name}", a.methods(map[string]http.HandlerFunc{
			http.MethodGet: a.getEnvironment, http.MethodDelete: a.removeEnvironment,
		}))
		mux.Handle("/v1/repositories", a.only(http.MethodPost, a.addRepository))
		mux.Handle("/v1/repositories:sync", a.only(http.MethodPost, a.syncRepository))
	}
	if a.fetchers != nil {
		mux.Handle("/v1/fetches", a.only(http.MethodGet, a.watchFetches))
		mux.Handle("/v1/fetches:end", a.only(http.MethodPost, a.endFetch))
	}
	if a.cleanup != nil {
		mux.Handle("/v1/gc", a.only(http.MethodPost, a.collectGarbage))
		mux.Handle("/v1/du", a.only(http.MethodGet, a.diskUsage))
	}
	if a.jobs != nil && a.mocks != nil {
		mux.Handle("/v1/mocks:calls", a.only(http.MethodPost, a.listMockCalls))
		mux.Handle("/v1/mocks:clear", a.only(http.MethodPost, a.clearMockCalls))
	}
	if a.jobs != nil && a.envs != nil && a.generated != nil {
		mux.Handle("/v1/generated:list", a.only(http.MethodPost, a.listGenerated))
		mux.Handle("/v1/generated:rotate", a.only(http.MethodPost, a.rotateGenerated))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		a.enc.error(w, r, http.StatusNotFound, "NOT_FOUND", "no route "+r.URL.Path)
	})
	return mux
}

// only serves the requests of method with h and refuses the others with the error of the API.
func (a *api) only(method string, h http.HandlerFunc) http.Handler {
	return a.methods(map[string]http.HandlerFunc{method: h})
}

// methods serves the requests of each method with its handler and refuses the others with the
// error of the API.
func (a *api) methods(handlers map[string]http.HandlerFunc) http.Handler {
	allowed := slices.Sorted(maps.Keys(handlers))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, ok := handlers[r.Method]
		if !ok {
			w.Header().Set("Allow", strings.Join(allowed, ", "))
			a.enc.error(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", r.URL.Path+" answers "+strings.Join(allowed, " and ")+" only")
			return
		}
		h(w, r)
	})
}

// fail answers an error of a request with its status, its stable code, its sentence and the exit
// code of colony it stands for.
func (a *api) fail(w http.ResponseWriter, r *http.Request, err error) {
	code := status(err)
	if code >= http.StatusInternalServerError {
		a.log.Warn().Err(err).Str("path", r.URL.Path).Msg("a request failed")
	}
	a.enc.message(w, r, code, &colonyv1.Error{Code: errorCode(err), Message: err.Error(), ExitCode: int32(exitCode(err))}) //nolint:gosec // an exit code fits
}

func (a *api) version(w http.ResponseWriter, r *http.Request) {
	a.enc.message(w, r, http.StatusOK, &colonyv1.GetVersionResponse{
		Version:     a.build.Version,
		Commit:      a.build.Commit,
		Go:          a.build.Go,
		ApiVersions: APIVersions,
		Shared:      a.fetchers != nil,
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
