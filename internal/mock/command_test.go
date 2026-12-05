package mock_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/hubloo/colony/internal/api/apitest"
	"github.com/hubloo/colony/internal/mock"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

const servedFile = `version: 1
services:
  sms: { type: mock, routes: mocks/sms }
  push: { type: mock, routes: mocks/push }
commands:
  test: { run: 'true', cpu: 1, memory: 256m }
  check: [test]
`

// executed runs a command of colony mock with args, and gives what it printed.
func executed(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

// opened opens c, a client of a service a test serves.
func opened(c *client.Client) mock.Opener {
	return func() (*client.Client, error) { return c, nil }
}

func exitCode(t *testing.T, err error) int {
	t.Helper()
	exit, ok := errors.AsType[*cli.ExitError](err)
	require.True(t, ok, "%v", err)
	return exit.Code
}

func TestTheCommandsOfTheMocks(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{
		"colony.yaml": servedFile, "mocks/sms/messages.yaml": "- when: { method: POST, path: /v1/messages }\n  respond: { status: 201 }\n",
		"mocks/push/push.yaml": "[]\n",
	})
	e, err := s.Client.CreateEnvironment(t.Context(), &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	dir := e.GetCheckouts()[0].GetPath()
	rec, err := s.Envs.Registry.Load("task_1")
	require.NoError(t, err)
	urls, err := s.Mocks.Values(rec.Name, rec.Created, mustLoad(t, dir))
	require.NoError(t, err)
	status, _, _ := do(t, http.MethodPost, urls["services.sms.url"]+"/v1/messages?to=1", "", "")
	require.Equal(t, http.StatusCreated, status)
	status, _, _ = do(t, http.MethodGet, urls["services.sms.url"]+"/v1/nothing", "", "")
	require.Equal(t, http.StatusNotFound, status)
	opener := opened(s.Client)
	command := func() *cobra.Command { return mock.Command(opener, func() (string, error) { return dir, nil }) }

	out, err := executed(t, command(), "calls")
	require.NoError(t, err)
	assert.Regexp(t, `^push: 0 call\(s\)
sms: 2 call\(s\)
  \d\d:\d\d:\d\d  POST   /v1/messages\?to=1  201  messages\.yaml#1
  \d\d:\d\d:\d\d  GET    /v1/nothing  404  no route matches
$`, out)

	out, err = executed(t, command(), "calls", "sms", "--json")
	require.NoError(t, err)
	var listed colonyv1.ListMockCallsResponse
	require.NoError(t, protojson.Unmarshal([]byte(out), &listed))
	assert.Equal(t, []string{"sms"}, listed.GetMocks())
	require.Len(t, listed.GetCalls(), 2)
	assert.Equal(t, "to=1", listed.GetCalls()[0].GetQuery())
	assert.Contains(t, out, `"headers":`, "every field")

	_, err = executed(t, command(), "calls", "mail")
	assert.Equal(t, cli.ExitRefused, exitCode(t, err))
	require.ErrorContains(t, err, "UNKNOWN_MOCK")

	out, err = executed(t, command(), "clear", "sms")
	require.NoError(t, err)
	assert.Equal(t, "forgot the calls of sms\n", out)
	out, err = executed(t, command(), "calls")
	require.NoError(t, err)
	assert.Equal(t, "push: 0 call(s)\nsms: 0 call(s)\n", out)
	out, err = executed(t, command(), "clear")
	require.NoError(t, err)
	assert.Equal(t, "forgot the calls of push, sms\n", out)
	_, err = executed(t, command(), "clear", "mail")
	assert.Equal(t, cli.ExitRefused, exitCode(t, err))
}

func TestTheCommandsOfTheMocksWithoutAService(t *testing.T) {
	t.Parallel()
	failing := mock.Command(func() (*client.Client, error) { return nil, errors.New("no service") }, func() (string, error) { return "/w", nil })
	_, err := executed(t, failing, "calls")
	assert.Equal(t, cli.ExitMachine, exitCode(t, err))

	lost := mock.Command(func() (*client.Client, error) { return nil, nil }, func() (string, error) { return "", errors.New("gone") })
	_, err = executed(t, lost, "clear")
	assert.Equal(t, cli.ExitMachine, exitCode(t, err))
	require.ErrorContains(t, err, "read the current folder")
}
