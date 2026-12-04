package colonyfile_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
)

func load(t *testing.T, name string) *colonyfile.File {
	t.Helper()
	f, err := colonyfile.Load(filepath.Join("testdata", name))
	require.NoError(t, err)
	return f
}

func TestValidFilesHaveNoProblem(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"backend.yaml", "mobile.yaml", "go.yaml"} {
		assert.Empty(t, colonyfile.Validate(load(t, name)), name)
	}
}

func TestParseRefusesUnknownKeysWithTheirLine(t *testing.T) {
	t.Parallel()
	_, err := colonyfile.Parse([]byte("version: 1\ncommands:\n  test:\n    run: x\n    bogus: 1\n"))
	require.ErrorIs(t, err, colonyfile.ErrInvalidFile)
	assert.Contains(t, err.Error(), `[5:5] unknown field "bogus"`)
}

func TestParseRefusesATagWithItsLine(t *testing.T) {
	t.Parallel()
	_, err := colonyfile.Parse([]byte("version: 1\ncommands:\n  lint: !!map { run: x }\n"))
	require.ErrorIs(t, err, colonyfile.ErrInvalidFile)
	assert.Contains(t, err.Error(), "[3:9] !!map: a colony.yaml takes no tag")
}

func TestParseRefusesASecondDocumentWithItsLine(t *testing.T) {
	t.Parallel()
	for doc, want := range map[string]string{
		"version: 1\n---\nversion: 2\n": "[2:1] a colony.yaml is one YAML document",
		"version: 1\n---\n":             "[2:1] a colony.yaml is one YAML document",
		"version: 1\n...\nversion: 2\n": "[3:8] a colony.yaml is one YAML document",
	} {
		_, err := colonyfile.Parse([]byte(doc))
		require.ErrorIs(t, err, colonyfile.ErrInvalidFile, doc)
		assert.Contains(t, err.Error(), want, doc)
	}
}

func TestParseRefusesTheSectionsColonyHasNot(t *testing.T) {
	t.Parallel()
	for doc, want := range map[string]string{
		"version: 1\ncommits:\n  lint: pnpm commitlint\n": `[2:1] unknown field "commits"`,
		"version: 1\nsecrets: [TOKEN]\n":                  `[2:1] unknown field "secrets"`,
	} {
		_, err := colonyfile.Parse([]byte(doc))
		require.ErrorIs(t, err, colonyfile.ErrInvalidFile, doc)
		assert.Contains(t, err.Error(), want, doc)
	}
}

func TestParseReadsAnEmptyFile(t *testing.T) {
	t.Parallel()
	f, err := colonyfile.Parse(nil)
	require.NoError(t, err)
	assert.Equal(t, &colonyfile.File{}, f)
}

func TestParseRefusesBadUnits(t *testing.T) {
	t.Parallel()
	for _, doc := range []string{
		"version: 1\nservices:\n  db: { memory: 1t }\n",
		"version: 1\nservices:\n  db: { memory: [1] }\n",
		"version: 1\ncommands:\n  test: { timeout: soon }\n",
		"version: 1\ncommands:\n  test: { timeout: [1] }\n",
		"version: 1\ncommands:\n  test: { run: [1, 2], cpu: x }\n",
		"version: 1\ndatabase:\n  migrate: [1]\n",
	} {
		_, err := colonyfile.Parse([]byte(doc))
		assert.ErrorIs(t, err, colonyfile.ErrInvalidFile, doc)
	}
}

func TestLoadReportsAMissingFile(t *testing.T) {
	t.Parallel()
	_, err := colonyfile.Load(filepath.Join(t.TempDir(), colonyfile.FileName))
	require.Error(t, err)
}

func TestMemory(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"600m": "600m", "1g": "1g", "1.5g": "1.5g", "2G": "2g", "64.6929g": "64.7g"} {
		m, err := colonyfile.ParseMemory(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, m.String(), in)
	}
	m, err := colonyfile.ParseMemory("1.5g")
	require.NoError(t, err)
	assert.Equal(t, colonyfile.Memory(1536<<20), m)
	marshalled, err := m.MarshalYAML()
	require.NoError(t, err)
	assert.Equal(t, "1.5g", marshalled)
	_, err = colonyfile.ParseMemory("lots")
	require.Error(t, err)
}

func TestCommandForms(t *testing.T) {
	t.Parallel()
	f, err := colonyfile.Parse([]byte("version: 1\ncommands:\n  lint: pnpm lint\n  check: [lint]\n  test: { run: x, cpu: 0.5, memory: 600m, timeout: 90s }\n"))
	require.NoError(t, err)
	assert.Equal(t, "pnpm lint", f.Commands["lint"].Run)
	assert.Equal(t, []colonyfile.CheckStep{{Do: "lint"}}, f.Commands["check"].Steps)
	assert.InDelta(t, 0.5, f.Commands["test"].CPU, 0.001)
	assert.Equal(t, colonyfile.Memory(600<<20), f.Commands["test"].Memory)
}

