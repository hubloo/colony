package app_test

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/app"
	"github.com/hubloo/colony/internal/git/gittest"
)

func TestTheAccountsOfASharedRootFetchWithTheirOwnGit(t *testing.T) {
	src := origin(t)
	group, err := user.LookupGroupId(strconv.Itoa(os.Getgid()))
	require.NoError(t, err)
	// Only the git of the account that asks knows where the origin is: the service never could fetch
	// it.
	url := "https://git.example/acme/api.git"
	config := filepath.Join(t.TempDir(), "gitconfig")
	gittest.Write(t, config, "[url \""+src+"\"]\n\tinsteadOf = "+url+"\n")
	service := session{t: t, colony: build(t), root: shortRoot(t), environ: []string{"COLONY_GROUP=" + group.Name, "GIT_CONFIG_GLOBAL=/dev/null"}}
	t.Cleanup(service.stop)
	account := service
	account.environ = []string{"GIT_CONFIG_GLOBAL=" + config}
	stranger := service
	stranger.environ = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=file"}
	home := t.TempDir()
	out, code := service.run(home, "env", "ls")
	require.Equal(t, 0, code, out)

	out, code = stranger.run(home, "repo", "add", "acme/api", url)
	assert.Equal(t, 4, code, out)
	assert.Contains(t, out, "FETCH_FAILED")
	out, code = account.run(home, "repo", "add", "acme/api", url)
	require.Equal(t, 0, code, out)
	gittest.Write(t, filepath.Join(src, "README.md"), "pushed since\n")
	gittest.Exec(t, src, "add", "-A")
	gittest.Commit(t, src, "second")
	out, code = account.run(home, "env", "new", "--repo", "acme/api", "--name", "shared")
	require.Equal(t, 0, code, out)

	worktree := filepath.Join(service.root, "repos", "acme", "api", "envs", "shared")
	assert.FileExists(t, filepath.Join(worktree, "README.md"), "what was pushed since the add")
	out, code = account.run(worktree, "test")
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "testing shared\n")
	out, code = account.run(home, "env", "rm", "shared")
	require.Equal(t, 0, code, out)
}

func TestACommandFetchesNoFolderButTheClonesOfItsRoot(t *testing.T) {
	root := t.TempDir()
	repos := filepath.Join(root, "repos")
	bare := func(path string) string {
		gittest.Exec(t, root, "init", "--quiet", "--bare", path)
		gittest.Exec(t, path, "remote", "add", "origin", origin(t))
		return path
	}
	elsewhere := bare(filepath.Join(root, "elsewhere"))
	require.NoError(t, os.MkdirAll(filepath.Join(repos, "acme", "linked"), 0o750))
	linked := filepath.Join(repos, "acme", "linked", "git")
	require.NoError(t, os.Symlink(elsewhere, linked))
	for _, clone := range []string{
		elsewhere, linked, bare(filepath.Join(repos, "acme", "git")), bare(filepath.Join(repos, "acme", "api", "other")),
		bare(filepath.Join(repos, "a", "b", "c", "git")), filepath.Join(repos, "acme", "missing", "git"), "git",
	} {
		require.ErrorIs(t, app.Fetch(root)(t.Context(), clone), app.ErrUnknownClone, clone)
	}
	require.ErrorIs(t, app.Fetch(filepath.Join(root, "none"))(t.Context(), elsewhere), app.ErrUnknownClone)

	other := filepath.Join(t.TempDir(), "root")
	require.NoError(t, os.Symlink(root, other))
	require.NoError(t, app.Fetch(other)(t.Context(), bare(filepath.Join(repos, "acme", "api", "git"))), "the same root by another path")
}
