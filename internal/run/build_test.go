package run_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	clonecopy "github.com/hubloo/colony/internal/cloner/copy"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/worktree/gitcli"
)

// buildFixture is a repository with a target server built from its Go files, and a second
// environment of the same repository.
func buildFixture(t *testing.T, counter string) (fixture, run.Environment) {
	t.Helper()
	f := newFixture(t, map[string]colonyfile.Command{
		"test":  {Run: "cat bin/server", Builds: []string{"server"}, CPU: 1, Memory: gb},
		"check": {Steps: []colonyfile.CheckStep{{Do: "server"}, {Do: "test"}}},
	})
	f.file.Builds = map[string]colonyfile.Build{
		"server": {
			Run:    `echo run >> ` + counter + `; mkdir -p bin && cat a.go > "${output}" && echo "mode $MODE" >> "${output}"`,
			Inputs: []string{"**/*.go"}, Env: []string{"MODE"}, Output: "bin/server", CPU: 1, Memory: gb,
		},
	}
	f.runner.Cloner = clonecopy.New()
	commit(t, f.env.Worktree, map[string]string{"a.go": "package a\n", ".gitignore": "bin\n"})
	other := f.env
	other.Name = "task_2"
	other.Worktree = envOf(t, f.paths, "task_2")
	commit(t, other.Worktree, map[string]string{"a.go": "package a\n", ".gitignore": "bin\n"})
	return f, other
}

func build(t *testing.T, f fixture, env run.Environment, name string) ([]run.Result, string) {
	t.Helper()
	return buildJob(t, f, run.Job{Env: env, File: f.file, Name: name})
}

// publish builds the target server as base/ does, trusted: what it builds is kept for the
// environments.
func publish(t *testing.T, f fixture, env run.Environment) ([]run.Result, string) {
	t.Helper()
	env.Trusted = true
	return buildJob(t, f, run.Job{Env: env, File: f.file, Name: "build:server", Publish: true})
}

func buildJob(t *testing.T, f fixture, job run.Job) ([]run.Result, string) {
	t.Helper()
	var out bytes.Buffer
	job.Out = &out
	results, err := f.runner.Run(context.Background(), job)
	require.NoError(t, err)
	return results, out.String()
}

func keptBuilds(t *testing.T, f fixture) []os.DirEntry {
	t.Helper()
	repo, err := f.paths.Repo("acme", "api")
	require.NoError(t, err)
	entries, err := os.ReadDir(filepath.Join(repo.Builds(), "server"))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	return entries
}

func TestATargetBaseBuiltIsClonedForTheSameKey(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	base, other := buildFixture(t, counter)

	results, _ := publish(t, base, base.env)
	require.Len(t, results, 1)
	assert.Equal(t, "build:server", results[0].Name)
	assert.Equal(t, 0, results[0].ExitCode)
	assert.False(t, results[0].Cached)
	assert.Len(t, keptBuilds(t, base), 1)
	results, _ = publish(t, base, base.env)
	assert.True(t, results[0].Cached, "kept already: base/ builds nothing again")

	results, out := build(t, base, other, "build:server")
	require.Len(t, results, 1)
	assert.True(t, results[0].Cached, "an environment, the same files: cloned")
	assert.Contains(t, out, "bin/server reused, base/ built it")
	assert.Equal(t, "package a\nmode test\n", read(t, filepath.Join(other.Worktree, "bin", "server")))
	assert.Contains(t, read(t, results[0].Log), "bin/server reused", "its log says so")
	assert.Equal(t, 1, runs(t, counter))

	// A command naming the target gets it first; check runs it as a step.
	results, out = build(t, base, other, "test")
	require.Len(t, results, 2)
	assert.True(t, results[0].Cached)
	assert.Contains(t, out, "mode test")
	results, _ = build(t, base, other, "check")
	assert.Len(t, results, 3)
	assert.Equal(t, 1, runs(t, counter))

	// An input changed: the environment builds its own, never kept for the others.
	require.NoError(t, os.WriteFile(filepath.Join(other.Worktree, "a.go"), []byte("package b\n"), 0o600))
	build(t, base, other, "build:server")
	build(t, base, other, "build:server")
	assert.Equal(t, 3, runs(t, counter))
	assert.Len(t, keptBuilds(t, base), 1, "what an environment builds stays its own")
	// A variable it names changed: another key.
	base.file.Env["MODE"] = "e2e"
	publish(t, base, base.env)
	assert.Equal(t, 4, runs(t, counter))
	// A file it does not read changes nothing.
	require.NoError(t, os.WriteFile(filepath.Join(base.env.Worktree, "README.md"), []byte("x"), 0o600))
	results, _ = publish(t, base, base.env)
	assert.True(t, results[0].Cached)
}