func ptr(s string) *string { return &s }

func TestACommandTakesVariablesOffTheFile(t *testing.T) {
	t.Parallel()
	f, err := colonyfile.Parse([]byte("version: 1\nenv:\n  API_URL: http://localhost\n  MODE: dev\n" +
		"commands:\n  test:\n    run: x\n    env: { API_URL: ~, MODE: test, CI: 'true' }\n  lint: y\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]*string{"API_URL": nil, "MODE": ptr("test"), "CI": ptr("true")}, f.Commands["test"].Env)
	assert.Equal(t, map[string]string{"MODE": "test", "CI": "true"}, f.EnvOf(f.Commands["test"]))
	assert.Equal(t, map[string]string{"API_URL": "http://localhost", "MODE": "dev"}, f.EnvOf(f.Commands["lint"]))
	assert.Equal(t, map[string]string{"API_URL": "http://localhost", "MODE": "dev"}, f.Env, "the file keeps its variables")
}

func TestRunsAlike(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(f *colonyfile.File)
		alike  map[string]bool
	}{
		"nothing": {func(*colonyfile.File) {}, map[string]bool{"test": true, "lint": true, "server": true, "prettier": true}},
		"another command": {func(f *colonyfile.File) {
			c := f.Commands["lint"]
			c.Run = "pnpm eslint --fix ."
			f.Commands["lint"] = c
		}, map[string]bool{"test": true, "lint": false, "server": true}},
		"its own variables": {func(f *colonyfile.File) {
			c := f.Commands["test"]
			c.Env = map[string]*string{"PORT": nil}
			f.Commands["test"] = c
		}, map[string]bool{"test": false, "lint": true}},
		"the variables of the file": {func(f *colonyfile.File) {
			f.Env["EXPO_PUBLIC_API_URL"] = "http://localhost"
		}, map[string]bool{"test": false, "lint": false, "prettier": false}},
		"the variables of the caller": {func(f *colonyfile.File) {
			f.Pass = append(f.Pass, "SEARCH_ADMIN_KEY")
		}, map[string]bool{"test": false, "lint": false}},
		"the variables a command takes from its caller": {func(f *colonyfile.File) {
			c := f.Commands["test"]
			c.Pass = []string{"SEARCH_ADMIN_KEY"}
			f.Commands["test"] = c
		}, map[string]bool{"test": false, "lint": true}},
		"a toolchain": {func(f *colonyfile.File) {
			f.Toolchain["node"] = "24.12.0"
		}, map[string]bool{"test": false, "server": false}},
		"the process it starts": {func(f *colonyfile.File) {
			p := f.Processes["api"]
			p.Run = "pnpm start"
			f.Processes["api"] = p
		}, map[string]bool{"test:e2e": false, "test": true}},
		"a target": {func(f *colonyfile.File) {
			b := f.Builds["server"]
			b.Inputs = append(b.Inputs, "**/*.sql")
			f.Builds["server"] = b
		}, map[string]bool{"server": false, "test": true}},
		"the list of check": {func(f *colonyfile.File) {
			c := f.Commands["check"]
			c.Steps = c.Steps[1:]
			f.Commands["check"] = c
		}, map[string]bool{"test": true, "lint": true}},
	} {
		base, head := load(t, "backend.yaml"), load(t, "backend.yaml")
		c.change(head)
		for step, alike := range c.alike {
			assert.Equal(t, alike, colonyfile.RunsAlike(base, head, step), "%s: %s", name, step)
		}
	}
}

func TestSQLStepTellsAnEmptyListFromNone(t *testing.T) {
	t.Parallel()
	f := load(t, "backend.yaml")
	assert.True(t, f.Database.Seed["empty"].HasSQL)
	assert.Empty(t, f.Database.Seed["empty"].SQL)
	assert.False(t, f.Database.Seed["default"].HasSQL)
}

// problems validates the file after change and returns its problems as text.
func problems(t *testing.T, name string, change func(f *colonyfile.File)) string {
	t.Helper()
	f := load(t, name)
	change(f)
	var lines []string
	for _, p := range colonyfile.Validate(f) {
		lines = append(lines, p.String())
	}
	return strings.Join(lines, "\n")
}

func TestValidateBackend(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		change func(f *colonyfile.File)
		want   string
	}{
		"version":             {func(f *colonyfile.File) { f.Version = 2 }, "version: must be 1"},
		"floating node":       {func(f *colonyfile.File) { f.Toolchain["node"] = "24" }, `toolchain.node: "24" is not an exact version`},
		"unknown toolchain":   {func(f *colonyfile.File) { f.Toolchain["cobol"] = "1.0.0" }, "toolchain.cobol: unknown toolchain"},
		"floating xcode":      {func(f *colonyfile.File) { f.Toolchain["xcode"] = "latest" }, "toolchain.xcode"},
		"install without run": {func(f *colonyfile.File) { f.Install.Run = " " }, "install.run: is required"},
		"clone without when":  {func(f *colonyfile.File) { f.Install.When = nil }, "install.when: is required with clone"},
		"clone outside":       {func(f *colonyfile.File) { f.Install.Clone = []string{"../x"} }, "install.clone[0]"},
		"unknown cache":       {func(f *colonyfile.File) { f.Caches = []string{"bazel"} }, `caches[0]: unknown cache "bazel"`},
		"service name": {func(f *colonyfile.File) {
			f.Services["Db"] = f.Services["db"]
		}, "services.Db: name must be"},
		"service type": {func(f *colonyfile.File) {
			s := f.Services["db"]
			s.Type = "mysql"
			f.Services["db"] = s
		}, `services.db.type: unknown type "mysql"`},
		"latest image": {func(f *colonyfile.File) {
			s := f.Services["db"]
			s.Image = "postgres:latest"
			f.Services["db"] = s
		}, `services.db.image: tag "latest"`},
		"floating image": {func(f *colonyfile.File) {
			s := f.Services["db"]
			s.Image = "postgres:18"
			f.Services["db"] = s
		}, `tag "18" is not an exact version`},
		"untagged image": {func(f *colonyfile.File) {
			s := f.Services["db"]
			s.Image = "ghcr.io/acme/postgres"
			f.Services["db"] = s
		}, "has no tag"},
		"no image": {func(f *colonyfile.File) {
			s := f.Services["db"]
			s.Image = ""
			f.Services["db"] = s
		}, "services.db.image: is required"},
		"digest image": {func(f *colonyfile.File) {
			s := f.Services["db"]
			s.Image = "postgres@sha256:abc"
			s.Memory = 0
			f.Services["db"] = s
		}, "services.db.memory: is required"},
		"extensions elsewhere": {func(f *colonyfile.File) {
			s := f.Services["cache"]
			s.Extensions = []string{"x"}
			f.Services["cache"] = s
		}, "services.cache.extensions"},
		"container without port": {func(f *colonyfile.File) {
			s := f.Services["search"]
			s.Port, s.Isolation = 0, "everyone"
			f.Services["search"] = s
		}, "services.search.port: is required for a container\nservices.search.isolation: must be shared or per-env"},
		"mock without routes": {func(f *colonyfile.File) {
			f.Services["sms"] = colonyfile.Service{Type: "mock"}
		}, "services.sms.routes: is required"},
		"mock routes outside": {func(f *colonyfile.File) {
			f.Services["sms"] = colonyfile.Service{Type: "mock", Routes: "../mocks"}
		}, "services.sms.routes: must be a folder of the repository"},
		"mock routes absolute": {func(f *colonyfile.File) {
			f.Services["sms"] = colonyfile.Service{Type: "mock", Routes: "/etc"}
		}, "services.sms.routes: must be a folder of the repository"},
		"mock with an image": {func(f *colonyfile.File) {
			f.Services["sms"] = colonyfile.Service{Type: "mock", Routes: "mocks/sms", Image: "x:1", Memory: 1}
		}, "services.sms: a mock has routes only"},
		"routes of a container": {func(f *colonyfile.File) {
			s := f.Services["cache"]
			s.Routes = "mocks/x"
			f.Services["cache"] = s
		}, "services.cache.routes: only a mock has routes"},
		"field a mock lacks": {func(f *colonyfile.File) {
			f.Env["SMS_HOST"] = "${services.sms.host}"
		}, "a mock gives url"},
		"a value generated in a line": {func(f *colonyfile.File) {
			c := f.Commands["test"]
			c.Run = "curl -H ${generated.SESSION_SECRET} x"
			f.Commands["test"] = c
		}, "a value generated reaches a command through env, never its line"},
		"a value generated too large": {func(f *colonyfile.File) {
			f.Generated["SESSION_SECRET"] = colonyfile.Generated{Format: "base64", Bytes: 1 << 20}
		}, "generated.SESSION_SECRET.bytes: from 16 to 1024"},
		"isolation of a typed service": {func(f *colonyfile.File) {
			s := f.Services["cache"]
			s.Isolation = "shared"
			f.Services["cache"] = s
		}, "port, isolation, env and args are for a container only"},
		"old mailpit": {func(f *colonyfile.File) {
			s := f.Services["mail"]
			s.Image = "axllent/mailpit:v1.27.1"
			f.Services["mail"] = s
		}, "services.mail.image: Mailpit records the SMTP login"},
		"odd mailpit tag": {func(f *colonyfile.File) {
			s := f.Services["mail"]
			s.Image = "axllent/mailpit:vx.y"
			f.Services["mail"] = s
		}, "services.mail.image: Mailpit records"},
		"short mailpit tag": {func(f *colonyfile.File) {
			s := f.Services["mail"]
			s.Image = "axllent/mailpit:v2"
			f.Services["mail"] = s
		}, "services.mail.image"},
		"container env name": {func(f *colonyfile.File) {
			s := f.Services["search"]
			s.Env = map[string]string{"lower": "x"}
			f.Services["search"] = s
		}, "services.search.env.lower: name must be"},
		"generated name": {func(f *colonyfile.File) {
			f.Generated["lower"] = colonyfile.Generated{Format: "uuid"}
		}, "generated.lower: name must be"},
		"generated format": {func(f *colonyfile.File) {
			f.Generated["X"] = colonyfile.Generated{Format: "rot13"}
		}, `generated.X.format: unknown format "rot13"`},
		"generated bytes": {func(f *colonyfile.File) {
			f.Generated["X"] = colonyfile.Generated{Format: "hex", Bytes: 8}
		}, "generated.X.bytes: from 16 to 1024"},
		"generated length": {func(f *colonyfile.File) {
			f.Generated["X"] = colonyfile.Generated{Format: "password", Length: 4}
		}, "generated.X.length: from 16 to 256"},
		"generated scope": {func(f *colonyfile.File) {
			f.Generated["X"] = colonyfile.Generated{Format: "uuid", Scope: "galaxy"}
		}, "generated.X.scope"},
		"too many ports": {func(f *colonyfile.File) {
			f.Ports = []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"}
		}, "ports: at most 10"},
		"port twice": {func(f *colonyfile.File) { f.Ports = []string{"http", "http"} }, `ports[1]: "http" is declared twice`},
		"port name":  {func(f *colonyfile.File) { f.Ports = append(f.Ports, "HTTP") }, "ports[1]: name must be"},
		"env name":   {func(f *colonyfile.File) { f.Env["lower"] = "x" }, "env.lower: name must be"},
		"unknown service": {func(f *colonyfile.File) {
			f.Env["X"] = "${services.nope.url}"
		}, "env.X: ${services.nope.url}: no such service"},
		"service field": {func(f *colonyfile.File) {
			f.Env["X"] = "${services.cache.vhost}"
		}, "a redis gives url, host, port, database, prefix"},
		"service ref shape": {func(f *colonyfile.File) { f.Env["X"] = "${services.db}" }, "write services.<name>.<field>"},
		"unknown port":      {func(f *colonyfile.File) { f.Env["X"] = "${ports.metro}" }, "no such port"},
		"unknown dep":       {func(f *colonyfile.File) { f.Env["X"] = "${deps.other.url}" }, "no such dependency"},
		"dep shape":         {func(f *colonyfile.File) { f.Env["X"] = "${deps.other}" }, "write deps.<repository>.url"},
		"generated ref":     {func(f *colonyfile.File) { f.Env["X"] = "${generated.NOPE}" }, "not declared in generated"},
		"no secrets": {func(f *colonyfile.File) {
			f.Env["X"] = "${secrets.TOKEN}"
		}, "env.X: ${secrets.TOKEN}: Colony keeps no secrets: name the variable in pass"},
		"output in a command": {func(f *colonyfile.File) {
			c := f.Commands["build"]
			c.Run = "pnpm build --out ${output}"
			f.Commands["build"] = c
		}, "commands.build.run: ${output}: only in the line of a build"},
		"output in a process": {func(f *colonyfile.File) {
			p := f.Processes["api"]
			p.Run = "${output}/server"
			f.Processes["api"] = p
		}, "processes.api.run: ${output}: only in the line of a build"},
		"output in env": {func(f *colonyfile.File) { f.Env["X"] = "${output}" }, "env.X: ${output}: only in the line of a build"},
		"env ref":       {func(f *colonyfile.File) { f.Env["X"] = "${env.home}" }, "env gives name, path and base"},
		"cpu outside":   {func(f *colonyfile.File) { f.Env["X"] = "${cpu}" }, "${cpu}: only in a command"},
		"namespace":     {func(f *colonyfile.File) { f.Env["X"] = "${home.dir}" }, "unknown namespace"},
		"database service": {func(f *colonyfile.File) {
			f.Database.Service = "cache"
		}, "database.service: must name a postgres service"},
		"shared with": {func(f *colonyfile.File) {
			f.Database.SharedWith = []string{"Not A Repo"}
		}, "database.shared_with[0]"},
		"order":       {func(f *colonyfile.File) { f.Database.Order = -1 }, "database.order: cannot be negative"},
		"migrate one": {func(f *colonyfile.File) { f.Database.Migrate = colonyfile.Step{} }, "database.migrate: set run or sql, one of them"},
		"migrate both": {func(f *colonyfile.File) {
			f.Database.Migrate = colonyfile.Step{Run: "x", HasSQL: true}
		}, "database.migrate: set run or sql"},
		"sql file": {func(f *colonyfile.File) {
			f.Database.Migrate = colonyfile.Step{SQL: []string{"db/schema.txt"}, HasSQL: true}
		}, `database.migrate.sql[0]: "db/schema.txt" is not a .sql file`},
		"no default seed": {func(f *colonyfile.File) {
			delete(f.Database.Seed, "default")
		}, "database.seed: a default scenario is required"},
		"seed name": {func(f *colonyfile.File) {
			f.Database.Seed["Big"] = colonyfile.Step{Run: "x"}
		}, "database.seed.Big: name must be"},
		"process name": {func(f *colonyfile.File) {
			f.Processes["API"] = f.Processes["api"]
		}, "processes.API: name must be"},
		"process named as a command": {func(f *colonyfile.File) {
			f.Processes["test-e2e"] = f.Processes["api"]
			f.Commands["test:e2e"] = f.Commands["lint"]
		}, "processes.test-e2e: its log would be that of the command test:e2e, which a run of it empties: name it apart"},
		"command named as metro": {func(f *colonyfile.File) {
			f.Metro = &colonyfile.Metro{Framework: "expo", CPU: 1, Memory: 1 << 30}
			f.Ports = append(f.Ports, colonyfile.MetroProcess)
			f.Extra["metro"] = f.Commands["lint"]
		}, "extra.metro: its log would be that of metro, which a run of it empties: name it apart"},
		"process named as an install": {func(f *colonyfile.File) {
			f.Processes["install"] = f.Processes["api"]
		}, "processes.install: its log would be that of a command of Colony's own"},
		"process run": {func(f *colonyfile.File) {
			p := f.Processes["api"]
			p.Run = ""
			f.Processes["api"] = p
		}, "processes.api.run: is required"},
		"process start": {func(f *colonyfile.File) {
			p := f.Processes["api"]
			p.Start = "sometimes"
			f.Processes["api"] = p
		}, "processes.api.start"},
		"process port": {func(f *colonyfile.File) {
			p := f.Processes["api"]
			p.Port = "web"
			f.Processes["api"] = p
		}, "processes.api.port: no such port"},
		"process ready": {func(f *colonyfile.File) {
			p := f.Processes["api"]
			p.Ready = "health"
			f.Processes["api"] = p
		}, "processes.api.ready"},
		"ready without port": {func(f *colonyfile.File) {
			p := f.Processes["worker"]
			p.Ready = "/health"
			f.Processes["worker"] = p
		}, "an HTTP path needs the port"},
		"process resources": {func(f *colonyfile.File) {
			p := f.Processes["api"]
			p.CPU, p.Memory = 0, 0
			f.Processes["api"] = p
		}, "processes.api.cpu: is required\nprocesses.api.memory: is required"},
		"no check":       {func(f *colonyfile.File) { delete(f.Commands, "check") }, "commands.check: is required"},
		"vocabulary":     {func(f *colonyfile.File) { f.Commands["deploy"] = colonyfile.Command{Run: "x"} }, "commands.deploy: not in the vocabulary"},
		"extra in vocab": {func(f *colonyfile.File) { f.Extra["lint"] = f.Commands["lint"] }, "extra.lint: lint belongs to commands"},
		"extra name":     {func(f *colonyfile.File) { f.Extra["Gen"] = f.Extra["openapi"] }, "extra.Gen: name must be"},
		"check as run":   {func(f *colonyfile.File) { f.Commands["check"] = colonyfile.Command{Run: "make gate"} }, "commands.check: is a list"},
		"check unknown": {func(f *colonyfile.File) {
			f.Commands["check"] = colonyfile.Command{Steps: []colonyfile.CheckStep{{Do: "lint"}, {Do: "check"}, {Do: "nope"}}}
		}, "commands.check[1]: \"check\" is not a command\ncommands.check[2]: \"nope\""},
		"list elsewhere": {func(f *colonyfile.File) {
			f.Commands["lint"] = colonyfile.Command{Steps: []colonyfile.CheckStep{{Do: "x"}}}
		}, "commands.lint: only check is a list"},
		"bad pattern": {func(f *colonyfile.File) {
			f.Commands["check"] = colonyfile.Command{Steps: []colonyfile.CheckStep{{Do: "lint", When: []string{"[x"}}}}
		}, `commands.check[0].when[0]: "[x" is not a valid pattern`},
		"unless alone": {func(f *colonyfile.File) {
			f.Commands["check"] = colonyfile.Command{Steps: []colonyfile.CheckStep{{Do: "lint", Unless: []string{"*.md"}}}}
		}, "commands.check[0].unless: only with when"},
		"changed outside": {func(f *colonyfile.File) { f.Env["X"] = "${changed.files}" }, "changed.files or changed.dirs, in a command"},
		"command run": {func(f *colonyfile.File) {
			c := f.Commands["lint"]
			c.Run = ""
			f.Commands["lint"] = c
		}, "commands.lint.run: is required"},
		"command database": {func(f *colonyfile.File) {
			c := f.Commands["lint"]
			c.Database = "shared"
			f.Commands["lint"] = c
		}, "commands.lint.database: only fresh"},
		"fresh without database": {func(f *colonyfile.File) { f.Database = nil }, "commands.test:e2e.database: the file has no database"},
		"command env": {func(f *colonyfile.File) {
			c := f.Commands["test"]
			c.Env = map[string]*string{"lower": ptr("x"), "NOPE": nil, "X": ptr("${services.nope.url}")}
			f.Commands["test"] = c
		}, "commands.test.env.lower: name must be an environment variable name\n" +
			"commands.test.env.NOPE: null takes a variable of env off the command, and env does not set NOPE\n" +
			"commands.test.env.X: ${services.nope.url}: no such service"},
		"command refs": {func(f *colonyfile.File) {
			c := f.Commands["test:e2e"]
			c.Processes, c.Builds, c.Devices = []string{"nope"}, []string{"nope"}, []string{"nope"}
			c.Concurrency = -1
			f.Commands["test:e2e"] = c
		}, "processes[0]: no such process\ncommands.test:e2e.builds[0]: no such build\ncommands.test:e2e.devices[0]: no such device profile\ncommands.test:e2e.concurrency: cannot be negative"},
		"build": {func(f *colonyfile.File) {
			f.Builds["Bin"] = colonyfile.Build{Env: []string{"bad name"}}
		}, "builds.Bin: name must be\nbuilds.Bin: the command that builds is required\nbuilds.Bin.inputs: set inputs or key\nbuilds.Bin.output: is required"},
		"build env": {func(f *colonyfile.File) {
			b := f.Builds["server"]
			b.Env = []string{"lower*"}
			f.Builds["server"] = b
		}, "builds.server.env[0]"},
		"build of an environment": {func(f *colonyfile.File) {
			b := f.Builds["server"]
			b.Run = `go build -o ${output} -p ${cpu} ./cmd/server && echo ${env.path} ${env.name} ${ports.http} ${changed.files} ${services.db.url}`
			f.Builds["server"] = b
		}, "builds.server: ${env.path}: the environment's own: a build is reused by every environment, its line names ${cpu} and ${output} alone\n" +
			"builds.server: ${env.name}: the environment's own\n" +
			"builds.server: ${ports.http}: the environment's own\n" +
			"builds.server: ${changed.files}: the environment's own\n" +
			"builds.server: ${services.db.url}: the environment's own"},
		"cleanup outside": {func(f *colonyfile.File) { f.Cleanup.Paths = []string{"/tmp"} }, `cleanup.paths[0]: "/tmp" must stay inside`},
		"pass names": {func(f *colonyfile.File) {
			f.Pass = []string{"PAYMENTS_TEST_KEY", "lower", "PAYMENTS_TEST_KEY"}
		}, "pass[1]: name must be an environment variable name\npass[2]: \"PAYMENTS_TEST_KEY\" is named twice"},
		"pass what env sets": {func(f *colonyfile.File) {
			f.Pass = append(f.Pass, "PORT")
		}, "pass[1]: env sets PORT too: a variable comes from the file or from whoever runs the command, never both"},
		"a command passes": {func(f *colonyfile.File) {
			c := f.Commands["test"]
			c.Pass = []string{"bad name", "TOKEN", "TOKEN", "PAYMENTS_TEST_KEY", "DATABASE_URL"}
			f.Commands["test"] = c
		}, "commands.test.pass[0]: name must be an environment variable name\n" +
			"commands.test.pass[2]: \"TOKEN\" is named twice\n" +
			"commands.test.pass[3]: the pass of the file names PAYMENTS_TEST_KEY already\n" +
			"commands.test.pass[4]: env sets DATABASE_URL too"},
		"a command sets what the file passes": {func(f *colonyfile.File) {
			c := f.Commands["lint"]
			c.Env = map[string]*string{"PAYMENTS_TEST_KEY": ptr("x")}
			f.Commands["lint"] = c
		}, "commands.lint.env.PAYMENTS_TEST_KEY: the pass of the file takes PAYMENTS_TEST_KEY from the caller"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := problems(t, "backend.yaml", c.change)
			for _, line := range strings.Split(c.want, "\n") {
				assert.Contains(t, got, line)
			}
		})
	}
}

