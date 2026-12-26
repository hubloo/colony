package env_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/git/gitcli"
)

// account is who asks on a shared root: it fetches the clones the service names, unless err says
// why it cannot.
type account struct {
	mu      sync.Mutex
	fetched []string
	err     error
}

func (a *account) fetch(ctx context.Context, clone string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.fetched = append(a.fetched, clone)
	if a.err != nil {
		return a.err
	}
	return gitcli.New().Fetch(ctx, clone, nil)
}

// shared has m fetch through a new account, and no other way.
func shared(m *env.Manager) *account {
	a := &account{}
	m.Fetch = a.fetch
	m.Credentials = &credentials{err: errors.New("the service has no credentials")}
	return a
}

func TestARepositoryOfASharedRootIsFetchedByWhoAsks(t *testing.T) {
	t.Parallel()
	m := manager(t, gitcli.New())
	asker := shared(m)
	src := origin(t)
	paths := pathsOf(t, m.Paths, repo)

	asker.err = errors.New("permission denied")
	require.ErrorIs(t, m.AddRepo(t.Context(), repo, src, ""), asker.err)
	assert.NoDirExists(t, paths.Git(), "taken back, for one who can fetch it to add it")

	asker.err = nil
	require.NoError(t, m.AddRepo(t.Context(), repo, src, ""))
	writeFile(t, filepath.Join(src, "README.md"), "pushed since\n")
	commit(t, src, "second")
	require.NoError(t, m.Sync(t.Context(), repo))

	assert.Equal(t, gitIn(t, src, "rev-parse", "HEAD"), gitIn(t, paths.Git(), "rev-parse", "refs/remotes/origin/main"))
	assert.Equal(t, []string{paths.Git(), paths.Git(), paths.Git()}, asker.fetched)
}

func TestAnEnvironmentOfASharedRootStartsWithAFetch(t *testing.T) {
	t.Parallel()
	m, src := newManager(t)
	asker := shared(m)
	writeFile(t, filepath.Join(src, "README.md"), "pushed since\n")
	commit(t, src, "second")

	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	assert.Equal(t, gitIn(t, src, "rev-parse", "HEAD"), rec.Checkouts[0].Start, "nothing fetches in the background")

	_, err = m.New(t.Context(), env.Request{Name: "task_2", Repo: repo, From: "task_1"})
	require.NoError(t, err)
	assert.Len(t, asker.fetched, 1, "the commit of another environment is in the clone")

	asker.err = errors.New("permission denied")
	_, err = m.New(t.Context(), env.Request{Name: "task_3", Repo: repo})
	require.ErrorIs(t, err, asker.err, "never from an origin that moved since, without a word")
	_, err = m.Registry.Load("task_3")
	require.ErrorIs(t, err, env.ErrEnvNotFound)
}

func TestTheDependenciesOfAnEnvironmentOfASharedRootAreFetched(t *testing.T) {
	t.Parallel()
	m, src := withDependency(t, gitcli.New(), apiFile, "")
	asker := shared(m)
	writeFile(t, filepath.Join(src, "README.md"), "pushed since\n")
	commit(t, src, "second")

	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: app})
	require.NoError(t, err)

	assert.Equal(t, gitIn(t, src, "rev-parse", "HEAD"), rec.Checkouts[1].Start)
	assert.Equal(t, []string{pathsOf(t, m.Paths, app).Git(), pathsOf(t, m.Paths, api).Git()}, asker.fetched)

	m.Fetch = func(ctx context.Context, clone string) error {
		if clone == pathsOf(t, m.Paths, api).Git() {
			return errors.New("permission denied")
		}
		return asker.fetch(ctx, clone)
	}
	_, err = m.New(t.Context(), env.Request{Name: "task_2", Repo: app})
	require.ErrorContains(t, err, "the dependency acme/api: permission denied")
	assert.NoDirExists(t, must(pathsOf(t, m.Paths, app).Env("task_2")), "taken back")
}
