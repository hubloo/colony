package env_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/git/gitcli"
)

func TestRemoveDeletesTheBranchTheWorktreeIsOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for name, tc := range map[string]struct {
		// change is what an agent does in the worktree, on colony/task_1.
		change  func(t *testing.T, dir string)
		discard bool
		left    string
	}{
		"renamed": {
			change: func(t *testing.T, dir string) { t.Helper(); gitIn(t, dir, "branch", "-m", "fix/login") },
		},
		"renamed, its work discarded": {
			change: func(t *testing.T, dir string) {
				t.Helper()
				gitIn(t, dir, "branch", "-m", "fix/login")
				writeFile(t, filepath.Join(dir, "work.txt"), "work\n")
				commit(t, dir, "work")
			},
			discard: true,
		},
		"another, which origin has": {
			change: func(t *testing.T, dir string) { t.Helper(); gitIn(t, dir, "switch", "--quiet", "-c", "fix/login") },
		},
		"another holding commits origin lacks, the environment discarded": {
			change: func(t *testing.T, dir string) {
				t.Helper()
				gitIn(t, dir, "switch", "--quiet", "-c", "fix/login")
				writeFile(t, filepath.Join(dir, "work.txt"), "work\n")
				commit(t, dir, "work")
			},
			discard: true,
			left:    "fix/login",
		},
		"none, detached": {
			change: func(t *testing.T, dir string) { t.Helper(); gitIn(t, dir, "switch", "--quiet", "--detach") },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, _ := newManager(t)
			rec, err := m.New(ctx, env.Request{Name: "task_1", Repo: repo})
			require.NoError(t, err)
			tc.change(t, rec.Checkouts[0].Path)

			require.NoError(t, m.Remove(ctx, "task_1", tc.discard))

			assert.Equal(t, tc.left, gitIn(t, pathsOf(t, m.Paths, repo).Git(), "branch", "--list", "--format=%(refname:short)"))
		})
	}
}

func TestRemoveKeepsARenamedBranchHoldingCommitsOriginLacks(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	dir := rec.Checkouts[0].Path
	gitIn(t, dir, "branch", "-m", "fix/login")
	writeFile(t, filepath.Join(dir, "work.txt"), "work\n")
	commit(t, dir, "work")

	require.ErrorIs(t, m.Remove(t.Context(), "task_1", false), env.ErrUnpushed)
	assert.DirExists(t, dir)
	assert.Equal(t, "fix/login", gitIn(t, dir, "branch", "--show-current"))
}

func TestRemoveFailsWhenTheBranchOfTheWorktreeCannotBeRead(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	rec, err := m.New(t.Context(), env.Request{Name: "task_1", Repo: repo})
	require.NoError(t, err)
	gitIn(t, rec.Checkouts[0].Path, "branch", "-m", "fix/login")

	m.Git = failing("worktree list")
	require.Error(t, m.Remove(t.Context(), "task_1", true))
	assert.DirExists(t, rec.Checkouts[0].Path, "looked at before anything goes")
	m.Git = gitcli.New()
	require.NoError(t, m.Remove(t.Context(), "task_1", true))
}
