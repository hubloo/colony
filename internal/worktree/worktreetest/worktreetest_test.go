package worktreetest_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/hubloo/colony/internal/worktree/worktreetest"
)

// The variables of git of whoever runs the tests (git rebase --exec sets GIT_DIR) never lead the
// git of a test to their repository: it works on the folder it is given alone.
func TestGitWorksOnTheRepositoryOfTheTestAlone(t *testing.T) {
	caller := worktreetest.Repo(t, map[string]string{"a.go": "package a\n"})
	head := worktreetest.Git(t, caller, "rev-parse", "HEAD")
	t.Setenv("GIT_DIR", filepath.Join(caller, ".git"))
	t.Setenv("GIT_WORK_TREE", caller)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(caller, ".git", "index"))
	t.Setenv("GIT_COMMON_DIR", filepath.Join(caller, ".git"))

	dir := worktreetest.Repo(t, map[string]string{"b.go": "package b\n"})

	assert.Equal(t, "b.go", worktreetest.Git(t, dir, "ls-files"))
	assert.Equal(t, head, worktreetest.Git(t, caller, "rev-parse", "HEAD"), "the repository of the caller untouched")
	assert.Equal(t, "a.go", worktreetest.Git(t, caller, "ls-files"))
	for _, kv := range worktreetest.Environ() {
		assert.NotRegexp(t, "^GIT_", kv)
	}
}