func TestValidateMobile(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		change func(f *colonyfile.File)
		want   string
	}{
		"metro without port": {func(f *colonyfile.File) { f.Ports = nil }, "ports: metro needs a port named metro"},
		"metro process": {func(f *colonyfile.File) {
			f.Processes = map[string]colonyfile.Process{"metro": {Run: "expo start", CPU: 1, Memory: 1 << 30}}
		}, "processes.metro: Colony runs metro from the metro section"},
		"metro framework": {func(f *colonyfile.File) { f.Metro.Framework = "vite" }, "metro.framework"},
		"a command needs a target of the app": {func(f *colonyfile.File) {
			c := f.Commands["test:e2e"]
			c.Builds = []string{"app-ios", "bundle-android", "app-tvos"}
			f.Commands["test:e2e"] = c
		}, "commands.test:e2e.builds[2]: no such build"},
		"args other than required": {func(f *colonyfile.File) {
			c := f.Commands["test:e2e"]
			c.Args = "optional"
			f.Commands["test:e2e"] = c
		}, "commands.test:e2e.args: only required"},
		"an e2e as a step of check": {func(f *colonyfile.File) {
			f.Commands["check"] = colonyfile.Command{Steps: []colonyfile.CheckStep{{Do: "lint"}, {Do: "test:e2e"}}}
		}, `commands.check[1]: "test:e2e" runs on a device or on what an agent names: never a step of check`},
		"a build named as the app": {func(f *colonyfile.File) {
			f.Builds = map[string]colonyfile.Build{"app-ios": {Run: "x", Inputs: []string{"a"}, Output: "o", CPU: 1, Memory: 1 << 30}}
		}, "builds.app-ios: app-* and bundle-* are the targets of the app section"},
		"app without metro": {func(f *colonyfile.File) {
			f.Metro = nil
			f.Ports = nil
			f.Commands["test:e2e"] = colonyfile.Command{Run: "x", CPU: 1, Memory: 1}
		}, "metro: an app needs its metro section"},
		"app without platform": {func(f *colonyfile.File) {
			f.App.IOS, f.App.Android = nil, nil
			f.Devices = nil
			f.Commands["test:e2e"] = colonyfile.Command{Run: "x", CPU: 1, Memory: 1}
			f.Extra = nil
			f.Commands["check"] = colonyfile.Command{Steps: []colonyfile.CheckStep{{Do: "lint"}}}
		}, "app: declare ios, android or both"},
		"app ids": {func(f *colonyfile.File) { f.App.ID = colonyfile.AppID{} }, "app.id.ios: is required\napp.id.android: is required"},
		"app ids read by a shell": {func(f *colonyfile.File) {
			f.App.ID = colonyfile.AppID{IOS: "com.example.app;reboot", Android: "com.example.app' && reboot '"}
			f.App.Scheme = "example://x';reboot;'"
		}, "app.id.ios: \"com.example.app;reboot\" is no bundle id\napp.id.android: \"com.example.app' && reboot '\" is no package name\napp.scheme: \"example://x';reboot;'\" is no scheme"},
		"app ids of one part": {func(f *colonyfile.File) {
			f.App.ID = colonyfile.AppID{IOS: "app", Android: "com.9example"}
		}, "app.id.ios: \"app\" is no bundle id\napp.id.android: \"com.9example\" is no package name"},
		"app build": {func(f *colonyfile.File) {
			f.App.IOS.Build, f.App.IOS.Key = "", ""
		}, "app.ios.build: the command that builds is required\napp.ios.build.inputs: set inputs or key"},
		"bundle": {func(f *colonyfile.File) {
			f.App.Bundle.Inputs = nil
			f.App.Bundle.CPU = 0
		}, "app.bundle.inputs: is required\napp.bundle.cpu: is required"},
		"bundle steps without bundle": {func(f *colonyfile.File) { f.App.Bundle = nil }, `commands.check[2]: "bundle-ios" is not a command`},
		"device platform": {func(f *colonyfile.File) {
			f.Devices["watch"] = colonyfile.Device{Platform: "watchos"}
		}, "devices.watch.platform: must be ios or android"},
		"device name": {func(f *colonyfile.File) {
			f.Devices["iPhone"] = f.Devices["iphone"]
		}, "devices.iPhone: name must be"},
		"ios runtime": {func(f *colonyfile.File) {
			d := f.Devices["ipad"]
			d.Model, d.Runtime = "", "26"
			f.Devices["ipad"] = d
		}, "devices.ipad.model: is required\ndevices.ipad.runtime: an exact runtime"},
		"android image": {func(f *colonyfile.File) {
			d := f.Devices["pixel"]
			d.Image = "system-images;android-36;google_apis;x86_64"
			f.Devices["pixel"] = d
		}, "devices.pixel.image: an arm64 system image"},
		"android permission": {func(f *colonyfile.File) {
			d := f.Devices["pixel"]
			d.Permissions = []string{"location", "android.permission.CAMERA", "telepathy"}
			f.Devices["pixel"] = d
		}, `devices.pixel.permissions[2]: "telepathy" is no permission of an emulator`},
		"android permission read by a shell": {func(f *colonyfile.File) {
			d := f.Devices["pixel"]
			d.Permissions = []string{"android.permission.CAMERA; reboot", "android.permission.camera"}
			f.Devices["pixel"] = d
		}, "devices.pixel.permissions[0]: \"android.permission.CAMERA; reboot\" is no permission\ndevices.pixel.permissions[1]: \"android.permission.camera\" is no permission"},
		"two defaults": {func(f *colonyfile.File) {
			d := f.Devices["ipad"]
			d.Default = true
			f.Devices["ipad"] = d
		}, "devices.iphone.default: ipad is already the default of ios"},
		"device without app": {func(f *colonyfile.File) {
			f.App.IOS = nil
			f.App.Android = nil
		}, "devices.iphone: the app has no ios build to install\ndevices.pixel: the app has no android build to install"},
		"dependency": {func(f *colonyfile.File) {
			f.Depends["Bad Repo"] = colonyfile.Dependency{}
		}, "depends.Bad Repo: not a repository name\ndepends.Bad Repo.processes: name the processes"},
		"dep port ref": {func(f *colonyfile.File) { f.Env["X"] = "${deps.atproto.port}" }, "write deps.<repository>.url"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := problems(t, "mobile.yaml", c.change)
			for _, line := range strings.Split(c.want, "\n") {
				assert.Contains(t, got, line)
			}
		})
	}
}

