package api_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/api"
	"github.com/hubloo/colony/internal/api/apitest"
	"github.com/hubloo/colony/internal/generated"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

const mocksFile = `version: 1
services:
  sms: { type: mock, routes: mocks/sms }
  push: { type: mock, routes: mocks/push }
generated:
  DATA_KEY: { format: hex, bytes: 32 }
  OTP_SEED: { format: base64, bytes: 16, scope: env }
env:
  SMS_API_URL: ${services.sms.url}
  DATA_KEY: ${generated.DATA_KEY}
  OTP_SEED: ${generated.OTP_SEED}
commands:
  test: { run: 'echo "$SMS_API_URL"', cpu: 1, memory: 256m }
  check: [test]
`

const smsRoutes = `- when: { method: POST, path: /v1/messages }
  respond: { status: 201, json: { sid: SM1 } }
`

// mocked is a service whose acme/api declares mocks and generated values, with an environment of
// it whose test ran once: its values made, and the URL of its mock sms printed.
func mocked(t *testing.T) (s *apitest.Service, dir, url string) {
	t.Helper()
	s = apitest.NewService(t, map[string]string{
		"colony.yaml": mocksFile, "mocks/sms/messages.yaml": smsRoutes, "mocks/push/push.yaml": "[]\n",
	})
	e, err := s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	dir = e.GetCheckouts()[0].GetPath()
	var out strings.Builder
	answer, err := s.Client.Run(t.Context(), client.RunOptions{Folder: dir, Command: "test"}, &out)
	require.NoError(t, err)
	require.Zero(t, answer.End.GetExitCode(), out.String())
	return s, dir, strings.TrimSpace(out.String())
}

