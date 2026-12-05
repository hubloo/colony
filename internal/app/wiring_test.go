package app_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/app"
	"github.com/hubloo/colony/internal/config"
	"github.com/hubloo/colony/internal/git/gittest"
	"github.com/hubloo/colony/pkg/client"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

const colonyFile = `version: 1
generated:
  SESSION_KEY: { format: hex, bytes: 16 }
env:
  SESSION_KEY: ${generated.SESSION_KEY}
commands:
  test: { run: "echo testing $COLONY_ENV; echo key of ${#SESSION_KEY} characters", cpu: 1, memory: 1g }
  check: [test]
`

// origin makes a repository whose default branch holds a colony.yaml.
func origin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gittest.Exec(t, dir, "init", "--quiet", "--initial-branch", "main")
	gittest.Write(t, filepath.Join(dir, "colony.yaml"), colonyFile)
	gittest.Exec(t, dir, "add", "-A")
	gittest.Commit(t, dir, "first")
	return dir
}

func TestTheServiceRunsTheCommandsOfItsEnvironments(t *testing.T) {
	cfg := config.Config{Root: shortRoot(t)}
	start(t, cfg)
	c, err := client.New(client.Options{Root: cfg.Root})
	require.NoError(t, err)
	t.Cleanup(c.Close)
	ctx := t.Context()
	events, err := c.Events(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = events.Close() })

	require.NoError(t, c.AddRepository(ctx, &colonyv1.AddRepositoryRequest{Repository: "acme/api", Url: origin(t)}))
	e, err := c.CreateEnvironment(ctx, &colonyv1.CreateEnvironmentRequest{Repository: "acme/api", Name: "task_1"})
	require.NoError(t, err)
	var out strings.Builder
	answer, err := c.Run(ctx, client.RunOptions{Folder: e.GetCheckouts()[0].GetPath(), Command: "test"}, &out)
	require.NoError(t, err)
	require.NotNil(t, answer.End)
	assert.Zero(t, answer.End.GetExitCode())
	assert.Equal(t, "testing task_1\nkey of 32 characters\n", out.String(), "its generated value reaches it")

	q, err := c.Queue(ctx)
	require.NoError(t, err)
	assert.Positive(t, q.GetBudget().GetCpu(), "the budget of the Mac as measured")
	require.NoError(t, c.RemoveEnvironment(ctx, &colonyv1.RemoveEnvironmentRequest{Name: "task_1", Discard: false}))

	var seen []string
	for len(seen) == 0 || seen[len(seen)-1] != "removed" {
		ev, err := events.Next()
		require.NoError(t, err)
		switch {
		case ev.GetEnvironmentCreated() != nil:
			seen = append(seen, "created")
		case ev.GetRunEnded() != nil:
			seen = append(seen, "ended "+ev.GetRunEnded().GetOutcome().String())
		case ev.GetEnvironmentRemoved() != nil:
			seen = append(seen, "removed")
		}
	}
	assert.Equal(t, []string{"created", "ended RUN_OUTCOME_SUCCEEDED", "removed"}, seen)
}

func TestTheClientOfACommandStartsThisColony(t *testing.T) {
	root := shortRoot(t)
	t.Setenv("COLONY_ROOT", root)

	c, err := app.Client()

	require.NoError(t, err)
	assert.Equal(t, root, c.Paths().Root)

	t.Setenv("COLONY_ROOT", "relative")
	_, err = app.Client()
	require.Error(t, err)
}

func TestTheServiceAnswersTheMocksOnAPortOfItsOwn(t *testing.T) {
	service := start(t, config.Config{Root: shortRoot(t), MocksAddr: "127.0.0.1:0"})

	assert.Contains(t, service.logs.String(), `"message":"serving the mocks"`)
	assert.NotContains(t, service.logs.String(), `"address":"127.0.0.1:0"`, "the address bound, its port chosen")
}
