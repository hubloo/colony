package run_test

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/vars"
)

// freshDatabases gives the runs of database: fresh a database named after their command, and
// counts the ends of those runs.
type freshDatabases struct {
	mu    sync.Mutex
	asked []string
	ended int
	// placed is how many commands held a place in the queue as each database was given.
	placed []int
	err    error
}

func (d *freshDatabases) fresh(r *run.Runner) func(context.Context, run.Environment, *colonyfile.File, string, io.Writer) (run.Environment, func(), error) {
	return func(_ context.Context, env run.Environment, _ *colonyfile.File, name string, out io.Writer) (run.Environment, func(), error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.asked = append(d.asked, name)
		d.placed = append(d.placed, len(r.Queue.Snapshot().Running))
		if d.err != nil {
			return env, nil, d.err
		}
		_, _ = io.WriteString(out, "a database of its own for "+name+"\n")
		env.Fresh = name
		return env, func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.ended++
		}, nil
	}
}

func (d *freshDatabases) state() ([]string, int, []int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string{}, d.asked...), d.ended, append([]int{}, d.placed...)
}

func TestACommandWithAFreshDatabaseRunsOnADatabaseOfItsOwn(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{
		"test:e2e": {Run: "echo db=$DB", Database: colonyfile.FreshDatabase, CPU: 1, Memory: gb},
		"broken":   {Run: "echo db=$DB; exit 3", Database: colonyfile.FreshDatabase, CPU: 1, Memory: gb},
		"lint":     {Run: "echo lint on $DB", CPU: 1, Memory: gb},
		"check":    {Steps: []colonyfile.CheckStep{{Do: "lint"}, {Do: "test:e2e"}}},
	})
	f.file.Env["DB"] = "${services.db.database}"
	f.runner.Values = func(_ context.Context, env run.Environment, _ *colonyfile.File) (vars.Values, error) {
		if env.Fresh != "" {
			return vars.Values{"services.db.database": "fresh_" + env.Fresh}, nil
		}
		return vars.Values{"services.db.database": "own"}, nil
	}
	dbs := &freshDatabases{}
	f.runner.Fresh = dbs.fresh(f.runner)

	results, out, err := f.run(t, "test:e2e")
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Zero(t, results[0].ExitCode)
	assert.Equal(t, "a database of its own for test:e2e\ndb=fresh_test:e2e\n", out, "its variables reach its own database")
	asked, ended, placed := dbs.state()
	assert.Equal(t, []string{"test:e2e"}, asked)
	assert.Equal(t, 1, ended, "given back once it ended")
	assert.Equal(t, []int{0}, placed, "made before the command asks for its place")

	_, out, err = f.run(t, "lint")
	require.NoError(t, err)
	assert.Equal(t, "lint on own\n", out, "a command of the environment's database asks for none")

	results, out, err = f.run(t, "check")
	require.NoError(t, err)
	require.Len(t, results, 2)
	assert.Contains(t, out, "lint on own\n")
	assert.Contains(t, out, "db=fresh_test:e2e\n", "a step of check gets its own database too")
	asked, ended, _ = dbs.state()
	assert.Equal(t, []string{"test:e2e", "test:e2e"}, asked)
	assert.Equal(t, 2, ended)

	results, _, err = f.run(t, "broken")
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, 3, results[0].ExitCode)
	_, ended, _ = dbs.state()
	assert.Equal(t, 3, ended, "given back after a failure too")
}

func TestACommandWhoseDatabaseCannotBeMadeDoesNotRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{
		"test:e2e": {Run: "echo ran", Database: colonyfile.FreshDatabase, CPU: 1, Memory: gb},
	})
	dbs := &freshDatabases{err: errors.New("the template cannot be copied")}
	f.runner.Fresh = dbs.fresh(f.runner)

	results, out, err := f.run(t, "test:e2e")

	require.ErrorContains(t, err, "the template cannot be copied")
	assert.Empty(t, results, "it never started")
	assert.NotContains(t, out, "ran")
	_, ended, _ := dbs.state()
	assert.Zero(t, ended)

	f.runner.Fresh = nil
	_, out, err = f.run(t, "test:e2e")
	require.NoError(t, err)
	assert.Equal(t, "ran\n", out, "a runner giving no database runs it on the environment's")
}
