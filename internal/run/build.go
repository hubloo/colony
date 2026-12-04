package run

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/hubloo/colony/internal/build"
	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/resultkey"
	"github.com/hubloo/colony/internal/worktree"
)

// ErrBuildFailed is the code of a target that did not build, for whoever builds one on its own
// behalf (a device installing the app): Run tells a build that failed by its result, as it does a
// command.
var ErrBuildFailed = errors.New("BUILD_FAILED")

// Names of the builds: BuildPrefix is how an agent asks one (colony build <target>), the others the
// commands Colony runs for it.
const (
	BuildPrefix = "build:"
	buildRun    = "colony:build:"
	keyRun      = "colony:key:"
	// BuildTimeout bounds a build; a native app takes minutes.
	BuildTimeout = 45 * time.Minute
)

// targetCommand is the command of a build, or of the key of one.
func targetCommand(f *colonyfile.File, name string) (colonyfile.Command, bool) {
	if target, ok := strings.CutPrefix(name, buildRun); ok {
		t, ok := f.Target(target)
		return colonyfile.Command{Run: t.Run, CPU: t.CPU, Memory: t.Memory, Timeout: colonyfile.Duration(BuildTimeout)}, ok
	}
	if target, ok := strings.CutPrefix(name, keyRun); ok {
		t, ok := f.Target(target)
		if !ok || t.Key == "" {
			return colonyfile.Command{}, false
		}
		return colonyfile.Command{Run: t.Key, CPU: 1, Memory: 1 << 30, Timeout: colonyfile.Duration(5 * time.Minute)}, true
	}
	return colonyfile.Command{}, false
}

// Build makes the output of a target in the worktree of an environment: cloned from the output
// base/ kept for its key, else built. Only a job publishing, of base/ alone, keeps what it built,
// and only when its key, computed again once it built, is the one it built for.
func (r *Runner) Build(ctx context.Context, job Job, name string, prio queue.Priority) (Result, error) {
	t, ok := job.File.Target(name)
	if !ok {
		return Result{}, fmt.Errorf("%w: build %s; this repository builds %s", ErrUnknownCommand, name, targetList(job.File))
	}
	if job.Publish && !job.Env.Trusted {
		return Result{}, fmt.Errorf("%w: %s keeps no build for the others: base/ alone does", ErrInvalidEnvironment, job.Env.Name)
	}
	buildJob := job
	buildJob.Name, buildJob.Args = buildRun+name, nil
	c, _ := targetCommand(job.File, buildJob.Name)
	p, err := r.prepare(ctx, buildJob, c)
	if err != nil {
		return Result{}, err
	}
	defer p.Release()
	owner, repoName, _ := strings.Cut(job.Env.Repo, "/")
	paths, err := r.Paths.Repo(owner, repoName)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %s: %w", ErrInvalidEnvironment, job.Env.Name, err)
	}
	store := &build.Store{Dir: paths.Builds(), Cloner: r.Cloner, Now: r.Now}
	if r.Cloner == nil {
		// Nothing to clone what base/ kept with: every worktree builds its own.
		return r.buildOwn(ctx, buildJob, t, c, p, prio)
	}
	key, res, err := r.buildKey(ctx, job, t, p, prio)
	res.Name = BuildPrefix + name
	if err != nil || (res.Started && res.ExitCode != 0) {
		return res, err
	}
	if key != "" {
		if kept, meta, hit := store.Lookup(name, key); hit {
			if job.Publish {
				// base/ keeps it already: nothing to make in its worktree.
				return Result{Name: res.Name, Started: true, Cached: true, At: meta.Built}, nil
			}
			if res, done, err := r.reuse(ctx, job, t, p, kept, meta, key); done {
				return res, err
			}
		}
	}
	res, err = r.buildOwn(ctx, buildJob, t, c, p, prio)
	if err != nil || res.ExitCode != 0 {
		return res, err
	}
	if job.Publish {
		r.publish(ctx, job, t, p, store, key, prio)
	}
	return res, nil
}

