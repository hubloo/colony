// Package gitcli reads and puts back the files of a worktree with the git command line. It never
// takes the lock of the index a session may hold while it only reads (GIT_OPTIONAL_LOCKS=0), and
// reads the state of the submodules whatever the configuration of the user says to hide.
package gitcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"go.uber.org/fx"

	"github.com/hubloo/colony/internal/worktree"
)

// Module provides the Files of the git command line.
var Module = fx.Module("gitcli", fx.Provide(New))

// restoreChunk is how many files one git restore is given, within the length of a command line.
const restoreChunk = 200

type gitCLI struct{}

// New returns the Files the git command line reads.
func New() worktree.Files { return gitCLI{} }

// Contents reads the index (the hash of each tracked file as committed or staged), then hashes
// again what git status says differs from it: changed files, new ones it does not ignore, and
// the submodules on another commit. A link is hashed as git records it, by the path it holds,
// never followed: one leading to a folder, out of the worktree or nowhere is a file like any.
func (gitCLI) Contents(ctx context.Context, dir string) (map[string]string, error) {
	out, err := git(ctx, dir, nil, "ls-files", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		// <mode> <hash> <stage>\t<path>
		head, path, ok := bytes.Cut(entry, []byte{'\t'})
		if !ok {
			continue
		}
		if fields := strings.Fields(string(head)); len(fields) == 3 {
			files[string(path)] = fields[1]
		}
	}
	status, err := git(ctx, dir, nil, "status", "--porcelain=v2", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}
	var changed, links []string
	for entry := range bytes.SplitSeq(status, []byte{0}) {
		path, submodule, ok := parseStatus(string(entry))
		if !ok {
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, path))
		if err != nil {
			delete(files, path)
			continue
		}
		if submodule != "" {
			commit, err := submoduleCommit(ctx, dir, path, submodule)
			if err != nil {
				return nil, err
			}
			files[path] = commit
			continue
		}
		if info.IsDir() {
			// A repository of its own git does not track: none of its files is the worktree's.
			delete(files, path)
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			links = append(links, path)
			continue
		}
		changed = append(changed, path)
	}
	for _, path := range links {
		hash, err := linkHash(ctx, dir, path)
		if err != nil {
			return nil, err
		}
		files[path] = hash
	}
	if len(changed) == 0 {
		return files, nil
	}
	hashed, err := git(ctx, dir, strings.NewReader(strings.Join(changed, "\n")+"\n"), "hash-object", "--no-filters", "--stdin-paths")
	if err != nil {
		return nil, err
	}
	hashes := strings.Fields(string(hashed))
	if len(hashes) != len(changed) {
		return nil, errors.New("git hash-object gave another count of hashes")
	}
	for i, path := range changed {
		files[path] = hashes[i]
	}
	return files, nil
}

// linkHash is the hash of the link path of the worktree dir as git records it: the blob of the
// path it holds. git hash-object given the path of a link would read what it leads to, and fail
// on a folder or on nothing.
func linkHash(ctx context.Context, dir, path string) (string, error) {
	target, err := os.Readlink(filepath.Join(dir, path))
	if err != nil {
		return "", fmt.Errorf("read the link %s: %w", path, err)
	}
	out, err := git(ctx, dir, strings.NewReader(target), "hash-object", "--no-filters", "--stdin")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// parseStatus reads an entry of git status --porcelain=v2 -z: the path it changes, and the state
// of a submodule (S<commit><modified><untracked>) when it is one; false for what changes nothing.
func parseStatus(entry string) (path, submodule string, ok bool) {
	switch {
	case strings.HasPrefix(entry, "1 "):
		// 1 <XY> <sub> <mH> <mI> <mW> <hH> <hI> <path>
		fields := strings.SplitN(entry, " ", 9)
		if len(fields) == 9 {
			return fields[8], submoduleState(fields[2]), true
		}
	case strings.HasPrefix(entry, "u "):
		// u <XY> <sub> <m1> <m2> <m3> <mW> <h1> <h2> <h3> <path>
		fields := strings.SplitN(entry, " ", 11)
		if len(fields) == 11 {
			return fields[10], submoduleState(fields[2]), true
		}
	case strings.HasPrefix(entry, "? "):
		return strings.TrimPrefix(entry, "? "), "", true
	}
	return "", "", false
}

func submoduleState(sub string) string {
	if strings.HasPrefix(sub, "S") {
		return sub
	}
	return ""
}

// submoduleCommit is the commit a submodule has out, when it has no change of its own.
func submoduleCommit(ctx context.Context, dir, path, state string) (string, error) {
	if len(state) == 4 && (state[2] == 'M' || state[3] == 'U') {
		return "", fmt.Errorf("%w: %s", worktree.ErrModifiedSubmodule, path)
	}
	out, err := git(ctx, filepath.Join(dir, path), nil, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (gitCLI) Modified(ctx context.Context, dir string) ([]string, error) {
	out, err := git(ctx, dir, nil, "diff", "--name-only", "-z", "--no-renames", "--ignore-submodules=all", "HEAD", "--")
	if err != nil {
		return nil, err
	}
	var files []string
	for file := range strings.SplitSeq(string(out), "\x00") {
		if file != "" {
			files = append(files, file)
		}
	}
	return files, nil
}

// Save writes the content of each regular file as a blob, as it is on disk (--no-filters): git
// cat-file -p gives it back byte for byte.
func (gitCLI) Save(ctx context.Context, dir string, files []string) (map[string]string, error) {
	var regular []string
	for _, file := range files {
		if info, err := os.Lstat(filepath.Join(dir, file)); err == nil && info.Mode().IsRegular() {
			regular = append(regular, file)
		}
	}
	saved := map[string]string{}
	if len(regular) == 0 {
		return saved, nil
	}
	out, err := git(ctx, dir, strings.NewReader(strings.Join(regular, "\n")+"\n"), "hash-object", "-w", "--no-filters", "--stdin-paths")
	if err != nil {
		return nil, err
	}
	blobs := strings.Fields(string(out))
	if len(blobs) != len(regular) {
		return nil, errors.New("git hash-object gave another count of blobs")
	}
	for i, file := range regular {
		saved[file] = blobs[i]
	}
	return saved, nil
}

func (gitCLI) Restore(ctx context.Context, dir string, files []string) error {
	for chunk := range slices.Chunk(files, restoreChunk) {
		args := append([]string{"--literal-pathspecs", "restore", "--source=HEAD", "--staged", "--worktree", "--"}, chunk...)
		if _, err := git(ctx, dir, nil, args...); err != nil {
			return err
		}
	}
	return nil
}

// git runs git on the worktree dir, with none of the variables that would point it at another
// repository, never taking a lock it may go without.
func git(ctx context.Context, dir string, stdin *strings.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) //nolint:gosec // git on a worktree of Colony
	cmd.Env = append(slices.DeleteFunc(cmd.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") }),
		"GIT_OPTIONAL_LOCKS=0")
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errOut.String()))
	}
	return out, nil
}
