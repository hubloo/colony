package loginshell_test

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx/fxtest"

	"github.com/hubloo/colony/internal/userenv"
	"github.com/hubloo/colony/internal/userenv/loginshell"
	"github.com/hubloo/colony/internal/userenv/userenvtest"
)

// syncBuffer collects the logs written by the goroutine that resolves.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// fakeShells is the folder of the fake login shells: zsh, and tcsh, a hard link to it. One script
// serves every test: macOS assesses a new executable the first time it runs, which takes a second.
var fakeShells string

func TestMain(m *testing.M) {
	os.Exit(withFakeShells(m))
}

func withFakeShells(m *testing.M) int {
	dir, err := os.MkdirTemp("", "fakeshell")
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// .fakerc of its home runs as the startup files of the shell would, .fakelogout as its logout
	// file. A csh, given -l alone, reads its command on stdin.
	script := "#!/bin/sh\nif [ -f \"$HOME/.fakerc\" ]; then . \"$HOME/.fakerc\"; fi\nfor last; do :; done\n" +
		"if [ \"$last\" = -l ]; then last=$(cat); fi\n/bin/sh -c \"$last\"\n" +
		"if [ -f \"$HOME/.fakelogout\" ]; then . \"$HOME/.fakelogout\"; fi\n"
	zsh := filepath.Join(dir, "zsh")
	if err := os.WriteFile(zsh, []byte(script), 0o700); err != nil { //nolint:gosec // the fake shell
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := os.Link(zsh, filepath.Join(dir, "tcsh")); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := exec.CommandContext(context.Background(), zsh, "-c", "true").Run(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "run the fake shell:", err)
		return 1
	}
	fakeShells = dir
	return m.Run()
}

// service is the environment of a service under launchd.
func service(t *testing.T) []string {
	t.Helper()
	return []string{
		"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "SHELL=/bin/zsh", "USER=someone",
		"XPC_SERVICE_NAME=dev.colony.service", "XPC_FLAGS=0x0", "OSLogRateLimit=64",
	}
}

// login is the login shell of a test: the fake shell named name, zsh when empty, whose startup
// files run rc and whose logout file runs logout; none when shell is "none".
type login struct {
	name, rc, logout string
	// home is the home directory of the user; a new folder when empty.
	home string
}

type fixture struct {
	env  userenv.Environment
	lc   *fxtest.Lifecycle
	logs *syncBuffer
	home string
}

// start starts an Environment of the login shell, never looking in a folder of the machine for
// tools.
func start(t *testing.T, shell login, opts loginshell.Options) fixture {
	t.Helper()
	f := fixture{lc: fxtest.NewLifecycle(t), logs: &syncBuffer{}, home: shell.home}
	if f.home == "" {
		f.home = t.TempDir()
	}
	if opts.Service == nil {
		opts.Service = service(t)
	}
	require.NoError(t, os.WriteFile(filepath.Join(f.home, ".fakerc"), []byte(shell.rc+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(f.home, ".fakelogout"), []byte(shell.logout+"\n"), 0o600))
	if opts.ToolDirs == nil {
		opts.ToolDirs = []string{}
	}
	if opts.Timeout == 0 {
		// A busy Mac never takes that long to run the fake shell: a test of a timeout sets its own.
		opts.Timeout = time.Minute
	}
	user := loginshell.User{Shell: filepath.Join(fakeShells, cmp.Or(shell.name, "zsh")), Home: f.home}
	if shell.name == "none" {
		user.Shell = ""
	}
	opts.User = &user
	f.env = loginshell.NewWithOptions(f.lc, zerolog.New(f.logs), opts)
	f.lc.RequireStart()
	t.Cleanup(func() { f.lc.RequireStop() })
	return f
}

// lookup returns the value of key in env, and whether it is there.
func lookup(env []string, key string) (string, bool) {
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			return v, true
		}
	}
	return "", false
}

func value(t *testing.T, env []string, key string) string {
	t.Helper()
	v, ok := lookup(env, key)
	require.True(t, ok, "%s is in the environment", key)
	return v
}

func TestTheContractOfAnEnvironment(t *testing.T) {
	userenvtest.Run(t, func(t *testing.T) userenv.Environment {
		t.Helper()
		return start(t, login{rc: `export FROM_SHELL=yes`}, loginshell.Options{}).env
	})
}

