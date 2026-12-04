package env

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hubloo/colony/internal/git"
)

// Changed lists the files of a worktree changed since its base: committed since the commit it
// shares with it, changed or deleted and not yet committed, and the new files git does not
// ignore. A deleted file is a change: a step of check whose files a change only deletes still
// runs. A command given the changed files to read (${changed.files}) is given those the worktree
// still has (Existing).
func (m *Manager) Changed(ctx context.Context, c Checkout) ([]string, error) {
	from, err := m.forkPoint(ctx, c)
	if err != nil {
		return nil, err
	}
	diff, err := m.Git.Diff(ctx, c.Path, from)
	if err != nil {
		return nil, err //nolint:wrapcheck // the error of git names what failed
	}
	untracked, err := m.Git.Untracked(ctx, c.Path)
	if err != nil {
		return nil, err //nolint:wrapcheck // the error of git names what failed
	}
	files := slices.Concat(diff, untracked)
	slices.Sort(files)
	return slices.Compact(files), nil
}

// Existing are those of files, relative to a worktree, that it still has: the changed files a
// command can read.
func Existing(worktree string, files []string) []string {
	var kept []string
	for _, f := range files {
		if _, err := os.Lstat(filepath.Join(worktree, f)); err == nil {
			kept = append(kept, f)
		}
	}
	return kept
}

// AtBase reads a file of a worktree as the commit it shares with its base has it; nil when that
// commit has none. A git that fails is an error, never taken for no file.
func (m *Manager) AtBase(ctx context.Context, c Checkout, path string) ([]byte, error) {
	from, err := m.forkPoint(ctx, c)
	if err != nil {
		return nil, err
	}
	data, err := m.Git.ReadFile(ctx, c.Path, from, path)
	if errors.Is(err, git.ErrNoPath) {
		return nil, nil
	}
	if err != nil {
		return nil, err //nolint:wrapcheck // the error of git names what failed
	}
	return data, nil
}

// forkPoint is the commit a worktree shares with its base.
func (m *Manager) forkPoint(ctx context.Context, c Checkout) (string, error) {
	base := c.Base
	switch {
	case base == "":
		base = "refs/remotes/origin/HEAD"
	case strings.HasPrefix(base, "origin/"):
		// The ref of origin, which no local branch can be taken for.
		base = "refs/remotes/" + base
	}
	return m.Git.MergeBase(ctx, c.Path, base, "HEAD") //nolint:wrapcheck // the error of git names what failed
}