func call(t *testing.T, method, url, body string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestTheCallsOfTheMocksThroughTheAPI(t *testing.T) {
	t.Parallel()
	s, dir, url := mocked(t)
	ctx := t.Context()
	assert.True(t, strings.HasPrefix(url, "http://"+s.Mocks.Addr()+"/m/"), url)
	require.Equal(t, http.StatusCreated, call(t, http.MethodPost, url+"/v1/messages?to=1", "\xff not UTF-8"))
	require.Equal(t, http.StatusNotFound, call(t, http.MethodGet, url+"/v1/nothing", ""))

	calls, err := s.Client.MockCalls(ctx, &colonyv1.ListMockCallsRequest{Folder: dir, Mock: ""})
	require.NoError(t, err)
	assert.Equal(t, "task_1", calls.GetEnvironment())
	assert.Equal(t, []string{"push", "sms"}, calls.GetMocks(), "every mock of its colony.yaml")
	require.Len(t, calls.GetCalls(), 2)
	first := calls.GetCalls()[0]
	assert.Equal(t, "sms", first.GetMock())
	assert.Equal(t, "POST", first.GetMethod())
	assert.Equal(t, "/v1/messages", first.GetPath())
	assert.Equal(t, "to=1", first.GetQuery())
	assert.Equal(t, "messages.yaml#1", first.GetRoute())
	assert.Equal(t, int32(http.StatusCreated), first.GetStatus())
	assert.Equal(t, "� not UTF-8", first.GetBody(), "a byte that is not UTF-8 replaced")
	assert.NotZero(t, first.GetAt().AsTime())
	assert.Empty(t, calls.GetCalls()[1].GetRoute(), "no route matched")

	pushed, err := s.Client.MockCalls(ctx, &colonyv1.ListMockCallsRequest{Folder: dir, Mock: "push"})
	require.NoError(t, err)
	assert.Equal(t, []string{"push"}, pushed.GetMocks())
	assert.Empty(t, pushed.GetCalls())

	_, err = s.Client.MockCalls(ctx, &colonyv1.ListMockCallsRequest{Folder: dir, Mock: "mail"})
	apiErr := apiError(t, err)
	assert.Equal(t, http.StatusNotFound, apiErr.Status)
	assert.Equal(t, "UNKNOWN_MOCK", apiErr.Code)
	assert.Contains(t, apiErr.Message, "this repository has the mocks push, sms")
	assert.Equal(t, cli.ExitRefused, client.ExitCode(err))
	_, err = s.Client.MockCalls(ctx, &colonyv1.ListMockCallsRequest{Folder: t.TempDir(), Mock: ""})
	assert.Equal(t, "ENV_NOT_FOUND", apiError(t, err).Code)

	cleared, err := s.Client.ClearMockCalls(ctx, &colonyv1.ClearMockCallsRequest{Folder: dir, Mock: "sms"})
	require.NoError(t, err)
	assert.Equal(t, []string{"sms"}, cleared.GetMocks())
	calls, err = s.Client.MockCalls(ctx, &colonyv1.ListMockCallsRequest{Folder: dir, Mock: ""})
	require.NoError(t, err)
	assert.Empty(t, calls.GetCalls())
	_, err = s.Client.ClearMockCalls(ctx, &colonyv1.ClearMockCallsRequest{Folder: dir, Mock: "mail"})
	assert.Equal(t, "UNKNOWN_MOCK", apiError(t, err).Code)

	require.Equal(t, http.StatusCreated, call(t, http.MethodPost, url+"/v1/messages", ""))
	require.NoError(t, s.Client.RemoveEnvironment(ctx, &colonyv1.RemoveEnvironmentRequest{Name: "task_1", Discard: true}))
	assert.Equal(t, http.StatusNotFound, call(t, http.MethodPost, url+"/v1/messages", ""), "its mocks went with it")
}

func TestTheMocksNotServedSaySo(t *testing.T) {
	t.Parallel()
	s, dir, _ := mocked(t)
	taken := s.Mocks.Addr()
	secret, err := mock.LoadSecret(s.Paths.Colony())
	require.NoError(t, err)
	l, err := mock.NewListener(taken, secret, mock.Registered(s.Envs.Registry), zerolog.Nop())
	require.NoError(t, err)
	require.NoError(t, l.Start(t.Context()))
	t.Cleanup(func() { _ = l.Stop(context.Background()) })
	c := apitest.Serve(t, api.Params{Jobs: s.Jobs, Mocks: l})

	_, err = c.MockCalls(t.Context(), &colonyv1.ListMockCallsRequest{Folder: dir, Mock: ""})

	apiErr := apiError(t, err)
	assert.Equal(t, "MOCKS_NOT_SERVED", apiErr.Code)
	assert.Contains(t, apiErr.Message, "could not listen at "+taken)
	assert.Equal(t, cli.ExitMachine, client.ExitCode(err), "a problem of the Mac")
	err = func() error {
		_, err := c.ClearMockCalls(t.Context(), &colonyv1.ClearMockCallsRequest{Folder: dir, Mock: ""})
		return err
	}()
	assert.Equal(t, "MOCKS_NOT_SERVED", apiError(t, err).Code)
}

func TestTheGeneratedValuesThroughTheAPI(t *testing.T) {
	t.Parallel()
	s, dir, _ := mocked(t)
	ctx := t.Context()
	kept, err := s.Generated.Read(ctx, "default")
	require.NoError(t, err)
	values := []string{kept.Workspace["DATA_KEY"].Value, kept.Envs["task_1"].Values["OTP_SEED"].Value}
	require.Len(t, values[0], 64)
	require.NotEmpty(t, values[1])
	var answers strings.Builder
	ask := func(path, body string) {
		resp := raw(t, s.Client, http.MethodPost, path, "", []byte(body))
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		answers.WriteString(string(data) + "\n")
	}

	names, err := s.Client.Generated(ctx, &colonyv1.ListGeneratedRequest{Folder: dir})
	require.NoError(t, err)
	assert.Equal(t, "task_1", names.GetEnvironment())
	assert.Equal(t, "default", names.GetWorkspace())
	assert.Equal(t, []string{"DATA_KEY"}, names.GetShared())
	assert.Equal(t, []string{"OTP_SEED"}, names.GetOwn())
	ask("/v1/generated:list", `{"folder":"`+dir+`"}`)

	_, err = s.Client.RotateGenerated(ctx, &colonyv1.RotateGeneratedRequest{Folder: dir, Workspace: "", Name: "DATA_KEY"})
	apiErr := apiError(t, err)
	assert.Equal(t, "GENERATED_SHARED", apiErr.Code)
	assert.Contains(t, apiErr.Message, "colony generated rotate --workspace default DATA_KEY")
	ask("/v1/generated:rotate", `{"folder":"`+dir+`","name":"DATA_KEY"}`)
	_, err = s.Client.RotateGenerated(ctx, &colonyv1.RotateGeneratedRequest{Folder: dir, Workspace: "", Name: "NOPE"})
	assert.Equal(t, "UNKNOWN_GENERATED", apiError(t, err).Code)
	assert.Equal(t, cli.ExitRefused, client.ExitCode(err))
	_, err = s.Client.RotateGenerated(ctx, &colonyv1.RotateGeneratedRequest{Folder: dir, Workspace: "shop", Name: "DATA_KEY"})
	assert.Equal(t, "INVALID_WORKSPACE", apiError(t, err).Code, "no repository of the Mac is in it")
	_, err = s.Client.RotateGenerated(ctx, &colonyv1.RotateGeneratedRequest{Folder: "", Workspace: "default", Name: "NOPE"})
	assert.Equal(t, "UNKNOWN_GENERATED", apiError(t, err).Code)
	_, err = s.Client.RotateGenerated(ctx, &colonyv1.RotateGeneratedRequest{Folder: t.TempDir(), Workspace: "", Name: "OTP_SEED"})
	assert.Equal(t, "ENV_NOT_FOUND", apiError(t, err).Code)

	rotated, err := s.Client.RotateGenerated(ctx, &colonyv1.RotateGeneratedRequest{Folder: dir, Workspace: "", Name: "OTP_SEED"})
	require.NoError(t, err)
	assert.Equal(t, "task_1", rotated.GetEnvironment())
	ask("/v1/generated:rotate", `{"folder":"`+dir+`","workspace":"default","name":"DATA_KEY"}`)
	_, err = s.Client.Generated(ctx, &colonyv1.ListGeneratedRequest{Folder: t.TempDir()})
	assert.Equal(t, "ENV_NOT_FOUND", apiError(t, err).Code)

	names, err = s.Client.Generated(ctx, &colonyv1.ListGeneratedRequest{Folder: dir})
	require.NoError(t, err)
	assert.Empty(t, names.GetShared(), "rotated: made again at the next need")
	assert.Empty(t, names.GetOwn())
	for _, value := range values {
		assert.NotContains(t, answers.String(), value, "a value never reaches an answer")
	}
	answer, err := s.Client.Run(ctx, client.RunOptions{Folder: dir, Command: "test"}, io.Discard)
	require.NoError(t, err)
	require.Zero(t, answer.End.GetExitCode())
	names, err = s.Client.Generated(ctx, &colonyv1.ListGeneratedRequest{Folder: dir})
	require.NoError(t, err)
	assert.Equal(t, []string{"OTP_SEED"}, names.GetOwn(), "made again")

	require.NoError(t, s.Client.RemoveEnvironment(ctx, &colonyv1.RemoveEnvironmentRequest{Name: "task_1", Discard: true}))
	all, err := generated.List(ctx, s.Generated, "default")
	require.NoError(t, err)
	assert.NotContains(t, all.Envs, "task_1", "the values of an environment removed are forgotten")
}