func TestTheEnvironmentIsTheOneOfTheLoginShellWhateverItsFilesPrint(t *testing.T) {
	args := filepath.Join(t.TempDir(), "args")
	shell := login{rc: `
echo "$@" > ` + args + `
echo "Welcome back. Last login: today"
printf 'a partial line with = and a NUL\000'
echo "a warning" >&2
export PATH="/opt/homebrew/bin:$HOME/go/bin:$PATH"
export LANG=fr_FR.UTF-8
export MULTILINE="first
second"
export EMPTY=
export WITH_EQUALS="a=b=c"
pwd > ` + args + `.pwd
`, logout: `echo "Bye from the logout file"`}

	f := start(t, shell, loginshell.Options{})
	env := f.env.Environ(t.Context())

	assert.Equal(t, "/opt/homebrew/bin:"+value(t, env, "HOME")+"/go/bin:/usr/bin:/bin:/usr/sbin:/sbin", value(t, env, "PATH"))
	assert.Equal(t, "fr_FR.UTF-8", value(t, env, "LANG"))
	assert.Equal(t, "first\nsecond", value(t, env, "MULTILINE"))
	assert.Empty(t, value(t, env, "EMPTY"))
	assert.Equal(t, "a=b=c", value(t, env, "WITH_EQUALS"))
	assert.Equal(t, "someone", value(t, env, "USER"), "the variables of the service stay")
	given, err := os.ReadFile(args)
	require.NoError(t, err)
	assert.Regexp(t, `^-l -i -c `, string(given), "an interactive login shell")
	pwd, err := os.ReadFile(args + ".pwd")
	require.NoError(t, err)
	resolvedHome, err := filepath.EvalSymlinks(f.home)
	require.NoError(t, err)
	assert.Equal(t, resolvedHome, strings.TrimSpace(string(pwd)), "the shell starts in the home directory")
	for _, entry := range env {
		assert.NotContains(t, entry, "Welcome")
		assert.NotContains(t, entry, "Bye")
		assert.NotContains(t, entry, "colony-env-")
	}
	assert.Contains(t, f.logs.String(), `"variables":`)
}

// The commands have the same environment whoever started the service: an agent that started it
// passes its variables (a key it was given) to no command, a caller passing nothing included.
func TestNothingOfWhatStartedTheServiceReachesTheCommands(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	shell := login{rc: `env > ` + seen + `; export FROM_SHELL=yes`}
	svc := append(service(t), "PAYMENTS_TEST_KEY=from-the-agent", "AGENT_SESSION=1", "TMPDIR=/tmp/user",
		"LANG=fr_FR.UTF-8", "SSH_AUTH_SOCK=/agent", "LOGNAME=someone", "COLONY_ROOT=/service/root", "PATH=/agent/bin:/usr/bin")

	f := start(t, shell, loginshell.Options{Service: svc})
	env := f.env.Environ(t.Context())

	for _, key := range []string{"PAYMENTS_TEST_KEY", "AGENT_SESSION", "XPC_SERVICE_NAME"} {
		_, ok := lookup(env, key)
		assert.False(t, ok, "%s of what started the service is left out", key)
	}
	assert.Equal(t, "yes", value(t, env, "FROM_SHELL"))
	assert.Equal(t, "/service/root", value(t, env, "COLONY_ROOT"), "the variables of Colony are the service's")
	assert.Equal(t, f.home, value(t, env, "HOME"), "the home of the record")
	for key, want := range map[string]string{
		"USER": "someone", "LOGNAME": "someone", "TMPDIR": "/tmp/user", "LANG": "fr_FR.UTF-8", "SSH_AUTH_SOCK": "/agent",
	} {
		assert.Equal(t, want, value(t, env, key), "as a terminal gives it: %s", key)
	}
	started := strings.Split(strings.TrimSpace(read(t, seen)), "\n")
	assert.Contains(t, started, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "the shell starts from the system PATH")
	assert.Contains(t, started, "HOME="+f.home)
	assert.Contains(t, started, "SHELL="+filepath.Join(fakeShells, "zsh"))
	for _, entry := range started {
		assert.NotContains(t, entry, "from-the-agent")
		assert.False(t, strings.HasPrefix(entry, "AGENT_SESSION=") || strings.HasPrefix(entry, "COLONY_ROOT="), entry)
	}

	fallback := start(t, login{name: "none"}, loginshell.Options{Service: svc}).env.Environ(t.Context())
	_, ok := lookup(fallback, "PAYMENTS_TEST_KEY")
	assert.False(t, ok, "nor without a shell")
	assert.Equal(t, "/usr/bin:/bin:/usr/sbin:/sbin", value(t, fallback, "PATH"))
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // a file of the test
	require.NoError(t, err)
	return string(data)
}