func TestTheShellsOwnReferencesAreLeftAlone(t *testing.T) {
	t.Parallel()
	f := load(t, "backend.yaml")
	c := f.Commands["test"]
	c.Run = `echo "${HOME} ${DATABASE_URL##*/} $PWD"`
	f.Commands["test"] = c
	assert.Empty(t, colonyfile.Validate(f))
}

func TestInstallCommand(t *testing.T) {
	t.Parallel()
	in := &colonyfile.Install{Run: "pnpm install --frozen-lockfile", Update: "pnpm install", After: []string{"pnpm stories"}}
	c := in.Command(false)
	assert.Equal(t, "pnpm install --frozen-lockfile && pnpm stories", c.Run)
	assert.InDelta(t, colonyfile.DefaultInstallCPU, c.CPU, 0.001)
	assert.Equal(t, colonyfile.DefaultInstallMemory, c.Memory)
	assert.Equal(t, "pnpm install && pnpm stories", in.Command(true).Run)
	in.CPU, in.Memory, in.Update = 4, 1<<30, ""
	c = in.Command(true)
	assert.Equal(t, "pnpm install --frozen-lockfile && pnpm stories", c.Run, "no update command: the install itself")
	assert.InDelta(t, 4, c.CPU, 0.001)
}

func TestPnpmAloneInstallsAndRunsPackages(t *testing.T) {
	t.Parallel()
	f, err := colonyfile.Parse([]byte(`version: 1
install: { run: npm ci, after: [pnpm build, npm run stories] }
commands:
  test: { run: "cd web && npx vitest run", cpu: 1, memory: 1g }
  lint: { run: "pnpm lint && echo npmrc-ok", cpu: 1, memory: 1g }
extra:
  e2e: { run: "yarn playwright test", cpu: 1, memory: 1g }
cleanup: { on_remove: [yarn cache clean] }
`))
	require.NoError(t, err)
	var at []string
	for _, p := range colonyfile.Validate(f) {
		if strings.Contains(p.Message, "pnpm alone") {
			at = append(at, p.Path)
		}
	}
	assert.Equal(t, []string{"cleanup.on_remove[0]", "commands.test.run", "extra.e2e.run", "install.after[1]", "install.run"}, at, "a word holding npm is not npm")
}

