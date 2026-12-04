package proc_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/proc"
)

func parse(t *testing.T, data string) *colonyfile.File {
	t.Helper()
	f, err := colonyfile.Parse([]byte(data))
	require.NoError(t, err)
	return f
}

func TestTheProcessesACommandNeeds(t *testing.T) {
	t.Parallel()
	f := parse(t, `version: 1
processes:
  api: { run: "true", cpu: 1, memory: 1g }
  worker: { run: "true", cpu: 1, memory: 1g }
commands:
  test: { run: "true", processes: [api], cpu: 1, memory: 1g }
  test:e2e: { run: "true", processes: [worker, api], database: fresh, cpu: 1, memory: 1g }
  lint: { run: "true", cpu: 1, memory: 1g }
  check: [lint, test, smoke]
extra:
  smoke: { run: "true", processes: [worker, api], cpu: 1, memory: 1g }
`)
	assert.Equal(t, []string{"api"}, proc.Needed(f, "test"))
	assert.Equal(t, []string{"worker", "api"}, proc.Needed(f, "smoke"), "a command of extra")
	assert.Equal(t, []string{"api", "worker"}, proc.Needed(f, "check"), "those of its steps, each once")
	assert.Empty(t, proc.Needed(f, "test:e2e"), "started by its run, on its own database")
	assert.Empty(t, proc.Needed(f, "lint"))
	assert.Empty(t, proc.Needed(f, "nope"))
}

func TestTheVariablesACommandRunsWithTellWhetherItReachesItsDependencies(t *testing.T) {
	t.Parallel()
	f := parse(t, `version: 1
depends:
  api: { processes: [web] }
env:
  API_URL: ${deps.api.url}
commands:
  test:e2e: { run: "true", cpu: 1, memory: 1g }
  test: { run: "true", env: { API_URL: ~ }, cpu: 1, memory: 1g }
  lint: { run: "true", env: { API_URL: ~ }, cpu: 1, memory: 1g }
  build: { run: "curl ${deps.api.url}", env: { API_URL: ~ }, cpu: 1, memory: 1g }
  check: [lint, test:e2e]
extra:
  smoke: { run: "true", env: { API_URL: ~, HEALTH_URL: '${deps.api.url}/health' }, cpu: 1, memory: 1g }
  fast: [lint]
`)
	for name, reaches := range map[string]bool{
		"test:e2e": true, "test": false, "smoke": true, "build": true, "check": true, "fast": false, "nope": false,
	} {
		assert.Equal(t, reaches, proc.ReachesDependencies(f, name), name)
	}
	assert.False(t, proc.ReachesDependencies(parse(t, "version: 1\ncommands:\n  test: { run: 'true', cpu: 1, memory: 1g }\n"), "test"),
		"a file without dependencies")
}

func TestColonyStartStartsTheProcessesOfStartAuto(t *testing.T) {
	t.Parallel()
	f := parse(t, `version: 1
processes:
  web: { run: "true", cpu: 1, memory: 1g }
  api: { run: "true", start: auto, cpu: 1, memory: 1g }
  worker: { run: "true", start: manual, cpu: 1, memory: 1g }
  scheduler: { run: "true", start: never }
`)
	assert.Equal(t, []string{"api", "web"}, proc.AutoStarted(f))
	assert.Empty(t, proc.AutoStarted(&colonyfile.File{}))
}
