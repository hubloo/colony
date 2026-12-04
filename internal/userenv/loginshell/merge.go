package loginshell

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// launchdVariables describe the job launchd runs, the service, and not the user: a command that
// kept them would take itself for that job. They are dropped whatever gives them.
var launchdVariables = []string{
	"XPC_SERVICE_NAME", "XPC_FLAGS", "OSLogRateLimit", "LaunchInstanceID", "__CFBundleIdentifier",
}

// shellRunVariables describe the run of the shell that printed its environment, not the user:
// its folder, its depth and its last command.
var shellRunVariables = []string{"PWD", "OLDPWD", "SHLVL", "_"}

// servicePrefixes name the variables whose value the service decides: its own configuration. A
// shell that exported them would move the root of the service under its commands: the shell has
// no say over them, and the values of the service stay.
var servicePrefixes = []string{"COLONY_"}

// systemPath is the PATH a login shell starts from, as login(1) gives it.
const systemPath = "/usr/bin:/bin:/usr/sbin:/sbin"

// startVariables are the variables of the service a login shell starts from, as a terminal gives
// them: who the user is, their temporary folder, their language and their agent of SSH.
var startVariables = []string{"USER", "LOGNAME", "TMPDIR", "LANG", "SSH_AUTH_SOCK"}

// start is the environment the login shell of user starts from, whoever started the service: the
// home and the shell of their record, the system PATH, and startVariables. Nothing else the
// service was given reaches the commands: what an agent that started it exported (a key it was
// passed) would reach every command, the commands of callers that pass nothing included.
func start(service []string, user User) []string {
	env := []string{"PATH=" + systemPath}
	if user.Home != "" {
		env = append(env, "HOME="+user.Home)
	}
	if user.Shell != "" {
		env = append(env, "SHELL="+user.Shell)
	}
	for _, entry := range service {
		if key, _, ok := strings.Cut(entry, "="); ok && slices.Contains(startVariables, key) {
			env = append(env, entry)
		}
	}
	return env
}

// base is what the environment of the commands is made over: start, and the variables of Colony
// the service has (COLONY_…), its root among them.
func base(service []string, user User) []string {
	env := start(service, user)
	for _, entry := range service {
		if key, _, ok := strings.Cut(entry, "="); ok && hasAnyPrefix(key, servicePrefixes) {
			env = append(env, entry)
		}
	}
	return env
}

// merge returns the environment of the commands: base, overlaid with what the shell exported but
// for the variables the shell has no say over, without the variables of launchd, sorted.
func merge(service, shell []string) []string {
	vars := make(map[string]string, len(service)+len(shell))
	for _, entry := range service {
		if key, value, ok := strings.Cut(entry, "="); ok && key != "" && !slices.Contains(launchdVariables, key) {
			vars[key] = value
		}
	}
	for _, entry := range shell {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" || slices.Contains(launchdVariables, key) || slices.Contains(shellRunVariables, key) ||
			hasAnyPrefix(key, servicePrefixes) {
			continue
		}
		vars[key] = value
	}
	env := make([]string, 0, len(vars))
	for key, value := range vars {
		env = append(env, key+"="+value)
	}
	slices.Sort(env)
	return env
}

// withToolDirs puts the folders of dirs that exist first in the PATH of env, ahead of those it
// held, each once. A folder under ~/ is left out without a home directory.
func withToolDirs(env []string, home string, dirs []string) []string {
	var path []string
	for _, dir := range dirs {
		if rest, ok := strings.CutPrefix(dir, "~/"); ok {
			if home == "" {
				continue
			}
			dir = filepath.Join(home, rest)
		}
		if info, err := os.Stat(dir); err == nil && info.IsDir() && !slices.Contains(path, dir) {
			path = append(path, dir)
		}
	}
	at := slices.IndexFunc(env, func(entry string) bool { return strings.HasPrefix(entry, "PATH=") })
	if at >= 0 {
		for dir := range strings.SplitSeq(strings.TrimPrefix(env[at], "PATH="), string(os.PathListSeparator)) {
			if dir != "" && !slices.Contains(path, dir) {
				path = append(path, dir)
			}
		}
		env = slices.Delete(env, at, at+1)
	}
	if len(path) == 0 {
		return env
	}
	env = append(env, "PATH="+strings.Join(path, string(os.PathListSeparator)))
	slices.Sort(env)
	return env
}

func hasAnyPrefix(key string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(key, prefix) })
}
