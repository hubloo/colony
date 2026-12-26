package api_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/hubloo/colony/internal/api"
	"github.com/hubloo/colony/internal/api/apitest"
	copycloner "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/env"
	registry "github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/fetcher"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/gittest"
	"github.com/hubloo/colony/internal/git/user"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// sharedRoot serves the repositories and the environments of a shared root, and returns the folder
// of its clone of acme/api, its origin, not added yet, and a client that fetches nothing.
func sharedRoot(t *testing.T) (clone, origin string, c *client.Client) {
	t.Helper()
	origin = t.TempDir()
	gittest.Exec(t, origin, "init", "--quiet", "--initial-branch", "main")
	gittest.Write(t, filepath.Join(origin, "colony.yaml"), colonyFile)
	gittest.Exec(t, origin, "add", "-A")
	gittest.Commit(t, origin, "first")
	paths := machine.Paths{Root: t.TempDir()}
	envs := env.NewManager(paths, registry.NewRegistry(paths.Registry()), gitcli.New(), copycloner.New(), user.NewIdentity(), user.NewCredentials())
	fetchers := fetcher.New()
	envs.Fetch = fetchers.Fetch
	c = apitest.Serve(t, api.Params{Envs: envs, Fetchers: fetchers})
	return filepath.Join(paths.Repos(), "acme", "api", "git"), origin, c
}

// account is a client of the service of other that fetches with fetch.
func account(t *testing.T, other *client.Client, fetch func(ctx context.Context, clone string) error) *client.Client {
	t.Helper()
	c, err := client.New(client.Options{Root: other.Paths().Root, Fetch: fetch})
	require.NoError(t, err)
	t.Cleanup(c.Close)
	return c
}

func TestTheClientsOfASharedRootFetchForTheirOwnRequests(t *testing.T) {
	t.Parallel()
	clone, origin, none := sharedRoot(t)
	ctx := t.Context()
	var mu sync.Mutex
	var fetched []string
	c := account(t, none, func(ctx context.Context, clone string) error {
		mu.Lock()
		defer mu.Unlock()
		fetched = append(fetched, clone)
		return gitcli.New().Fetch(ctx, clone, nil)
	})
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(fetched)
	}

	version, err := c.Version(ctx)
	require.NoError(t, err)
	assert.True(t, version.GetShared())

	add := &colonyv1.AddRepositoryRequest{Repository: "acme/api", Url: origin}
	require.NoError(t, c.AddRepository(ctx, add))
	assert.Empty(t, add.GetFetcher(), "the request of the caller is left as it is")
	assert.Equal(t, 1, count())
	require.NoError(t, c.SyncRepository(ctx, &colonyv1.SyncRepositoryRequest{Repository: "acme/api"}))
	assert.Equal(t, 2, count())
	e, err := c.CreateEnvironment(ctx, &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	assert.Equal(t, 3, count())

	worktree := e.GetCheckouts()[0].GetPath()
	gittest.Write(t, filepath.Join(worktree, "README.md"), "work\n")
	gittest.Exec(t, worktree, "add", "-A")
	gittest.Commit(t, worktree, "work")
	remove := &colonyv1.RemoveEnvironmentRequest{Name: "task_1"}
	err = c.RemoveEnvironment(ctx, remove)
	assert.Equal(t, "UNPUSHED_WORK", apiError(t, err).Code)
	assert.Equal(t, 4, count(), "origin fetched once, to tell")
	remove.Discard = true
	require.NoError(t, c.RemoveEnvironment(ctx, remove))

	assert.Equal(t, []string{clone, clone, clone, clone}, fetched)
}

func TestARequestThatNeedsAFetchNobodyRunsIsRefused(t *testing.T) {
	t.Parallel()
	clone, origin, none := sharedRoot(t)

	err := none.AddRepository(t.Context(), &colonyv1.AddRepositoryRequest{Repository: "acme/api", Url: origin})

	assert.Equal(t, "NO_FETCHER", apiError(t, err).Code)
	assert.Equal(t, cli.ExitRefused, client.ExitCode(err))
	assert.NoDirExists(t, clone, "taken back")
}

func TestAFetchThatFailsTellsWhyToWhoAsked(t *testing.T) {
	t.Parallel()
	clone, origin, none := sharedRoot(t)
	c := account(t, none, func(context.Context, string) error { return errors.New("git fetch: permission denied") })

	err := c.AddRepository(t.Context(), &colonyv1.AddRepositoryRequest{Repository: "acme/api", Url: origin})

	assert.Equal(t, "FETCH_FAILED", apiError(t, err).Code)
	require.ErrorContains(t, err, "permission denied")
	assert.Equal(t, cli.ExitMachine, client.ExitCode(err))
	assert.NoDirExists(t, clone, "taken back")
}

func TestAClientThatLeavesEndsTheRequestThatNamesIt(t *testing.T) {
	t.Parallel()
	_, origin, none := sharedRoot(t)
	watched := raw(t, none, http.MethodGet, "/v1/fetches", "", nil)
	lines := bufio.NewScanner(watched.Body)
	require.True(t, lines.Scan())
	var first colonyv1.WatchFetchesResponse
	require.NoError(t, protojson.Unmarshal(lines.Bytes(), &first))
	require.NotEmpty(t, first.GetFetcher().GetId())
	ended := make(chan error, 1)
	go func() {
		ended <- none.AddRepository(t.Context(), &colonyv1.AddRepositoryRequest{
			Repository: "acme/api", Url: origin, Fetcher: first.GetFetcher().GetId(),
		})
	}()
	require.True(t, lines.Scan())
	var asked colonyv1.WatchFetchesResponse
	require.NoError(t, protojson.Unmarshal(lines.Bytes(), &asked))
	require.NotEmpty(t, asked.GetFetch().GetId())

	require.NoError(t, watched.Body.Close())

	assert.Equal(t, "NO_FETCHER", apiError(t, <-ended).Code)
}

func TestTheEndOfAFetch(t *testing.T) {
	t.Parallel()
	_, _, c := sharedRoot(t)
	resp := raw(t, c, http.MethodPost, "/v1/fetches:end", "", []byte(`{"id":"none"}`))
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "UNKNOWN_FETCH")
	assert.Equal(t, http.StatusBadRequest, raw(t, c, http.MethodPost, "/v1/fetches:end", "", []byte(`{`)).StatusCode)

	alone := apitest.Serve(t, api.Params{})
	assert.Equal(t, http.StatusNotFound, raw(t, alone, http.MethodGet, "/v1/fetches", "", nil).StatusCode, "a root nobody shares")
	version, err := alone.Version(t.Context())
	require.NoError(t, err)
	assert.False(t, version.GetShared())
}
