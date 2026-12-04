package database_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/database"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// asked is a request the client was given.
type asked struct{ dir, action, arg string }

// fakeClient answers every request with out, or err, and records them.
type fakeClient struct {
	asks []asked
	out  string
	err  error
}

func (c *fakeClient) Database(_ context.Context, dir, action, arg string) (string, error) {
	c.asks = append(c.asks, asked{dir, action, arg})
	return c.out, c.err
}

func run(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func here() (string, error) { return "/root/repos/acme/api/envs/task_1/src", nil }

func connected(c *fakeClient) database.Connect {
	return func(context.Context) (database.Client, error) { return c, nil }
}

func TestDBAsksTheServiceForTheDatabaseOfItsFolder(t *testing.T) {
	t.Parallel()
	c := &fakeClient{out: "count\n-----\n3\n(1 row)\n"}
	out, err := run(t, database.Command(here, connected(c)), "sql", "select count(*) from parcels")
	require.NoError(t, err)
	assert.Equal(t, "count\n-----\n3\n(1 row)\n", out)
	_, err = run(t, database.Command(here, connected(c)), "sql", "select", "count(*)", "from", "parcels")
	require.NoError(t, err, "the words of a statement given unquoted")

	for _, args := range [][]string{{"migrate"}, {"reset"}, {"reset", "heavy"}, {"snapshot", "before"}, {"restore", "before"}} {
		_, err := run(t, database.Command(here, connected(c)), args...)
		require.NoError(t, err, args)
	}
	dir, _ := here()
	assert.Equal(t, []asked{
		{dir, "sql", "select count(*) from parcels"},
		{dir, "sql", "select count(*) from parcels"},
		{dir, "migrate", ""},
		{dir, "reset", ""},
		{dir, "reset", "heavy"},
		{dir, "snapshot", "before"},
		{dir, "restore", "before"},
	}, c.asks)

	for _, args := range [][]string{{"sql"}, {"migrate", "x"}, {"snapshot"}, {"reset", "a", "b"}, {"nope"}} {
		_, err := run(t, database.Command(here, connected(c)), args...)
		require.Error(t, err, args)
	}
	assert.Len(t, c.asks, 7, "nothing asked of a command refused")
	out, err = run(t, database.Command(here, connected(c)))
	require.NoError(t, err)
	assert.Contains(t, out, "snapshot", "db alone lists its actions")
}

func TestDBSaysHowTheServiceEnded(t *testing.T) {
	t.Parallel()
	refused := &cli.ExitError{Code: cli.ExitFailed, Err: errors.New("STATEMENT_FAILED: cannot execute DELETE in a read-only transaction")}
	_, err := run(t, database.Command(here, connected(&fakeClient{err: refused})), "sql", "delete from parcels")
	require.ErrorContains(t, err, "read-only transaction")
	assert.Equal(t, cli.ExitFailed, cli.Code(err))

	gone := &cli.ExitError{Code: cli.ExitMachine, Err: errors.New("SERVICE_NOT_RUNNING")}
	_, err = run(t, database.Command(here, func(context.Context) (database.Client, error) { return nil, gone }), "migrate")
	assert.Equal(t, cli.ExitMachine, cli.Code(err))

	lost := func() (string, error) { return "", errors.New("getwd: gone") }
	_, err = run(t, database.Command(lost, connected(&fakeClient{})), "migrate")
	require.ErrorContains(t, err, "current folder")
	assert.Equal(t, cli.ExitMachine, cli.Code(err))
}

func TestDataPrintsTheCatalog(t *testing.T) {
	t.Parallel()
	c := &fakeClient{out: `[{"kind":"account","name":"reader","data":{"email":"reader@example.test","password":"reader-pass","about":"two books"}},{"kind":"account","name":"guest","data":{"email":"guest@example.test"}},{"kind":"book","name":"b3","data":{"id":1042}}]`}
	out, err := run(t, database.DataCommand(here, connected(c)), "accounts")
	require.NoError(t, err)
	assert.Contains(t, out, "reader     reader@example.test          reader-pass        two books\n")
	assert.Contains(t, out, "guest      guest@example.test           -                  -\n")
	assert.Contains(t, out, `book       b3             {"id":1042}`)
	assert.Equal(t, "accounts", c.asks[0].arg, "a kind as it is written: the service reads it in the plural too")
	assert.Equal(t, "data", c.asks[0].action)

	out, err = run(t, database.DataCommand(here, connected(c)), "--json")
	require.NoError(t, err)
	assert.Equal(t, c.out, out, "as the service gave it")
	assert.Empty(t, c.asks[1].arg, "every kind")

	out, err = run(t, database.DataCommand(here, connected(&fakeClient{out: "[]"})))
	require.NoError(t, err)
	assert.Contains(t, out, "the catalog is empty")
	_, err = run(t, database.DataCommand(here, connected(&fakeClient{out: "nope"})))
	require.ErrorContains(t, err, "catalog")
	_, err = run(t, database.DataCommand(here, connected(&fakeClient{err: errors.New("NO_DATABASE")})))
	require.ErrorContains(t, err, "NO_DATABASE")
}

func TestTheHelpOfSQLSaysItsBounds(t *testing.T) {
	t.Parallel()
	out, err := run(t, database.Command(here, connected(&fakeClient{})), "sql", "--help")
	require.NoError(t, err)
	assert.Contains(t, out, "at most 500 rows and 1 MiB")
	assert.Contains(t, out, "stopped after 60 seconds")
}
