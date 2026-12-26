package client_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// sharedService is a fake service of a shared root, whose routes of the fetches a test gives.
func sharedService(t *testing.T, routes map[string]http.HandlerFunc) *client.Client {
	t.Helper()
	root := shortRoot(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/version", func(w http.ResponseWriter, _ *http.Request) {
		write(w, &colonyv1.GetVersionResponse{Version: "v1.0.0", ApiVersions: []string{client.APIVersion}, Shared: true})
	})
	for route, h := range routes {
		mux.HandleFunc(route, h)
	}
	fake(t, root, mux)
	c, err := client.New(client.Options{Root: root, Fetch: func(context.Context, string) error { return nil }})
	require.NoError(t, err)
	t.Cleanup(c.Close)
	return c
}

func TestARequestIsNotSentWhenTheFetchesCannotBeWatched(t *testing.T) {
	sent := false
	sync := func(w http.ResponseWriter, _ *http.Request) {
		sent = true
		write(w, &colonyv1.SyncRepositoryResponse{})
	}
	req := &colonyv1.SyncRepositoryRequest{Repository: "acme/api"}

	c := sharedService(t, map[string]http.HandlerFunc{"/v1/repositories:sync": sync, "/v1/fetches": http.NotFound})
	require.Error(t, c.SyncRepository(t.Context(), req))

	c = sharedService(t, map[string]http.HandlerFunc{
		"/v1/repositories:sync": sync, "/v1/fetches": func(http.ResponseWriter, *http.Request) {},
	})
	require.ErrorIs(t, c.SyncRepository(t.Context(), req), client.ErrServiceLost)
	assert.False(t, sent)
}

func TestAClientThatCannotTellTheEndOfAFetchLeaves(t *testing.T) {
	left := make(chan struct{})
	c := sharedService(t, map[string]http.HandlerFunc{
		"/v1/fetches": func(w http.ResponseWriter, r *http.Request) {
			defer close(left)
			write(w, &colonyv1.WatchFetchesResponse{Frame: &colonyv1.WatchFetchesResponse_Fetcher{Fetcher: &colonyv1.Fetcher{Id: "me"}}})
			write(w, &colonyv1.WatchFetchesResponse{})
			write(w, &colonyv1.WatchFetchesResponse{Frame: &colonyv1.WatchFetchesResponse_Fetch{Fetch: &colonyv1.Fetch{Id: "1", Clone: "/clone"}}})
			<-r.Context().Done()
		},
		"/v1/fetches:end": http.NotFound,
		"/v1/repositories:sync": func(w http.ResponseWriter, _ *http.Request) {
			// The service waits for the fetch of a client that is there.
			<-left
			w.WriteHeader(http.StatusBadRequest)
			write(w, &colonyv1.Error{Code: "NO_FETCHER"})
		},
	})

	err := c.SyncRepository(t.Context(), &colonyv1.SyncRepositoryRequest{Repository: "acme/api"})

	require.ErrorContains(t, err, "NO_FETCHER")
}
