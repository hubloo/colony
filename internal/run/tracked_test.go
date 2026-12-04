package run_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/run"
	"github.com/hubloo/colony/internal/worktree/worktreetest"
)

// putBack reads the line of a run that put tracked files back: the files, and the blob of what
// each held before.
var putBack = regexp.MustCompile(`git cat-file -p ([0-9a-f]{40}) > ([^;\n]+)`)

// blobs gives the blob of what each file held before it was put back, as the line says.
func blobs(line string) map[string]string {
	out := map[string]string{}
	for _, m := range putBack.FindAllStringSubmatch(line, -1) {
		out[strings.Trim(m[2], "'")] = m[1]
	}
	return out
}

func TestColonysOwnRunsLeaveTheTrackedFilesAsTheyWere(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	dir := f.env.Worktree
	commit(t, dir, map[string]string{"Gemfile.lock": "GEM\n", "notes.md": "a\n", "schema.rb": "v1\n", "README.md": "x\n"})
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.md"), []byte("a\nmine\n"), 0o600))
	f.file.Install = &colonyfile.Install{
		Run:    "printf 'CHECKSUMS\\n' >> Gemfile.lock && printf 'more\\n' >> notes.md && echo own > README.md && echo new > installed.txt",
		Update: "printf 'CHECKSUMS\\n' >> Gemfile.lock",
	}
	f.file.Database = &colonyfile.Database{Migrate: colonyfile.Step{Run: "echo v2 > schema.rb; exit 1"}}
	file := func(name string) string { return read(t, filepath.Join(dir, name)) }

	results, out, err := f.run(t, run.Install)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, strings.HasPrefix(out, "install: put back as the commit has them, the tracked files it changed: Gemfile.lock "+
		"(colony install --update keeps what it changes); what they held before: git cat-file -p "), out)
	assert.Equal(t, out, read(t, results[0].Log))
	assert.Equal(t, "GEM\n", file("Gemfile.lock"))
	assert.Equal(t, "GEM\nCHECKSUMS\n", worktreetest.Git(t, dir, "cat-file", "-p", blobs(out)["Gemfile.lock"])+"\n", "what it held, given back by its blob")
	assert.Equal(t, "a\nmine\nmore\n", file("notes.md"), "a file changed before the run is left as it is")
	assert.Equal(t, "own\n", file("README.md"), "a file no install writes is left as it is")
	assert.Equal(t, "new\n", file("installed.txt"), "a file git does not track is left as it is")

	_, out, err = f.run(t, run.InstallUpdate)
	require.NoError(t, err)
	assert.Empty(t, out)
	assert.Equal(t, "GEM\nCHECKSUMS\n", file("Gemfile.lock"), "colony install --update changes the lockfile")
	worktreetest.Git(t, dir, "checkout", "--", "Gemfile.lock")

	results, out, err = f.run(t, run.Migrate)
	require.NoError(t, err)
	assert.Equal(t, 1, results[0].ExitCode)
	assert.True(t, strings.HasPrefix(out, "colony:migrate: put back as the commit has them, the tracked files it changed: schema.rb "+
		"(colony db migrate keeps what it changes); what they held before: git cat-file -p "), "a run that failed puts them back too: %s", out)
	assert.Equal(t, "v1\n", file("schema.rb"))
	assert.Equal(t, "v2", worktreetest.Git(t, dir, "cat-file", "-p", blobs(out)["schema.rb"]))

	_, err = f.runner.Run(context.Background(), run.Job{Env: f.env, File: f.file, Name: run.Migrate, Keep: true})
	require.NoError(t, err)
	assert.Equal(t, "v2\n", file("schema.rb"), "a migration asked for keeps what it writes")
}