func TestCshAndTcshAreGivenLoginAloneAndTheirCommandOnStdin(t *testing.T) {
	args := filepath.Join(t.TempDir(), "args")
	shell := login{name: "tcsh", rc: `echo "$@" > ` + args + `; export FROM_SHELL=yes`}

	f := start(t, shell, loginshell.Options{})
	env := f.env.Environ(t.Context())

	given, err := os.ReadFile(args)
	require.NoError(t, err)
	assert.Equal(t, "-l\n", string(given))
	assert.Equal(t, "yes", value(t, env, "FROM_SHELL"))
}

func TestARealTcshReadsItsCshrcAndItsLogin(t *testing.T) {
	const tcsh = "/bin/tcsh"
	if _, err := os.Stat(tcsh); err != nil {
		t.Skip("no tcsh on this machine")
	}
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, ".cshrc"), []byte("setenv FROM_CSHRC yes\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".login"), []byte("echo welcome\nsetenv FROM_LOGIN yes\n"), 0o600))
	lc := fxtest.NewLifecycle(t)
	svc := []string{"HOME=" + home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "USER=someone"}
	env := loginshell.NewWithOptions(lc, zerolog.Nop(), loginshell.Options{
		User: &loginshell.User{Shell: tcsh, Home: home}, Service: svc, ToolDirs: []string{},
	})
	lc.RequireStart()
	t.Cleanup(func() { lc.RequireStop() })

	got := env.Environ(t.Context())

	assert.Equal(t, "yes", value(t, got, "FROM_CSHRC"))
	assert.Equal(t, "yes", value(t, got, "FROM_LOGIN"))
}

func TestTheShellReadsNothingAndKnowsItResolves(t *testing.T) {
	// cat reads stdin to its end: a shell given a terminal or a pipe nobody closes would hang.
	shell := login{rc: `cat; export SAW="$COLONY_RESOLVING_ENVIRONMENT"`}

	f := start(t, shell, loginshell.Options{Timeout: time.Minute})
	env := f.env.Environ(t.Context())

	assert.Equal(t, "1", value(t, env, "SAW"))
	_, kept := lookup(env, loginshell.ResolvingVariable)
	assert.False(t, kept, "the commands never see the variable of the resolution")
}

func TestTheShellHasNoSayOverTheVariablesOfLaunchdAndTheService(t *testing.T) {
	shell := login{rc: `
export XPC_SERVICE_NAME=0 LaunchInstanceID=abc __CFBundleIdentifier=com.apple.Terminal
export COLONY_ROOT=/elsewhere COLONY_LOG_LEVEL=debug
export SSH_AUTH_SOCK=/agent/of/the/shell AWS_PROFILE=work NODE_OPTIONS=--max-old-space-size=4096
cd /`}
	svc := append(service(t), "COLONY_ROOT=/service/root", "SSH_AUTH_SOCK=/launchd/agent")

	f := start(t, shell, loginshell.Options{Service: svc})
	env := f.env.Environ(t.Context())

	for _, key := range []string{
		"XPC_SERVICE_NAME", "XPC_FLAGS", "OSLogRateLimit", "LaunchInstanceID", "__CFBundleIdentifier",
		"COLONY_LOG_LEVEL", "PWD", "OLDPWD", "SHLVL", "_",
	} {
		_, ok := lookup(env, key)
		assert.False(t, ok, "%s is left out", key)
	}
	assert.Equal(t, "/service/root", value(t, env, "COLONY_ROOT"), "the value of the service stays")
	assert.Equal(t, "/agent/of/the/shell", value(t, env, "SSH_AUTH_SOCK"), "the shell wins elsewhere")
	assert.Equal(t, "work", value(t, env, "AWS_PROFILE"))
	assert.Equal(t, "--max-old-space-size=4096", value(t, env, "NODE_OPTIONS"))
}

func TestAShellThatHangsFallsBackOnceItsTimeoutPassesAndIsKilledWithItsChildren(t *testing.T) {
	pids := filepath.Join(t.TempDir(), "pids")
	tools, home := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".local", "bin"), 0o700))
	shell := login{rc: `sleep 60 & echo $$ $! > ` + pids + `; wait`, home: home}

	began := time.Now()
	f := start(t, shell, loginshell.Options{
		Timeout:  1500 * time.Millisecond,
		ToolDirs: []string{tools, "/no/such/folder", "~/.local/bin", "~/missing"},
	})
	env := f.env.Environ(t.Context())

	assert.Less(t, time.Since(began), 30*time.Second)
	assert.Equal(t, tools+":"+filepath.Join(f.home, ".local", "bin")+":/usr/bin:/bin:/usr/sbin:/sbin", value(t, env, "PATH"),
		"the folders of tools that exist come first")
	assert.Equal(t, "someone", value(t, env, "USER"))
	_, ok := lookup(env, "XPC_SERVICE_NAME")
	assert.False(t, ok, "the variables of launchd are left out of the fallback too")
	assert.Contains(t, f.logs.String(), "LOGIN_SHELL_TIMEOUT")
	written, err := os.ReadFile(pids)
	require.NoError(t, err)
	for field := range strings.FieldsSeq(string(written)) {
		pid, err := strconv.Atoi(field)
		require.NoError(t, err)
		assert.Eventually(t, func() bool { return syscall.Kill(pid, 0) != nil }, 30*time.Second, 10*time.Millisecond,
			"process %d is killed", pid)
	}
}

