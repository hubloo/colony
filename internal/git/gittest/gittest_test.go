package gittest_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/hubloo/colony/internal/git/gittest"
)

// The variables of git of whoever runs the tests (git rebase --exec sets GIT_DIR) never lead the
// git of a test to their repository: it works on the folder it is given alone.
func TestExecWorksOnTheRepositoryOfTheTestAlone(t *testing.T) {
	caller := t.TempDir()
	gittest.Exec(t, caller, "init", "--quiet", "--initial-branch", "main")
	gittest.Write(t, filepath.Join(caller, "a.go"), "package a\n")
	gittest.Exec(t, caller, "add", "-A")
	gittest.Commit(t, caller, "first")
	head := gittest.Exec(t, caller, "rev-parse", "HEAD")
	t.Setenv("GIT_DIR", filepath.Join(caller, ".git"))
	t.Setenv("GIT_WORK_TREE", caller)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(caller, ".git", "index"))
	t.Setenv("GIT_COMMON_DIR", filepath.Join(caller, ".git"))

	dir := t.TempDir()
	gittest.Exec(t, dir, "init", "--quiet", "--bare")
	assert.Equal(t, "true", gittest.Exec(t, dir, "rev-parse", "--is-bare-repository"))
	assert.Equal(t, "false", gittest.Exec(t, caller, "config", "core.bare"), "the repository of the caller untouched")
	assert.Equal(t, head, gittest.Exec(t, caller, "rev-parse", "HEAD"))
}