func TestTheKeyOfATargetHoldsTheToolchainsFound(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	base, other := buildFixture(t, counter)
	base.file.Toolchain = map[string]string{"go": "1.27.1"}
	base.toolchains.versions = map[string]string{"go": "1.27.1"}

	publish(t, base, base.env)
	results, _ := build(t, base, other, "build:server")
	assert.True(t, results[0].Cached)

	// The same pin, another Go found: the Mac builds it again.
	base.file.Toolchain = map[string]string{"go": "1.27.2"}
	base.toolchains.versions = map[string]string{"go": "1.27.2"}
	results, _ = build(t, base, other, "build:server")
	assert.False(t, results[0].Cached)
	assert.Equal(t, 2, runs(t, counter))
}

func TestTheKeyOfATargetFromItsCommand(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	base, other := buildFixture(t, counter)
	keyFile := filepath.Join(t.TempDir(), "key")
	require.NoError(t, os.WriteFile(keyFile, []byte("fingerprint-1"), 0o600))
	b := base.file.Builds["server"]
	b.Inputs, b.Key = nil, "cat "+keyFile
	base.file.Builds["server"] = b

	publish(t, base, base.env)
	results, _ := build(t, base, other, "build:server")
	assert.True(t, results[0].Cached)
	require.NoError(t, os.WriteFile(filepath.Join(other.Worktree, "a.go"), []byte("package b\n"), 0o600))
	results, _ = build(t, base, other, "build:server")
	assert.True(t, results[0].Cached, "the key command alone says what changed")
	require.NoError(t, os.WriteFile(keyFile, []byte("fingerprint-2"), 0o600))
	results, _ = build(t, base, other, "build:server")
	assert.False(t, results[0].Cached)
	assert.Equal(t, 2, runs(t, counter))

	b.Key = "echo no fingerprint; exit 3"
	base.file.Builds["server"] = b
	results, out := build(t, base, base.env, "build:server")
	require.Len(t, results, 1)
	assert.Equal(t, 3, results[0].ExitCode, "a key that fails fails the build")
	assert.Contains(t, out, "no fingerprint")
}

func TestAKeyIsComputedAgainBeforeItIsKept(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	base, other := buildFixture(t, counter)
	b := base.file.Builds["server"]
	// The build changes a file it reads: what it made is not what that file now holds.
	b.Run = `echo run >> ` + counter + `; mkdir -p bin && cat a.go > "${output}" && echo "package c" > a.go`
	base.file.Builds["server"] = b

	results, out := publish(t, base, base.env)
	require.Len(t, results, 1)
	assert.Equal(t, 0, results[0].ExitCode, "the build itself ended well")
	assert.Contains(t, out, "server built, not kept for the environments: its files changed while it built")
	assert.Empty(t, keptBuilds(t, base), "never kept under a key that does not describe its files")
	results, _ = build(t, base, other, "build:server")
	assert.False(t, results[0].Cached, "the environment builds its own")
	assert.Equal(t, 2, runs(t, counter))

	// The key of a command that changes while it builds.
	keyFile := filepath.Join(t.TempDir(), "key")
	require.NoError(t, os.WriteFile(keyFile, []byte("fingerprint-1"), 0o600))
	b = base.file.Builds["server"]
	b.Inputs, b.Key = nil, "cat "+keyFile
	b.Run = `mkdir -p bin && echo built > "${output}" && echo fingerprint-2 > ` + keyFile
	base.file.Builds["server"] = b
	_, out = publish(t, base, base.env)
	assert.Contains(t, out, "not kept for the environments: its files changed while it built")
	assert.Empty(t, keptBuilds(t, base))
	_, out = publish(t, base, base.env)
	assert.NotContains(t, out, "not kept", "the same key before and after: kept")
	assert.Len(t, keptBuilds(t, base), 1)
}