func TestAShellThatPrintsNoEnvironmentFallsBack(t *testing.T) {
	shell := login{rc: `echo "zsh: command not found: nvm"; exit 1`}

	f := start(t, shell, loginshell.Options{})
	env := f.env.Environ(t.Context())

	assert.Equal(t, "/usr/bin:/bin:/usr/sbin:/sbin", value(t, env, "PATH"))
	assert.Contains(t, f.logs.String(), "LOGIN_SHELL_NO_ENVIRONMENT")
}

func TestAShellThatFailsAfterPrintingItsEnvironmentIsTaken(t *testing.T) {
	shell := login{rc: `export FROM_SHELL=yes`, logout: `exit 3`}

	f := start(t, shell, loginshell.Options{})

	assert.Equal(t, "yes", value(t, f.env.Environ(t.Context()), "FROM_SHELL"))
}

func TestWithoutALoginShellTheCommandsRunWithTheEnvironmentOfTheService(t *testing.T) {
	tools := t.TempDir()

	f := start(t, login{name: "none"}, loginshell.Options{ToolDirs: []string{tools}})
	env := f.env.Environ(t.Context())

	assert.Equal(t, tools+":/usr/bin:/bin:/usr/sbin:/sbin", value(t, env, "PATH"))
	assert.Contains(t, f.logs.String(), "names no login shell")
}

func TestACommandThatCannotWaitTakesTheFallback(t *testing.T) {
	shell := login{rc: `sleep 60`}
	f := start(t, shell, loginshell.Options{Timeout: time.Minute})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	env := f.env.Environ(ctx)

	assert.Equal(t, "/usr/bin:/bin:/usr/sbin:/sbin", value(t, env, "PATH"))
}

func TestStoppingKillsTheShellAndLogsNoFailure(t *testing.T) {
	shell := login{rc: `sleep 60`}
	f := start(t, shell, loginshell.Options{Timeout: time.Minute})

	began := time.Now()
	f.lc.RequireStop()

	assert.Less(t, time.Since(began), 30*time.Second)
	assert.NotContains(t, f.logs.String(), "resolve the environment")
	assert.Equal(t, "/usr/bin:/bin:/usr/sbin:/sbin", value(t, f.env.Environ(t.Context()), "PATH"), "a late command falls back")
}

// countingShell is a shell that exports how many times it ran, and runs as each line of runs
// says, the last one again past them: "ok", "fail" or "slow". A slow run waits for the file
// release to appear.
func countingShell(t *testing.T, release string, runs ...string) login {
	t.Helper()
	dir := t.TempDir()
	count := filepath.Join(dir, "count")
	var cases strings.Builder
	for i, run := range runs {
		action := "export RUN=" + strconv.Itoa(i+1)
		switch run {
		case "fail":
			action = "exit 1"
		case "slow":
			action = "while [ ! -e " + release + " ]; do sleep 0.01; done; " + action
		}
		fmt.Fprintf(&cases, "%d) %s ;;\n", i+1, action)
	}
	cases.WriteString("*) export RUN=$n ;;\n")
	return login{rc: `n=$(( $(cat ` + count + ` 2>/dev/null || echo 0) + 1 )); echo $n > ` + count + `
case $n in
` + cases.String() + `esac`}
}

func TestAnEnvironmentServesUntilItsAgeThenIsResolvedAgain(t *testing.T) {
	young := start(t, countingShell(t, "", "ok", "ok"), loginshell.Options{MaxAge: time.Hour})
	assert.Equal(t, "1", value(t, young.env.Environ(t.Context()), "RUN"))
	assert.Equal(t, "1", value(t, young.env.Environ(t.Context()), "RUN"), "young, it is not resolved again")

	old := start(t, countingShell(t, "", "ok", "ok"), loginshell.Options{MaxAge: time.Nanosecond, StaleWait: time.Minute})
	assert.Equal(t, "1", value(t, old.env.Environ(t.Context()), "RUN"))
	assert.Equal(t, "2", value(t, old.env.Environ(t.Context()), "RUN"), "past its age, the next command resolves it again")
}