// An agent editing tracked files while an install runs loses no edit: one of a file the install
// does not write is left as it is, one of its lockfiles or manifests comes back by the blob the
// line names.
func TestAnEditMadeDuringAnInstallIsNeverLost(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	dir := f.env.Worktree
	commit(t, dir, map[string]string{"package.json": "{}\n", "src/app.ts": "v1\n", "deps/vendor.lock": "v1\n", "it's.lock": "v1\n"})
	started, release := filepath.Join(t.TempDir(), "started"), filepath.Join(t.TempDir(), "release")
	f.file.Install = &colonyfile.Install{
		Run:  "touch " + started + "; while [ ! -e " + release + " ]; do sleep 0.01; done; echo v2 > deps/vendor.lock",
		When: []string{"deps/*.lock", "*.lock"},
	}
	done := make(chan string, 1)
	go func() {
		var out strings.Builder
		_, err := f.runner.Run(context.Background(), run.Job{Env: f.env, File: f.file, Name: run.Install, Out: &out})
		assert.NoError(t, err)
		done <- out.String()
	}()
	require.Eventually(t, func() bool { _, err := os.Stat(started); return err == nil }, 30*time.Second, 10*time.Millisecond)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "src", "app.ts"), []byte("edited\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name": "edited"}`+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "it's.lock"), []byte("edited\n"), 0o600))
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	out := <-done

	assert.Equal(t, "edited\n", read(t, filepath.Join(dir, "src", "app.ts")), "a file no install writes keeps the edit")
	assert.Equal(t, "v1\n", read(t, filepath.Join(dir, "deps", "vendor.lock")), "a file of install.when is put back")
	assert.Equal(t, "{}\n", read(t, filepath.Join(dir, "package.json")), "a manifest is put back")
	held := blobs(out)
	require.Len(t, held, 3, out)
	assert.Contains(t, out, "> 'it'\\''s.lock'", "a name quoted for the shell")
	_, commands, ok := strings.Cut(out, "what they held before: ")
	require.True(t, ok, out)
	cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", strings.TrimSpace(commands))
	cmd.Dir, cmd.Env = dir, worktreetest.Environ()
	require.NoError(t, cmd.Run(), "the line gives the commands that get them back")
	assert.JSONEq(t, `{"name": "edited"}`, read(t, filepath.Join(dir, "package.json")), "the edit comes back")
	assert.Equal(t, "edited\n", read(t, filepath.Join(dir, "it's.lock")))
	assert.Equal(t, "v2\n", read(t, filepath.Join(dir, "deps", "vendor.lock")))
}

func TestATrackedFileThatCannotBePutBackIsSaid(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	dir := f.env.Worktree
	commit(t, dir, map[string]string{"Gemfile.lock": "GEM\n"})
	// The run takes the repository away under itself: git can read nothing once it ended.
	f.file.Install = &colonyfile.Install{Run: "echo changed > Gemfile.lock && mv .git .git-away"}
	_, out, err := f.run(t, run.Install)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, "install: the tracked files it changed are not put back: "), out)
}

func TestAReplacedInstallLeavesTheTrackedFilesAsTheyWere(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	dir := f.env.Worktree
	commit(t, dir, map[string]string{"Gemfile.lock": "GEM\n"})
	// The first install writes the lockfile and is replaced while it runs; the second writes it
	// once the first stopped.
	f.file.Install = &colonyfile.Install{Run: "if [ ! -e started ]; then touch started; printf 'GEM\\nCHECKSUMS\\n' > Gemfile.lock; sleep 60 & wait; " +
		"else printf 'GEM\\nCHECKSUMS\\n' > Gemfile.lock; fi"}
	done := make(chan error, 1)
	go func() {
		_, err := f.runner.Run(context.Background(), run.Job{Env: f.env, File: f.file, Name: run.Install})
		done <- err
	}()
	require.Eventually(t, func() bool {
		data, _ := os.ReadFile(filepath.Join(dir, "Gemfile.lock")) //nolint:gosec // the worktree of the test
		return strings.Contains(string(data), "CHECKSUMS")
	}, 30*time.Second, 10*time.Millisecond)
	_, _, err := f.run(t, run.Install)
	require.NoError(t, err)
	require.ErrorIs(t, <-done, run.ErrReplaced)
	assert.Empty(t, worktreetest.Git(t, dir, "status", "--porcelain", "--untracked-files=no"))
}

func TestAnInstallLeavesWhatAnUpdateWritesMeanwhile(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	dir := f.env.Worktree
	commit(t, dir, map[string]string{"Gemfile.lock": "GEM\n"})
	release := filepath.Join(t.TempDir(), "release")
	f.file.Install = &colonyfile.Install{Run: "true", Update: "while [ ! -e " + release + " ]; do sleep 0.01; done; printf 'rack\\n' >> Gemfile.lock"}
	done := make(chan error, 1)
	go func() {
		_, err := f.runner.Run(context.Background(), run.Job{Env: f.env, File: f.file, Name: run.InstallUpdate})
		done <- err
	}()
	require.Eventually(t, func() bool { return len(f.runner.Queue.Snapshot().Running) == 1 }, 30*time.Second, 10*time.Millisecond)
	installed := make(chan string, 1)
	go func() {
		_, out, err := f.run(t, run.Install)
		assert.NoError(t, err)
		installed <- out
	}()
	require.Eventually(t, func() bool { return len(f.runner.Queue.Snapshot().Running) == 2 }, 30*time.Second, 10*time.Millisecond,
		"the install has its place, and waits for its turn in the worktree")
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	require.NoError(t, <-done)
	assert.Empty(t, <-installed, "what the update wrote is not the install's to put back")
	assert.Equal(t, "GEM\nrack\n", read(t, filepath.Join(dir, "Gemfile.lock")))
}

func TestARunWaitingForItsWorktreeGivesUp(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	commit(t, f.env.Worktree, map[string]string{"Gemfile.lock": "GEM\n"})
	f.file.Install = &colonyfile.Install{Run: "true", Update: "sleep 60"}
	updating, stopUpdate := context.WithCancel(context.Background())
	defer stopUpdate()
	go func() {
		_, _ = f.runner.Run(updating, run.Job{Env: f.env, File: f.file, Name: run.InstallUpdate})
	}()
	running := func(n int) func() bool {
		return func() bool { return len(f.runner.Queue.Snapshot().Running) == n }
	}
	require.Eventually(t, running(1), 30*time.Second, 10*time.Millisecond)
	waiting := make(chan error, 1)
	go func() {
		_, err := f.runner.Run(context.Background(), run.Job{Env: f.env, File: f.file, Name: run.Install})
		waiting <- err
	}()
	require.Eventually(t, running(2), 30*time.Second, 10*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	given := make(chan error, 1)
	go func() {
		_, err := f.runner.Run(ctx, run.Job{Env: f.env, File: f.file, Name: run.Install})
		given <- err
	}()
	require.ErrorIs(t, <-waiting, run.ErrReplaced, "replaced while it waited")
	cancel()
	require.ErrorIs(t, <-given, context.Canceled, "its context ended while it waited")
}

func TestARunInAFolderGitDoesNotTrackChangesNothingElse(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.file.Install = &colonyfile.Install{Run: "echo installed > lock"}
	_, out, err := f.run(t, run.Install)
	require.NoError(t, err)
	assert.Empty(t, out)
	assert.Equal(t, "installed\n", read(t, filepath.Join(f.env.Worktree, "lock")))
}

func TestTheCommandsOnTheWayOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t, map[string]colonyfile.Command{})
	f.file.Cleanup = &colonyfile.Cleanup{OnStop: []string{"echo stopping"}, OnRemove: []string{"echo removing", "exit 3"}}
	_, out, err := f.run(t, run.OnStop+"0")
	require.NoError(t, err)
	assert.Equal(t, "stopping\n", out)
	results, _, err := f.run(t, run.OnRemove+"1")
	require.NoError(t, err)
	assert.Equal(t, 3, results[0].ExitCode)
	_, _, err = f.run(t, run.OnRemove+"2")
	require.ErrorIs(t, err, run.ErrUnknownCommand, "no such command")
}

func TestTheSeedsOfADatabaseAreCommandsOfColony(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.file.Database = &colonyfile.Database{Seed: map[string]colonyfile.Step{"default": {Run: "echo seeded"}, "empty": {SQL: []string{"empty.sql"}}}}
	_, out, err := f.run(t, run.SeedPrefix+"default")
	require.NoError(t, err)
	assert.Equal(t, "seeded\n", out)
	_, _, err = f.run(t, run.SeedPrefix+"empty")
	require.ErrorIs(t, err, run.ErrUnknownCommand, "files of SQL, no command")
}
