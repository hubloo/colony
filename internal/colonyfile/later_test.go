package colonyfile_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
)

// check runs Check on a file and returns its problems as text.
func check(t *testing.T, data string) []string {
	t.Helper()
	_, problems, err := colonyfile.Check([]byte(data))
	require.NoError(t, err)
	lines := []string{}
	for _, p := range problems {
		lines = append(lines, p.String())
	}
	return lines
}

func TestCheckFindsNoProblemInAFileOfToday(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "go.yaml"))
	require.NoError(t, err)

	f, problems, err := colonyfile.Check(data)

	require.NoError(t, err)
	assert.Empty(t, problems)
	assert.Equal(t, []string{"PAYMENTS_TEST_KEY"}, f.Pass)
}

func TestCheckRefusesTheKeysOfALaterVersionWithTheirLine(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "mobile.yaml"))
	require.NoError(t, err)

	assert.Equal(t, []string{
		"[47:3] app.bundle: NOT_YET_SUPPORTED: comes with a later version of Colony",
	}, check(t, string(data)), "metro, the app, its devices, the cache of metro, its dependencies and its processes run today")
}

func TestCheckRefusesEveryKeyOfALaterVersion(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "backend.yaml"))
	require.NoError(t, err)

	_, problems, err := colonyfile.Check(data)

	require.NoError(t, err)
	var paths []string
	for _, p := range problems {
		assert.Contains(t, p.Message, colonyfile.NotYetSupported, p.Path)
		assert.Positive(t, p.Line, p.Path)
		paths = append(paths, p.Path)
	}
	assert.Equal(t, []string{"builds"}, paths,
		"neither the services, the database, the mock sms, generated, the processes nor cleanup.on_stop: they run now")
}

const gate = "commands: { check: [lint], lint: { run: x, cpu: 1, memory: 1g } }\n"

func TestCheckRunsTheMocksAndTheGeneratedValues(t *testing.T) {
	t.Parallel()
	got := check(t, `version: 1
services:
  sms: { type: mock, routes: mocks/sms }
generated:
  SESSION_SECRET: { format: base64, bytes: 32 }
  WEBHOOK_SECRET: { format: hex, bytes: 32, scope: env }
env:
  SMS_API_URL: ${services.sms.url}
  SESSION_SECRET: ${generated.SESSION_SECRET}
`+gate)

	assert.Empty(t, got)
}

func TestCheckRunsTheServicesAndTheDatabase(t *testing.T) {
	t.Parallel()
	got := check(t, `version: 1
services:
  sms: { type: mock, routes: mocks/sms }
  db: { type: postgres, image: postgres:18.1-alpine, memory: 1g }
  cache: { type: redis, image: redis:7.4-alpine, memory: 256m }
  search: { type: container, image: getmeili/meilisearch:v1.20.0, port: 7700, isolation: shared, memory: 1g }
database:
  service: db
  migrate: { sql: [db/migrations/*.sql] }
  seed: { default: { sql: [db/seed/*.sql] } }
env: { DATABASE_URL: "${services.db.url}" }
extra:
  e2e: { run: pnpm exec e2e, cpu: 1, memory: 1g, database: fresh }
`+gate)

	assert.Empty(t, got, "the containers, the database and a database of its own run")
}

func TestCheckRefusesAContainerIsolatedPerEnvironment(t *testing.T) {
	t.Parallel()
	got := check(t, `version: 1
services:
  db: { type: postgres, image: postgres:18.1-alpine }
  search: { type: container, image: getmeili/meilisearch:v1.20.0, port: 7700, isolation: per-env, memory: 1g }
`+gate)

	assert.Equal(t, []string{
		"[4:3] services.search: NOT_YET_SUPPORTED: a container isolated per environment (isolation: per-env) comes with a later version of Colony; isolation: shared runs now",
		"services.db.memory: is required (256m, 1g)",
	}, got, "it would run shared; a container shared runs, checked as any key")
}

func TestCheckTellsAServiceOfAnUnknownType(t *testing.T) {
	t.Parallel()
	got := check(t, "version: 1\nservices:\n  sms: { type: mok, routes: mocks/sms }\n"+gate)

	assert.Equal(t, []string{
		`services.sms.type: unknown type "mok"; Colony knows amqp, container, mock, nats, postgres, redis, s3, smtp`,
		"services.sms.routes: only a mock has routes",
		`services.sms.image: is required`,
		"services.sms.memory: is required (256m, 1g)",
	}, got, "the types Colony knows, rather than a later version")
}

func TestCheckRefusesTheServicesOfALaterVersionAMergeBrings(t *testing.T) {
	t.Parallel()
	got := check(t, `version: 1
services:
  sms: { type: mock, routes: mocks/sms }
  <<: { search: { type: container, image: getmeili/meilisearch:v1.20.0, port: 7700, isolation: per-env, memory: 1g } }
`+gate)

	assert.Contains(t, got,
		"services.search: NOT_YET_SUPPORTED: a container isolated per environment (isolation: per-env) comes with a later version of Colony; isolation: shared runs now")
}