func TestBuildsThatFail(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	f, other := buildFixture(t, counter)

	b := f.file.Builds["server"]
	b.Run = "echo broken; exit 2"
	f.file.Builds["server"] = b
	results, out := build(t, f, f.env, "test")
	require.Len(t, results, 1, "the command does not run without its target")
	assert.Equal(t, 2, results[0].ExitCode)
	assert.Contains(t, out, "broken")
	results, _ = build(t, f, f.env, "check")
	require.Len(t, results, 1, "check stops at the target")
	assert.Equal(t, 2, results[0].ExitCode)

	b.Run = "true"
	f.file.Builds["server"] = b
	results, out = build(t, f, f.env, "build:server")
	assert.Equal(t, 1, results[0].ExitCode)
	assert.Contains(t, out, "made no bin/server of its own")
	assert.Contains(t, read(t, results[0].Log), "made no bin/server of its own", "its log says so")

	// An output through a link is never kept: it may lead out of the worktree.
	secret := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(secret, []byte("token"), 0o600))
	b.Run = `mkdir -p bin && ln -sf ` + secret + ` "${output}"`
	f.file.Builds["server"] = b
	results, out = publish(t, f, f.env)
	assert.Equal(t, 1, results[0].ExitCode)
	assert.Contains(t, out, "BUILD_OUTPUT_THROUGH_A_LINK")
	assert.Empty(t, keptBuilds(t, f), "nothing kept")

	// An output kept is never cloned through a link of the worktree.
	b.Run = `rm -rf bin && mkdir -p bin && echo built > "${output}"`
	f.file.Builds["server"] = b
	results, _ = publish(t, f, f.env)
	require.Equal(t, 0, results[0].ExitCode)
	require.Len(t, keptBuilds(t, f), 1)
	elsewhere := t.TempDir()
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(other.Worktree, "bin")))
	results, out = build(t, f, other, "build:server")
	assert.Equal(t, 1, results[0].ExitCode)
	assert.Contains(t, out, "bin/server cannot be put in the worktree: BUILD_OUTPUT_THROUGH_A_LINK")
	assert.NoFileExists(t, filepath.Join(elsewhere, "server"), "nothing written out of the worktree")

	_, err := f.runner.Run(context.Background(), run.Job{Env: f.env, File: f.file, Name: "build:nope"})
	require.ErrorIs(t, err, run.ErrUnknownCommand)
	assert.Contains(t, err.Error(), "this repository builds server")
	f.file.Builds = nil
	_, err = f.runner.Run(context.Background(), run.Job{Env: f.env, File: f.file, Name: "build:server"})
	assert.Contains(t, err.Error(), "this repository builds nothing")
}

func TestABuildWithAModifiedSubmoduleIsNeverKept(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	f, _ := buildFixture(t, counter)
	f.runner.Files = filesWith{Files: gitcli.New(), modified: f.env.Worktree}

	results, out := publish(t, f, f.env)
	require.Len(t, results, 1)
	assert.Equal(t, 0, results[0].ExitCode)
	assert.False(t, results[0].Cached)
	assert.Contains(t, out, "not kept for the environments: its files have no key")
	assert.Empty(t, keptBuilds(t, f))
}