// buildOwn builds a target in the worktree of its job, its output removed first: a build ending
// well without making it again never passes off what the worktree held before (base/ keeps the
// files git ignores from one commit to the next) as its own. It fails when it made none, or one
// through a link.
func (r *Runner) buildOwn(ctx context.Context, job Job, t colonyfile.Target, c colonyfile.Command, p Prepared, prio queue.Priority) (Result, error) {
	res := Result{Name: BuildPrefix + t.Name, Log: p.Log, Started: true}
	if err := build.Clear(job.Env.Worktree, t.Output); errors.Is(err, build.ErrUnsafeOutput) {
		note(job.Out, p.Log, "[colony: %s cannot be put in the worktree: %v]\n", t.Output, err)
		res.ExitCode = 1
		return res, nil
	} else if err != nil {
		return res, fmt.Errorf("build %s: %w", t.Name, err)
	}
	res, err := r.one(ctx, job, c, prio)
	res.Name = BuildPrefix + t.Name
	if err != nil || res.ExitCode != 0 {
		return res, err
	}
	if _, err := build.Inside(job.Env.Worktree, t.Output); err != nil {
		note(job.Out, p.Log, "[colony: %s ended well but made no %s of its own: %v]\n", t.Name, t.Output, err)
		res.ExitCode = 1
	}
	return res, nil
}

// publish keeps what base/ built for the environments, under the key it built for, once that key
// computed again on its worktree is the same: a file changed while it built may be one it never
// read in its new content, and an output kept under a key that does not describe it would be given
// to every environment asking that key.
func (r *Runner) publish(ctx context.Context, job Job, t colonyfile.Target, p Prepared, store *build.Store, key string, prio queue.Priority) {
	if key == "" {
		note(job.Out, p.Log, "[colony: %s built, not kept for the environments: its files have no key]\n", t.Name)
		return
	}
	quiet := job
	quiet.Out = nil
	again, res, err := r.buildKey(ctx, quiet, t, p, prio)
	if err != nil || res.ExitCode != 0 || again != key {
		note(job.Out, p.Log, "[colony: %s built, not kept for the environments: its files changed while it built]\n", t.Name)
		return
	}
	if err := store.Put(ctx, t.Name, key, job.Env.Worktree, t.Output); err != nil {
		note(job.Out, p.Log, "[colony: %s built, but not kept for the environments: %v]\n", t.Name, err)
	}
}

// reuse clones the output base/ kept for the key of a target into the worktree of the environment,
// in place of what was there, never through a link (build.Replace): the worktree is written by its
// agents. False when the clone failed: the environment builds its own.
func (r *Runner) reuse(ctx context.Context, job Job, t colonyfile.Target, p Prepared, kept string, meta build.Meta, key string) (Result, bool, error) {
	started := r.now()
	res := Result{Name: BuildPrefix + t.Name, Log: p.Log, Started: true}
	err := build.Replace(ctx, r.Cloner, kept, job.Env.Worktree, t.Output, r.Paths.Temp())
	if errors.Is(err, build.ErrUnsafeOutput) {
		note(job.Out, p.Log, "[colony: %s cannot be put in the worktree: %v]\n", t.Output, err)
		res.ExitCode = 1
		return res, true, nil
	}
	if err != nil {
		note(job.Out, "", "[colony: %s kept by base/ for the same key not cloned (%v): built here]\n", t.Output, err)
		return Result{}, false, nil
	}
	if err := os.WriteFile(p.Log, nil, 0o600); err != nil {
		return res, true, fmt.Errorf("log: %w", err)
	}
	note(job.Out, p.Log, "[colony: %s reused, base/ built it %s ago for the same key %s: nothing built again]\n",
		t.Output, r.now().Sub(meta.Built).Round(time.Second), key[:12])
	res.Cached, res.At, res.Duration = true, meta.Built, r.now().Sub(started)
	return res, true, nil
}

