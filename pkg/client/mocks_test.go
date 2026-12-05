package client_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

func TestTheMocksAndTheGeneratedValuesOfAnEnvironment(t *testing.T) {
	c, s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/mocks:calls":
			write(w, &colonyv1.ListMockCallsResponse{Environment: "task_1", Mocks: []string{"sms"}, Calls: []*colonyv1.MockCall{{Mock: "sms", Method: "POST"}}})
		case "/v1/mocks:clear":
			write(w, &colonyv1.ClearMockCallsResponse{Environment: "task_1", Mocks: []string{"sms"}})
		case "/v1/generated:list":
			write(w, &colonyv1.ListGeneratedResponse{Environment: "task_1", Workspace: "shop", Shared: []string{"DATA_KEY"}})
		case "/v1/generated:rotate":
			w.WriteHeader(http.StatusNotFound)
			write(w, &colonyv1.Error{Code: "UNKNOWN_GENERATED", Message: "UNKNOWN_GENERATED: task_1 has no value NOPE", ExitCode: cli.ExitRefused})
		}
	})
	ctx := t.Context()

	calls, err := c.MockCalls(ctx, &colonyv1.ListMockCallsRequest{Folder: "/w", Mock: "sms"})
	require.NoError(t, err)
	assert.Equal(t, "POST", calls.GetCalls()[0].GetMethod())
	assert.Contains(t, s.asked["POST /v1/mocks:calls"], `"mock":"sms"`)
	cleared, err := c.ClearMockCalls(ctx, &colonyv1.ClearMockCallsRequest{Folder: "/w", Mock: ""})
	require.NoError(t, err)
	assert.Equal(t, []string{"sms"}, cleared.GetMocks())
	names, err := c.Generated(ctx, &colonyv1.ListGeneratedRequest{Folder: "/w"})
	require.NoError(t, err)
	assert.Equal(t, []string{"DATA_KEY"}, names.GetShared())
	_, err = c.RotateGenerated(ctx, &colonyv1.RotateGeneratedRequest{Folder: "/w", Name: "NOPE"})
	assert.Equal(t, cli.ExitRefused, client.ExitCode(err))
	assert.Contains(t, s.asked["POST /v1/generated:rotate"], `"name":"NOPE"`)

	gone := newClient(t, shortRoot(t))
	for _, call := range []func() error{
		func() error {
			_, err := gone.MockCalls(ctx, &colonyv1.ListMockCallsRequest{Folder: "/w", Mock: ""})
			return err
		},
		func() error {
			_, err := gone.ClearMockCalls(ctx, &colonyv1.ClearMockCallsRequest{Folder: "/w", Mock: ""})
			return err
		},
		func() error { _, err := gone.Generated(ctx, &colonyv1.ListGeneratedRequest{Folder: "/w"}); return err },
		func() error {
			_, err := gone.RotateGenerated(ctx, &colonyv1.RotateGeneratedRequest{Folder: "/w", Workspace: "", Name: "A"})
			return err
		},
	} {
		require.ErrorIs(t, call(), client.ErrNotRunning)
	}
}
