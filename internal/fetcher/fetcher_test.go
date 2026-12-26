package fetcher_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/fetcher"
)

// ask fetches a clone for the client id, and gives how the fetch ends.
func ask(ctx context.Context, f *fetcher.Fetchers, id string) <-chan error {
	done := make(chan error, 1)
	go func() { done <- f.Fetch(fetcher.Naming(ctx, id), "/clones/api") }()
	return done
}

func TestTheClientARequestNamesRunsItsFetch(t *testing.T) {
	f := fetcher.New()
	one, other := f.Attach(), f.Attach()
	defer one.Close()
	defer other.Close()
	assert.NotEqual(t, one.ID, other.ID)

	done := ask(t.Context(), f, one.ID)
	fetch := <-one.Asked()
	assert.Equal(t, "/clones/api", fetch.Clone)
	require.NoError(t, f.End(fetch.ID, ""))
	require.NoError(t, <-done)

	require.ErrorIs(t, f.End(fetch.ID, ""), fetcher.ErrUnknownFetch, "ended once")
}

func TestAFetchThatFailsSaysWhy(t *testing.T) {
	f := fetcher.New()
	a := f.Attach()
	defer a.Close()

	done := ask(t.Context(), f, a.ID)
	require.NoError(t, f.End((<-a.Asked()).ID, "git fetch: permission denied"))

	err := <-done
	require.ErrorIs(t, err, fetcher.ErrFetchFailed)
	require.ErrorContains(t, err, "permission denied")
}

func TestAFetchNoClientIsThereToRunFails(t *testing.T) {
	f := fetcher.New()
	require.ErrorIs(t, f.Fetch(t.Context(), "/clones/api"), fetcher.ErrNoFetcher, "a request that names none, or the service itself")
	require.ErrorIs(t, f.Fetch(fetcher.Naming(t.Context(), ""), "/clones/api"), fetcher.ErrNoFetcher)

	a := f.Attach()
	a.Close()
	require.ErrorIs(t, f.Fetch(fetcher.Naming(t.Context(), a.ID), "/clones/api"), fetcher.ErrNoFetcher, "one that left")
}

func TestAClientThatLeavesEndsTheFetchItRuns(t *testing.T) {
	f := fetcher.New()
	a := f.Attach()

	running := ask(t.Context(), f, a.ID)
	fetch := <-a.Asked()
	a.Close()

	require.ErrorIs(t, <-running, fetcher.ErrNoFetcher)
	require.ErrorIs(t, f.End(fetch.ID, ""), fetcher.ErrUnknownFetch)
}

func TestARequestThatEndsWaitsForNoFetch(t *testing.T) {
	f := fetcher.New()
	a := f.Attach()
	defer a.Close()
	ctx, cancel := context.WithCancel(t.Context())

	running := ask(ctx, f, a.ID)
	<-a.Asked()
	cancel()
	require.ErrorIs(t, <-running, context.Canceled)

	require.ErrorIs(t, <-ask(ctx, f, a.ID), context.Canceled, "never asked")
}

func TestOnlyASharedRootIsFetchedByItsClients(t *testing.T) {
	var f *fetcher.Fetchers
	fxtest.New(t, fx.Supply(config.Config{}), fetcher.Module, fx.Populate(&f)).RequireStart().RequireStop()
	assert.Nil(t, f)

	fxtest.New(t, fx.Supply(config.Config{Group: "staff"}), fetcher.Module, fx.Populate(&f)).RequireStart().RequireStop()
	assert.NotNil(t, f)
}