func TestCheckLeavesOutWhatValidateFindsInAKeyItRefuses(t *testing.T) {
	t.Parallel()
	got := check(t, `version: 1
commands:
  check: [lint, test]
  lint: { run: pnpm lint, cpu: 1, memory: 1g, builds: [api] }
extra:
  e2e: { run: pnpm e2e, cpu: 1, memory: 1g, database: fresh }
builds:
  server: { run: make }
`)

	assert.Equal(t, []string{
		"[4:47] commands.lint.builds: NOT_YET_SUPPORTED: comes with a later version of Colony",
		"[7:1] builds: NOT_YET_SUPPORTED: comes with a later version of Colony",
		`commands.check[1]: "test" is not a command, a build or the app bundle of the file`,
		"extra.e2e.database: the file has no database",
	}, got, "no such build, nor the problems of the build: the key is refused already")
}

func TestCheckFindsTheKeysOfALaterVersionThroughAnAnchor(t *testing.T) {
	t.Parallel()
	got := check(t, `version: 1
commands:
  check: [lint]
  lint: &lint
    run: pnpm lint
    cpu: 1
    memory: 1g
    builds: [server]
extra:
  lint-again: *lint
`)

	assert.Equal(t, []string{
		"[8:5] commands.lint.builds: NOT_YET_SUPPORTED: comes with a later version of Colony",
		"extra.lint-again.builds[0]: no such build (a target of builds, app-ios, app-android, bundle-ios, bundle-android)",
	}, got, "a key reached through an alias is refused where its anchor writes it")
}

func TestCheckTakesTheCacheOfMetro(t *testing.T) {
	t.Parallel()
	const commands = "commands: { check: [lint], lint: { run: x, cpu: 1, memory: 1g } }\n"

	assert.Empty(t, check(t, "version: 1\ncaches:\n  - go\n  - metro\n"+commands))
	assert.Empty(t, check(t, "version: 1\ncaches: &caches [go, metro]\n"+commands), "through its anchor")
}

func TestCheckTakesTheDevicesOfAnApp(t *testing.T) {
	t.Parallel()
	got := check(t, `version: 1
ports: [metro]
metro: { framework: expo, cpu: 1, memory: 1g }
app:
  id: { ios: com.example.app, android: com.example.app }
  scheme: example
  ios: { build: make ios, key: git rev-parse HEAD:ios, output: build/App.app, cpu: 4, memory: 4g }
  android: { build: make android, key: git rev-parse HEAD:android, output: build/app.apk, cpu: 4, memory: 4g }
devices:
  iphone: { platform: ios, model: iPhone 17, runtime: iOS 26.1, default: true }
  pixel: { platform: android, image: 'system-images;android-36;google_apis;arm64-v8a', permissions: [camera] }
commands:
  test:e2e: { run: maestro test "$@", devices: [iphone, pixel], args: required, cpu: 2, memory: 2g }
  lint: { run: x, cpu: 1, memory: 1g }
  check: [lint]
extra:
  smoke: { run: maestro test smoke.yaml, devices: [pixel], cpu: 1, memory: 1g }
`)

	assert.Empty(t, got)
}

func TestCheckTakesALaterKeyEvenEmpty(t *testing.T) {
	t.Parallel()
	got := check(t, "version: 1\n"+gate+"builds:\n")

	assert.Equal(t, []string{"[3:1] builds: NOT_YET_SUPPORTED: comes with a later version of Colony"}, got)
}

func TestCheckReadsAnEmptyFile(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"version: must be 1", "commands.check: is required: the gate before a push"}, check(t, ""))
}

func TestCheckRefusesAFileThatDoesNotRead(t *testing.T) {
	t.Parallel()
	for data, want := range map[string]string{
		"version: 1\ncommands: [a\n":                        "[2:11] sequence end token ']' not found",
		"version: 1\nsecrets: { TOKEN: x }\n":               `[2:1] unknown field "secrets"`,
		"version: 1\ncommands:\n  lint: !!map { run: x }\n": "[3:9] !!map: a colony.yaml takes no tag",
	} {
		_, _, err := colonyfile.Check([]byte(data))
		require.ErrorIs(t, err, colonyfile.ErrInvalidFile, data)
		assert.Contains(t, err.Error(), want, data)
	}
}

func TestCheckTakesTheProcessesAndTheDependencies(t *testing.T) {
	t.Parallel()
	const file = `version: 1
ports: [http]
depends:
  api: { processes: [web] }
env:
  API_URL: ${deps.api.url}
processes:
  web: { run: pnpm start, port: http, ready: /health, cpu: 1, memory: 600m }
  worker: { run: pnpm worker, ready: 'log "ready"', start: manual, cpu: 1, memory: 600m }
commands:
  test:e2e: { run: pnpm e2e, processes: [web, worker], cpu: 2, memory: 2g }
  check: [smoke]
extra:
  smoke: { run: pnpm smoke, processes: [web], cpu: 1, memory: 1g }
cleanup:
  on_stop: [pnpm clean:cache]
`
	assert.Empty(t, check(t, file))
	assert.Equal(t, []string{
		"commands.test:e2e.processes[0]: no such process",
		"depends.api.processes: name the processes of the dependency to run",
	}, check(t, strings.NewReplacer("processes: [web, worker]", "processes: [nope, worker]", "{ processes: [web] }", "{ processes: [] }").Replace(file)),
		"their problems are those of a key this version runs")
}
