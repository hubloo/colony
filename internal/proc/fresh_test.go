package proc_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/proc"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/vars"
)

// freshFixture is a supervisor whose processes say the database they reach as they start: that of
// the environment, own, or that of the run of a command with database: fresh.
func freshFixture(t *testing.T) (fixture, run.Environment) {
	t.Helper()
	f := newFixture(t, map[string]colonyfile.Process{
		"api":    {Run: `echo "db=$DB"; exec sleep 30`, Ready: `log "db="`, CPU: 1, Memory: gb},
		"worker": {Run: "exec sleep 30", Start: "never"},
	})
	f.file.Env = map[string]string{"DB": "${services.db.database}"}
	f.file.Commands = map[string]colonyfile.Command{
		"test:e2e": {Run: "true", Database: colonyfile.FreshDatabase, Processes: []string{"api"}, CPU: 1, Memory: gb},
		"broken":   {Run: "true", Database: colonyfile.FreshDatabase, Processes: []string{"worker"}, CPU: 1, Memory: gb},
		"unit":     {Run: "true", Database: colonyfile.FreshDatabase, CPU: 1, Memory: gb},
	}
	f.runner.Values = func(_ context.Context, env run.Environment, _ *colonyfile.File) (vars.Values, error) {
		if env.Fresh != "" {
			return vars.Values{"services.db.database": "fresh_" + strings.ReplaceAll(env.Fresh, ":", "_")}, nil
		}
		return vars.Values{"services.db.database": "own"}, nil
	}
	fresh := f.env
	fresh.Fresh = "test:e2e"
	return f, fresh
}

// apiDatabase is the database the last start of the process api said it reaches.
func (f fixture) apiDatabase() string {
	lines := strings.Split(strings.TrimSpace(f.logOf("api")), "\n")
	return strings.TrimPrefix(lines[len(lines)-1], "db=")
}

func TestTheProcessesOfAFreshRunRunOnItsDatabaseThenGoBack(t *testing.T) {
	t.Parallel()
	f, fresh := freshFixture(t)
	ctx := t.Context()
	require.NoError(t, f.sup.Start(ctx, f.env, f.file, "api"))
	require.Equal(t, "own", f.apiDatabase())

	back, err := f.sup.StartFresh(ctx, fresh, f.env, f.file, "test:e2e")

	require.NoError(t, err)
	assert.Equal(t, proc.Ready, f.state("api"), "ready before the run")
	assert.Equal(t, "fresh_test_e2e", f.apiDatabase(), "started again on the database of the run")
	require.Len(t, f.sup.Ps("task_1"), 1, "the same process, under its own name")

	back()
	require.Eventually(t, func() bool {
		return f.state("api") == proc.Ready && f.apiDatabase() == "own"
	}, waitFor, 10*time.Millisecond, "started again on the database of its environment")
	back()
}

func TestAProcessStartedForAFreshRunAloneIsStoppedAfterIt(t *testing.T) {
	t.Parallel()
	f, fresh := freshFixture(t)

	back, err := f.sup.StartFresh(t.Context(), fresh, f.env, f.file, "test:e2e")
	require.NoError(t, err)
	assert.Equal(t, "fresh_test_e2e", f.apiDatabase())
	back()

	assert.Equal(t, proc.Stopped, f.state("api"), "it ran for the run alone")
}

func TestOneFreshRunOfAnEnvironmentAtATimeHasItsProcesses(t *testing.T) {
	t.Parallel()
	f, fresh := freshFixture(t)
	back, err := f.sup.StartFresh(t.Context(), fresh, f.env, f.file, "test:e2e")
	require.NoError(t, err)

	given, giveUp := context.WithCancel(t.Context())
	giveUp()
	_, err = f.sup.StartFresh(given, fresh, f.env, f.file, "test:e2e")
	require.ErrorIs(t, err, context.Canceled, "it waits for the first to put them back")
	assert.Equal(t, "fresh_test_e2e", f.apiDatabase(), "the first keeps them")

	back()
	back, err = f.sup.StartFresh(t.Context(), fresh, f.env, f.file, "test:e2e")
	require.NoError(t, err, "its turn once the first put them back")
	back()
}

func TestAFreshRunWhoseProcessCannotStart(t *testing.T) {
	t.Parallel()
	f, fresh := freshFixture(t)

	_, err := f.sup.StartFresh(t.Context(), fresh, f.env, f.file, "broken")
	require.ErrorIs(t, err, proc.ErrNeverStarts)
	assert.Contains(t, err.Error(), "broken needs worker")

	back, err := f.sup.StartFresh(t.Context(), fresh, f.env, f.file, "test:e2e")
	require.NoError(t, err, "the turn given back")
	back()
}

func TestAFreshRunStartsTheDependenciesFirst(t *testing.T) {
	t.Parallel()
	f, fresh := freshFixture(t)
	f.file.Depends = map[string]colonyfile.Dependency{"web": {Processes: []string{"serve"}}}

	_, err := f.sup.StartFresh(t.Context(), fresh, f.env, f.file, "test:e2e")

	require.ErrorContains(t, err, "test:e2e: INVALID_DEPENDENCY", "an environment holding no worktree of its dependency")
	assert.Empty(t, f.sup.Ps("task_1"), "nothing of its own started")
}

func TestAFreshRunNamingNoProcessesTouchesNone(t *testing.T) {
	t.Parallel()
	f, fresh := freshFixture(t)
	require.NoError(t, f.sup.Start(t.Context(), f.env, f.file, "api"))

	for _, name := range []string{"unit", "nope"} {
		back, err := f.sup.StartFresh(t.Context(), fresh, f.env, f.file, name)
		require.NoError(t, err)
		back()
	}

	assert.Equal(t, "own", f.apiDatabase())
	assert.Equal(t, 0, f.sup.Ps("task_1")[0].Restarts)
}
