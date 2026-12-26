package api

import (
	"net/http"

	"github.com/hubloo/colony/internal/fetcher"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// watchFetches streams the fetches a client is asked: its name first, then each fetch of the
// requests that name it, until the client leaves or the service stops.
func (a *api) watchFetches(w http.ResponseWriter, r *http.Request) {
	attached := a.fetchers.Attach()
	defer attached.Close()
	out := startStream(w)
	frame := &colonyv1.WatchFetchesResponse{Frame: &colonyv1.WatchFetchesResponse_Fetcher{Fetcher: &colonyv1.Fetcher{Id: attached.ID}}}
	for {
		if err := out.send(frame); err != nil {
			a.log.Debug().Err(err).Msg("ask a client for a fetch")
			return
		}
		select {
		case <-r.Context().Done():
			return
		case fetch := <-attached.Asked():
			frame = fetchFrame(fetch)
		}
	}
}

func fetchFrame(fetch fetcher.Fetch) *colonyv1.WatchFetchesResponse {
	return &colonyv1.WatchFetchesResponse{Frame: &colonyv1.WatchFetchesResponse_Fetch{
		Fetch: &colonyv1.Fetch{Id: fetch.ID, Clone: fetch.Clone},
	}}
}

// endFetch takes how a fetch a client ran ended.
func (a *api) endFetch(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.EndFetchRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	if err := a.fetchers.End(req.GetId(), req.GetError()); err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.EndFetchResponse{})
}
