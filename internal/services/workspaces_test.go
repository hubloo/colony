package services_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	copycloner "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	registry "github.com/hubloo/colony/internal/env/files"
	"github.com/hubloo/colony/internal/git/gitcli"
	"github.com/hubloo/colony/internal/git/gittest"
	"github.com/hubloo/colony/internal/git/user"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/services"
	servicesmocks "github.com/hubloo/colony/internal/services/mocks"
)

const gate = "commands: { lint: { run: \"true\", cpu: 1, memory: 1g }, check: [lint] }\n"

// originWith makes a repository on main with a colony.yaml of content, none when empty.
func originWith(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	gittest.Exec(t, dir, "init", "--quiet", "--initial-branch", "main")
	if content != "" {
		gittest.Write(t, filepath.Join(dir, colonyfile.FileName), content)
	} else {
		gittest.Write(t, filepath.Join(dir, "README"), "no colony.yaml")
	}
	gittest.Exec(t, dir, "add", "-A")
	gittest.Commit(t, dir, "first")
	return dir
}

func manager(t *testing.T) *env.Manager {
	t.Helper()
	root := machine.Paths{Root: filepath.Join(t.TempDir(), "colony-root")}
	return env.NewManager(root, registry.NewRegistry(root.Registry()), gitcli.New(), copycloner.New(), user.NewIdentity(), user.NewCredentials())
}

func TestTheServicesOfAWorkspaceAreThoseOfTheDefaultBranches(t *testing.T) {
	t.Parallel()
	m := manager(t)
	repo := env.Repo{Owner: "acme", Name: "shop"}
	require.NoError(t, m.AddRepo(t.Context(), repo, originWith(t, "version: 1\nports: [http]\n"+gate), "core"))

	files, err := services.MainFiles{Envs: m}.Files(t.Context(), "core")
	require.NoError(t, err)
	require.Contains(t, files, "acme/shop")
	assert.Equal(t, []string{"http"}, files["acme/shop"].Ports)
	files, err = services.MainFiles{Envs: m}.Files(t.Context(), "other")
	require.NoError(t, err)
	assert.Empty(t, files, "no repository of another workspace")

	paths, err := env.PathsOf(m.Paths, repo)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(paths.Git()))
	_, err = services.MainFiles{Envs: m}.Files(t.Context(), "core")
	require.Error(t, err, "a git that fails is no file")
}

func TestTheServicesOfADefaultBranchWithProblemsAreRefused(t *testing.T) {
	t.Parallel()
	for content, problem := range map[string]string{
		"version: 1\nservices:\n  ../x: { type: nats, image: nats:2.12.1-alpine, memory: 256m }\n" + gate:                                                "services.../x: name must be",
		"version: 1\nservices:\n  search: { type: container, image: getmeili/meilisearch:v1.20.0, port: 7700, memory: 1g, isolation: per-env }\n" + gate: "NOT_YET_SUPPORTED",
		"version: [": "INVALID_COLONY_FILE",
	} {
		m := manager(t)
		require.NoError(t, m.AddRepo(t.Context(), env.Repo{Owner: "acme", Name: "shop"}, originWith(t, content), "core"))
		_, err := services.MainFiles{Envs: m}.Files(t.Context(), "core")
		require.ErrorContains(t, err, problem)
		require.ErrorContains(t, err, "acme/shop", "it says which repository")
	}

	m := manager(t)
	require.NoError(t, m.AddRepo(t.Context(), env.Repo{Owner: "acme", Name: "shop"}, originWith(t, ""), "core"))
	files, err := services.MainFiles{Envs: m}.Files(t.Context(), "core")
	require.NoError(t, err)
	assert.Empty(t, files["acme/shop"].Services, "no colony.yaml on the default branch: no service")
}

func TestTheServiceCountsTheMemoryOfTheServicesOfEveryWorkspace(t *testing.T) {
	t.Parallel()
	m := manager(t)
	nats := "version: 1\nservices:\n  bus: { type: nats, image: nats:2.12.1-alpine, memory: 256m }\n" + gate
	require.NoError(t, m.AddRepo(t.Context(), env.Repo{Owner: "acme", Name: "shop"}, originWith(t, nats), "core"))
	require.NoError(t, m.AddRepo(t.Context(), env.Repo{Owner: "acme", Name: "web"}, originWith(t, nats), "core"))
	require.NoError(t, m.AddRepo(t.Context(), env.Repo{Owner: "acme", Name: "mail"}, originWith(t, nats), "other"))
	workspaces, err := services.MainFiles{Envs: m}.Workspaces()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"core", "other"}, workspaces)

	var count machine.ServicesMemory
	var made services.Services
	app := fxtest.New(t,
		fx.Supply(m.Paths, m, zerolog.Nop()),
		fx.Provide(func() services.Containers { return servicesmocks.NewContainers(t) }),
		services.Module,
		fx.Populate(&count, &made),
	)
	app.RequireStart()
	defer app.RequireStop()

	memory, err := count(t.Context())
	require.NoError(t, err)
	assert.Equal(t, colonyfile.Memory(512<<20), memory, "one bus a workspace, its two repositories sharing it")
	assert.Same(t, made, m.Services, "an environment that goes gives back its part")
}