func TestInputsArePatternsOfTheRepository(t *testing.T) {
	t.Parallel()
	f, err := colonyfile.Parse([]byte(`version: 1
commands:
  lint: { run: x, cpu: 1, memory: 1g, inputs: ['**/*.go', '/etc/passwd', '../x', '[bad'] }
`))
	require.NoError(t, err)
	var at []string
	for _, p := range colonyfile.Validate(f) {
		if strings.Contains(p.Path, "inputs") {
			at = append(at, p.Path)
		}
	}
	assert.Equal(t, []string{"commands.lint.inputs[1]", "commands.lint.inputs[2]", "commands.lint.inputs[3]"}, at)
}

func TestACommandTakesFromItsCallerAVariableItTakesOffTheFile(t *testing.T) {
	t.Parallel()
	f, err := colonyfile.Parse([]byte(`version: 1
env: { API_KEY: dummy }
pass: [CI]
commands:
  check: [test]
  test: { run: x, cpu: 1, memory: 1g, env: { API_KEY: ~ }, pass: [API_KEY] }
  lint: { run: y, cpu: 1, memory: 1g }
`))
	require.NoError(t, err)

	assert.Empty(t, colonyfile.Validate(f), "null takes it off the file: it comes from the caller alone")
	assert.Equal(t, []string{"API_KEY", "CI"}, f.PassOf(f.Commands["test"]))
	assert.Equal(t, []string{"CI"}, f.PassOf(f.Commands["lint"]))
	assert.Empty(t, (&colonyfile.File{}).PassOf(colonyfile.Command{}))
}

func TestValidName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"db", "search-2", "a"} {
		assert.True(t, colonyfile.ValidName(name), name)
	}
	for _, name := range []string{"", "../x", "a/b", "DB", "2db", "-db", "a.b", "a_b"} {
		assert.False(t, colonyfile.ValidName(name), name)
	}
}
