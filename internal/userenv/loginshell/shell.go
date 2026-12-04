package loginshell

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	// ResolvingVariable is set, to 1, in the environment of the login shell while it prints its
	// environment: the files of the shell can test it to skip what a command does not need.
	ResolvingVariable = "COLONY_RESOLVING_ENVIRONMENT"
	// maxOutput bounds what the shell may print, the noise of its files included.
	maxOutput = 8 << 20
	// waitDelay bounds the wait for the output once the shell exited or was killed, should a
	// process it started keep its stdout open.
	waitDelay = 500 * time.Millisecond
)

// run runs shell as an interactive login shell, as a terminal does, in home and with the
// environment of the service, and returns the environment it exports. The shell prints it with
// NUL separators, which no value holds, between two markers, so that what its files print around
// it is ignored. Each marker is printed in two halves, so that the command line, which a shell may
// echo, never holds it whole. stdin holds nothing but the command a csh reads there, nothing
// written on stderr is kept, and the shell runs in a session of its own: it holds no terminal, and
// once ctx is done or the timeout passes, it is killed with everything it started.
func run(ctx context.Context, shell, home string, service []string, timeout time.Duration) ([]string, error) {
	token := rand.Text()
	begin, end := "colony-env-begin-"+token, "colony-env-end-"+token
	script := fmt.Sprintf("/usr/bin/printf '%%s%%s' 'colony-env-' 'begin-%[1]s'; /usr/bin/env -0; "+
		"/usr/bin/printf '%%s%%s' 'colony-env-' 'end-%[1]s'", token)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	args, stdin := invocation(shell, script)
	cmd := exec.CommandContext(ctx, shell, args...) //nolint:gosec // the shell of the user record
	cmd.Dir = home
	cmd.Stdin = stdin
	cmd.Env = append(append(make([]string, 0, len(service)+1), service...), ResolvingVariable+"=1")
	out := &capped{max: maxOutput}
	cmd.Stdout = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = waitDelay
	runErr := cmd.Run()
	// The environment printed whole is good, even from a shell that failed, hung or kept printing
	// afterwards.
	if env, ok := between(out.Bytes(), begin, end); ok {
		return env, nil
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, fmt.Errorf("run the login shell %s for %s: %w", shell, timeout, ErrShellTimeout)
	case ctx.Err() != nil:
		return nil, fmt.Errorf("run the login shell %s: %w", shell, ctx.Err())
	case out.overflowed:
		return nil, fmt.Errorf("the login shell %s printed more than %d bytes: %w", shell, maxOutput, ErrNoEnvironment)
	case runErr != nil:
		return nil, fmt.Errorf("run the login shell %s: %w: %w", shell, ErrNoEnvironment, runErr)
	}
	return nil, fmt.Errorf("the login shell %s exited: %w", shell, ErrNoEnvironment)
}

// invocation returns the arguments that make shell a login shell running script, and what it
// reads on stdin. Most shells run it with -c, interactive so that they read their rc file too. csh
// and tcsh take -l only as their sole flag: they read script on stdin, after their .cshrc and their
// .login.
func invocation(shell, script string) ([]string, io.Reader) {
	switch filepath.Base(shell) {
	case "csh", "tcsh":
		return []string{"-l"}, strings.NewReader(script + "\n")
	}
	return []string{"-l", "-i", "-c", script}, nil
}

// between returns the entries of the environment printed between begin and end, separated by
// NULs; false when a marker is missing or nothing lies between them.
func between(out []byte, begin, end string) ([]string, bool) {
	_, rest, ok := bytes.Cut(out, []byte(begin))
	if !ok {
		return nil, false
	}
	printed, _, ok := bytes.Cut(rest, []byte(end))
	if !ok {
		return nil, false
	}
	var env []string
	for entry := range bytes.SplitSeq(printed, []byte{0}) {
		if key, _, ok := bytes.Cut(entry, []byte("=")); ok && len(key) > 0 {
			env = append(env, string(entry))
		}
	}
	return env, len(env) > 0
}

// capped keeps what is written to it up to max bytes, and drops the rest without failing the
// writer, which would otherwise die of a broken pipe before it prints its environment.
type capped struct {
	buf        bytes.Buffer
	max        int
	overflowed bool
}

func (c *capped) Write(p []byte) (int, error) {
	kept := p
	if room := c.max - c.buf.Len(); len(p) > room {
		c.overflowed = true
		kept = p[:max(room, 0)]
	}
	c.buf.Write(kept)
	return len(p), nil
}

func (c *capped) Bytes() []byte {
	return c.buf.Bytes()
}
