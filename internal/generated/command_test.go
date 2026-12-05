package generated_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/hubloo/colony/internal/api/apitest"
	"github.com/hubloo/colony/internal/generated"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/cli"
)

const generatingFile = `version: 1
generated:
  DATA_KEY: { format: hex, bytes: 32 }
  OTP_SEED: { format: password, length: 24, scope: env }
env:
  DATA_KEY: ${generated.DATA_KEY}
  OTP_SEED: ${generated.OTP_SEED}
commands:
  test: { run: 'true', cpu: 1, memory: 256m }
  check: [test]
`

// executed runs a command of colony generated with args, and gives what it printed, its error
// included.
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
func opened(c *client.Client) generated.Opener {
	return func() (*client.Client, error) { return c, nil }
}

func exitCode(t *testing.T, err error) int {
	t.Helper()
	exit, ok := errors.AsType[*cli.ExitError](err)
	require.True(t, ok, "%v", err)
	return exit.Code
}

func TestTheCommandsOfTheGeneratedValues(t *testing.T) {
	t.Parallel()
	s := apitest.NewService(t, map[string]string{"colony.yaml": generatingFile})
	ctx := t.Context()
	e, err := s.Client.CreateEnvironment(ctx, &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	dir := e.GetCheckouts()[0].GetPath()
	answer, err := s.Client.Run(ctx, client.RunOptions{Folder: dir, Command: "test"}, io.Discard)
	require.NoError(t, err)
	require.Zero(t, answer.End.GetExitCode())
	kept, err := s.Generated.Read(ctx, "default")
	require.NoError(t, err)
	values := []string{kept.Workspace["DATA_KEY"].Value, kept.Envs["task_1"].Values["OTP_SEED"].Value}
	opener := opened(s.Client)
	command := func() *cobra.Command { return generated.Command(opener, func() (string, error) { return dir, nil }) }
	var printed strings.Builder
	run := func(args ...string) (string, error) {
		out, err := executed(t, command(), args...)
		printed.WriteString(out)
		if err != nil {
			printed.WriteString(err.Error())
		}
		return out, err
	}

	out, err := run("ls")
	require.NoError(t, err)
	assert.Equal(t, "default: DATA_KEY\ntask_1 alone: OTP_SEED\n", out)
	out, err = run("ls", "--json")
	require.NoError(t, err)
	var listed colonyv1.ListGeneratedResponse
	require.NoError(t, protojson.Unmarshal([]byte(out), &listed))
	assert.Equal(t, []string{"OTP_SEED"}, listed.GetOwn())

	_, err = run("rotate", "DATA_KEY")
	assert.Equal(t, cli.ExitRefused, exitCode(t, err))
	require.ErrorContains(t, err, "colony generated rotate --workspace default DATA_KEY")
	out, err = run("rotate", "OTP_SEED")
	require.NoError(t, err)
	assert.Equal(t, "OTP_SEED made again at its next need, for task_1 alone\n", out)
	_, err = run("rotate", "OTP_SEED")
	assert.Equal(t, cli.ExitRefused, exitCode(t, err))
	require.ErrorContains(t, err, "UNKNOWN_GENERATED")

	anywhere := generated.Command(opener, func() (string, error) { return "", errors.New("no folder") })
	out, err = executed(t, anywhere, "rotate", "--workspace", "default", "DATA_KEY")
	printed.WriteString(out)
	require.NoError(t, err, "a value of a workspace needs no environment")
	assert.Equal(t, "DATA_KEY made again at its next need, for every environment of default; "+
		"the databases seeded with the old one keep it until they are made again (colony db reset)\n", out)
	out, err = run("ls")
	require.NoError(t, err)
	assert.Equal(t, "default: none\ntask_1 alone: none\n", out)

	for _, value := range values {
		require.NotEmpty(t, value)
		assert.NotContains(t, printed.String(), value, "a value is never printed")
	}
}

func TestTheCommandsOfTheGeneratedValuesWithoutAService(t *testing.T) {
	t.Parallel()
	failing := generated.Command(func() (*client.Client, error) { return nil, errors.New("no service") }, func() (string, error) { return "/w", nil })
	_, err := executed(t, failing, "ls")
	assert.Equal(t, cli.ExitMachine, exitCode(t, err))

	s := apitest.NewService(t, map[string]string{"colony.yaml": generatingFile})
	lost := generated.Command(opened(s.Client), func() (string, error) { return "", errors.New("gone") })
	for _, args := range [][]string{{"ls"}, {"rotate", "OTP_SEED"}} {
		_, err = executed(t, lost, args...)
		assert.Equal(t, cli.ExitMachine, exitCode(t, err))
		require.ErrorContains(t, err, "read the current folder")
	}
}