func TestWithoutAClonerEveryWorktreeBuildsItsOwn(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	base, other := buildFixture(t, counter)
	base.runner.Cloner = nil

	results, _ := publish(t, base, base.env)
	require.Len(t, results, 1)
	assert.Equal(t, 0, results[0].ExitCode)
	assert.Empty(t, keptBuilds(t, base), "nothing to keep it with")
	results, _ = build(t, base, other, "build:server")
	assert.False(t, results[0].Cached)
	assert.Equal(t, "package a\nmode test\n", read(t, filepath.Join(other.Worktree, "bin", "server")))
	assert.Equal(t, 2, runs(t, counter))

	b := base.file.Builds["server"]
	b.Run = "true"
	base.file.Builds["server"] = b
	results, out := build(t, base, other, "build:server")
	assert.Equal(t, 1, results[0].ExitCode, "the output of the run before is never passed off as its own")
	assert.Contains(t, out, "made no bin/server of its own")
	assert.NoFileExists(t, filepath.Join(other.Worktree, "bin", "server"))
}

func TestABuildNeverPassesOffTheOutputLeftBeforeIt(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	base, other := buildFixture(t, counter)
	publish(t, base, base.env)
	require.Len(t, keptBuilds(t, base), 1)

	// base/ moves on to a commit with another input, its ignored output left in its buffer, and a
	// build ending well without making it again.
	require.NoError(t, os.WriteFile(filepath.Join(base.env.Worktree, "a.go"), []byte("package b\n"), 0o600))
	b := base.file.Builds["server"]
	b.Run = "true"
	base.file.Builds["server"] = b
	results, out := publish(t, base, base.env)
	assert.Equal(t, 1, results[0].ExitCode)
	assert.Contains(t, out, "made no bin/server of its own")
	assert.Len(t, keptBuilds(t, base), 1, "the old output never kept under the new key")

	require.NoError(t, os.WriteFile(filepath.Join(other.Worktree, "a.go"), []byte("package b\n"), 0o600))
	results, _ = build(t, base, other, "build:server")
	assert.False(t, results[0].Cached, "nothing kept for the new input")
	assert.Equal(t, 1, results[0].ExitCode)
}

func TestTheBuildOfAnEnvironmentNeverGetsThePathOfBase(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	base, other := buildFixture(t, counter)
	b := base.file.Builds["server"]
	b.Run = `mkdir -p bin && echo "${env.path}" > "${output}"`
	base.file.Builds["server"] = b

	publish(t, base, base.env)
	require.Len(t, keptBuilds(t, base), 1)
	results, _ := build(t, base, other, "build:server")
	assert.False(t, results[0].Cached, "another line as it runs: another key")
	assert.Equal(t, other.Worktree+"\n", read(t, filepath.Join(other.Worktree, "bin", "server")))
}

// failingCloner clones nothing.
type failingCloner struct{}

func (failingCloner) Clone(context.Context, string, string) error { return errors.New("no room left") }

func TestAFailedCloneBuildsItsOwn(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	base, other := buildFixture(t, counter)
	publish(t, base, base.env)
	base.runner.Cloner = failingCloner{}

	results, out := build(t, base, other, "build:server")
	require.Len(t, results, 1)
	assert.Equal(t, 0, results[0].ExitCode)
	assert.False(t, results[0].Cached)
	assert.Contains(t, out, "bin/server kept by base/ for the same key not cloned (clone bin/server: no room left): built here")
	assert.Equal(t, "package a\nmode test\n", read(t, filepath.Join(other.Worktree, "bin", "server")))
	assert.Equal(t, 2, runs(t, counter))
}

func TestOnlyBaseKeepsItsBuilds(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "runs")
	f, other := buildFixture(t, counter)
	_, err := f.runner.Run(context.Background(), run.Job{Env: other, File: f.file, Name: "build:server", Publish: true})
	require.ErrorIs(t, err, run.ErrInvalidEnvironment)
	assert.Contains(t, err.Error(), "base/ alone")
	assert.Empty(t, keptBuilds(t, f))
	assert.Equal(t, 0, runs(t, counter))
}