func TestAFailureKeepsTheLastEnvironment(t *testing.T) {
	f := start(t, countingShell(t, "", "ok", "fail"), loginshell.Options{MaxAge: time.Nanosecond, StaleWait: time.Minute})

	assert.Equal(t, "1", value(t, f.env.Environ(t.Context()), "RUN"))
	assert.Equal(t, "1", value(t, f.env.Environ(t.Context()), "RUN"))
	assert.Contains(t, f.logs.String(), "LOGIN_SHELL_NO_ENVIRONMENT")
}

func TestACommandWaitsBrieflyForASlowShellThenTakesTheLastEnvironment(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	f := start(t, countingShell(t, release, "ok", "slow"), loginshell.Options{
		MaxAge: time.Nanosecond, StaleWait: 50 * time.Millisecond, Timeout: time.Minute,
	})
	assert.Equal(t, "1", value(t, f.env.Environ(t.Context()), "RUN"))

	env := f.env.Environ(t.Context())

	assert.Equal(t, "1", value(t, env, "RUN"), "the command did not wait for the shell, which waits for its release")
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	assert.Eventually(t, func() bool {
		v, _ := lookup(f.env.Environ(t.Context()), "RUN")
		return v != "1"
	}, 30*time.Second, 20*time.Millisecond, "the slow resolution lands for the commands after")
}

func TestTheLogsHoldNoValue(t *testing.T) {
	shell := login{rc: `export A_TOKEN=token-secretvalue PATH="/secret/path:$PATH"`}

	f := start(t, shell, loginshell.Options{})
	f.env.Environ(t.Context())

	assert.NotContains(t, f.logs.String(), "secretvalue")
	assert.NotContains(t, f.logs.String(), "/secret/path")
	assert.NotContains(t, f.logs.String(), "A_TOKEN")
}

func TestBetweenReadsTheEntriesSeparatedByNULs(t *testing.T) {
	env, ok := loginshell.Between([]byte("noise BEGINA=1\x00B=two\nlines\x00not an entry\x00=nokey\x00C=\x00END noise"), "BEGIN", "END")
	require.True(t, ok)
	assert.Equal(t, []string{"A=1", "B=two\nlines", "C="}, env)

	_, ok = loginshell.Between([]byte("BEGINA=1\x00"), "BEGIN", "END")
	assert.False(t, ok, "cut short")
	_, ok = loginshell.Between([]byte("A=1\x00END"), "BEGIN", "END")
	assert.False(t, ok, "no beginning")
	_, ok = loginshell.Between([]byte("BEGINEND"), "BEGIN", "END")
	assert.False(t, ok, "nothing between")
}

func TestMergeOverlaysTheShellOnTheService(t *testing.T) {
	merged := loginshell.Merge(
		[]string{"PATH=/usr/bin", "HOME=/h", "XPC_FLAGS=0x0", "COLONY_ROOT=/c", "malformed"},
		[]string{"PATH=/opt/homebrew/bin:/usr/bin", "LANG=C.UTF-8", "COLONY_ROOT=/other", "_=/usr/bin/env", "=x"},
	)

	assert.Equal(t, []string{"COLONY_ROOT=/c", "HOME=/h", "LANG=C.UTF-8", "PATH=/opt/homebrew/bin:/usr/bin"}, merged)
}

func TestTheRecordGivesTheShellAndTheHome(t *testing.T) {
	assert.Equal(t, loginshell.User{Shell: "/bin/zsh", Home: "/Users/someone"},
		loginshell.UserOfRecord("someone:********:501:20::0:0:Some One:/Users/someone:/bin/zsh\n"))
	assert.Equal(t, loginshell.User{Home: "/Users/someone"},
		loginshell.UserOfRecord("someone:*:501:20::0:0:Some One:/Users/someone:zsh"), "a shell that is no absolute path")
	assert.Equal(t, loginshell.User{}, loginshell.UserOfRecord("not a record"))

	user := loginshell.ReadUser(t.Context())
	assert.NotEmpty(t, user.Home, "the account of the tests has a home in its record")
}

func TestNewReadsTheRecordOfTheAccountWithoutRunningItsShellBeforeStart(t *testing.T) {
	env := loginshell.New(fxtest.NewLifecycle(t), zerolog.Nop())
	assert.NotNil(t, env)
}