// buildKey is the key of a target: what builds it, its line as it runs (a value of the
// environment in it, its folder, is one of no other), the toolchains it pins as they are found,
// the system and the architecture of the Mac, the values of the variables it names, and the output
// of its key command or the content of its inputs. A key command that fails gives its result.
// Empty when its files cannot be keyed (a submodule with changes of its own): the target is built,
// never reused nor kept.
func (r *Runner) buildKey(ctx context.Context, job Job, t colonyfile.Target, p Prepared, prio queue.Priority) (string, Result, error) {
	h := sha256.New()
	write := func(parts ...string) {
		for _, part := range parts {
			_, _ = fmt.Fprintf(h, "%d:%s\n", len(part), part)
		}
	}
	write("colony-build-v1", runtime.GOOS, runtime.GOARCH, t.Name, p.Line, t.Output, t.Key)
	write(t.Inputs...)
	write("--")
	write(t.Env...)
	write("--")
	for _, tool := range slices.Sorted(maps.Keys(p.Toolchains)) {
		write(tool, p.Toolchains[tool])
	}
	write("--")
	write(namedValues(p.Environ, t.Env)...)
	if t.Key != "" {
		var printed bytes.Buffer
		keyJob := job
		keyJob.Name, keyJob.Args, keyJob.Out = keyRun+t.Name, nil, &printed
		kc, _ := targetCommand(job.File, keyJob.Name)
		res, err := r.one(ctx, keyJob, kc, prio)
		if err != nil || res.ExitCode != 0 {
			if job.Out != nil {
				_, _ = io.Copy(job.Out, &printed)
			}
			return "", res, err
		}
		write("key", strings.TrimSpace(printed.String()))
		return hex.EncodeToString(h.Sum(nil)), Result{}, nil
	}
	files, err := r.Files.Contents(ctx, job.Env.Worktree)
	if errors.Is(err, worktree.ErrModifiedSubmodule) {
		return "", Result{}, nil
	}
	if err != nil {
		return "", Result{}, fmt.Errorf("build %s: %w", t.Name, err)
	}
	write("inputs", resultkey.Key(resultkey.Input{Name: t.Name}, files, func(path string) bool {
		return matchesAny(path, t.Inputs)
	}))
	return hex.EncodeToString(h.Sum(nil)), Result{}, nil
}

// namedValues are the NAME=value of environ whose name is one of names, or starts with one ending
// with *, sorted.
func namedValues(environ, names []string) []string {
	kept := map[string]string{}
	for _, kv := range environ {
		name, value, _ := strings.Cut(kv, "=")
		for _, n := range names {
			if prefix, ok := strings.CutSuffix(n, "*"); (ok && strings.HasPrefix(name, prefix)) || name == n {
				kept[name] = value
			}
		}
	}
	out := []string{}
	for _, name := range slices.Sorted(maps.Keys(kept)) {
		out = append(out, name+"="+kept[name])
	}
	return out
}

// requiredBuilds makes the targets a command names (builds:) before it runs; false when one
// failed, its result last.
func (r *Runner) requiredBuilds(ctx context.Context, job Job, c colonyfile.Command, prio queue.Priority) ([]Result, bool, error) {
	var results []Result
	for _, target := range c.Builds {
		res, err := r.Build(ctx, job, target, prio)
		results = ran(results, res)
		if err != nil || res.ExitCode != 0 {
			return results, false, err
		}
	}
	return results, true, nil
}

func targetList(f *colonyfile.File) string {
	if names := f.Targets(); len(names) > 0 {
		return strings.Join(names, ", ")
	}
	return "nothing"
}

// note writes a line of Colony to whoever follows the run and to its log, when it has one.
func note(out io.Writer, log, format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if out != nil {
		_, _ = io.WriteString(out, line)
	}
	if log == "" {
		return
	}
	if f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil { //nolint:gosec // the log of the run
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
}
