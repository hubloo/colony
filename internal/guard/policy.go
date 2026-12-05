package guard

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// tool judges a program that runs no other: a redirect to a colony command, a heavy tool, or a
// program that writes files.
func (j *judge) tool(name string, args []arg) {
	for _, p := range pendings {
		if p.matches(name, args) {
			if p.on && (p.reads == nil || !p.reads(name, args)) {
				j.refuse(Verdict{Rule: p.rule, Message: p.message, Instead: p.instead})
			}
			return
		}
	}
	for _, f := range families {
		if !slices.Contains(f.programs, name) {
			continue
		}
		call, weight := f.read(name, args)
		switch weight {
		case heavy:
			j.heavy(call)
		case unclear:
			j.unreadable(name + " runs a subcommand the guard cannot read")
		case light:
		}
		return
	}
	if w, ok := writers[name]; ok {
		for _, path := range w(args) {
			j.write(path)
		}
	}
}

// A pending redirect sends what it matches to the colony command it names, once it is on: one
// whose command a version of Colony does not have yet stays off, and what it matches runs as usual.
type pending struct {
	rule string
	on   bool
	// label names what it matches in the instructions of the agents.
	label   string
	matches func(name string, args []arg) bool
	// reads, when set, says whether a call it matches only reads, which runs as usual: a version, a
	// help.
	reads   func(name string, args []arg) bool
	message string
	instead []string
}

var pendings = []pending{
	{
		rule:  RuleDevice,
		on:    true,
		label: "`simctl`, `adb`, `emulator`, `maestro`",
		matches: func(name string, _ []arg) bool {
			return slices.Contains([]string{"simctl", "adb", "emulator", "maestro"}, name)
		},
		reads:   devicesRead,
		message: "the simulators and the emulators are lent by Colony → colony device",
		instead: []string{"colony device"},
	},
	{
		rule:    RuleDevServer,
		on:      true,
		label:   "the dev servers (`pnpm dev`, `npx vite`, `expo start`)",
		matches: devServer,
		reads: func(_ string, args []arg) bool {
			return asksHelp(args) || slices.ContainsFunc(args, func(a arg) bool {
				return a.known && slices.Contains([]string{"--version", "-v", "-V"}, a.text)
			})
		},
		message: "a dev server runs as a process of colony.yaml → colony start <process>",
		instead: []string{"colony start"},
	},
}

// devicesRead says whether a call of a tool of the devices only reads: its version or its help, or
// what a simulator can be made of (simctl list devicetypes, runtimes), never the devices of the Mac.
func devicesRead(name string, args []arg) bool {
	if informational(args, "--version", "-version", "version", "-v", "--help", "-help", "help", "-h") {
		return true
	}
	if name != "simctl" || len(args) == 0 || !args[0].known || args[0].text != "list" {
		return false
	}
	rest := args[1:]
	i := options(rest)
	return i < len(rest) && rest[i].known && slices.Contains([]string{"devicetypes", "runtimes"}, rest[i].text)
}

// devServer says whether a JavaScript tool runs a dev server: a script named dev, start, serve or
// preview (dev:web too), or a server of a framework.
func devServer(name string, args []arg) bool {
	if !slices.Contains(javascript, name) {
		return false
	}
	target, rest, ok := jsTarget(name, args)
	if !ok {
		return false
	}
	script, _, _ := strings.Cut(target, ":")
	if slices.Contains([]string{"dev", "start", "serve", "preview"}, script) {
		return true
	}
	sub := ""
	if i := options(rest); i < len(rest) && rest[i].known {
		sub = rest[i].text
	}
	switch target {
	case "vite":
		return sub == "" || sub == "dev" || sub == "serve"
	case "next", "nuxt", "astro", "remix":
		return sub == "dev" || sub == "start"
	case "expo", "react-native":
		return sub == "start"
	case "webpack", "ng":
		return sub == "serve"
	}
	return false
}

// weight says whether a call of a heavy tool does work worth the queue.
type weight int

const (
	// light runs nothing heavy: a version, a help, a read.
	light weight = iota
	heavy
	// unclear depends on an argument the guard cannot read.
	unclear
)

// heavyCall is a call of a heavy tool.
type heavyCall struct {
	// what names it in a message: go test, make lint.
	what string
	// key is what a run line of colony.yaml is matched on: two calls doing the same work share it.
	key string
	// guess is the word of the vocabulary that usually runs it, or "".
	guess string
}

// A family is a heavy tool, which Colony runs in its queue: the guard refuses it and names the
// colony command that runs it.
type family struct {
	// label names the family in the instructions for agents, in Markdown.
	label    string
	programs []string
	read     func(name string, args []arg) (heavyCall, weight)
}

var families = []family{
	{label: "`make`", programs: []string{"make", "gmake"}, read: readMake},
	{label: "`go build|test|run|generate|vet`", programs: []string{"go"}, read: readGo},
	{label: "`golangci-lint`", programs: []string{"golangci-lint"}, read: readGolangciLint},
	{label: "`pnpm`, `npm`, `yarn`, `npx`, `bun`", programs: javascript, read: readJS},
	{label: "`xcodebuild`", programs: []string{"xcodebuild"}, read: readXcodebuild},
	{label: "`swift build|test|run`", programs: []string{"swift", "swift-build", "swift-test", "swift-run"}, read: readSwift},
	{label: "`cargo`", programs: []string{"cargo"}, read: readCargo},
	{label: "`gradle`, `./gradlew`", programs: []string{"gradle", "gradlew"}, read: readGradle},
	{label: "`docker` (but `ps`, `logs`, `inspect`, `images`)", programs: []string{"docker", "docker-compose"}, read: readDocker},
}

// javascript are the package managers and runners of JavaScript.
var javascript = []string{"pnpm", "npm", "yarn", "npx", "pnpx", "bun", "bunx"}

// informational says whether a call only prints a version or a help.
func informational(args []arg, words ...string) bool {
	return len(args) > 0 && args[0].known && slices.Contains(words, args[0].text)
}

func readMake(name string, args []arg) (heavyCall, weight) {
	if informational(args, "--version", "-v", "--help", "-h") {
		return heavyCall{}, light
	}
	valued := []string{
		"-C", "-f", "-I", "-o", "-W", "--directory", "--file", "--makefile", "--include-dir",
		"--old-file", "--what-if", "--new-file", "--assume-new", "--assume-old",
	}
	target := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case !a.known:
			target = "?"
		case slices.Contains(valued, a.text):
			i++
			continue
		case a.text == "-j" || a.text == "-l":
			if i+1 < len(args) && args[i+1].known && number.MatchString(args[i+1].text) {
				i++
			}
			continue
		case strings.HasPrefix(a.text, "-") || strings.Contains(a.text, "="):
			continue
		default:
			target = a.text
		}
		break
	}
	call := heavyCall{what: name, key: "make"}
	if target != "" {
		call.what += " " + target
		call.key += " " + target
	}
	if slices.Contains(vocabulary, target) {
		call.guess = target
	}
	return call, heavy
}

var number = regexp.MustCompile(`^[0-9]+$`)

// asksHelp says whether arguments ask for the help of a subcommand (go test -h).
func asksHelp(args []arg) bool {
	return slices.ContainsFunc(args, func(a arg) bool {
		return a.known && slices.Contains([]string{"-h", "-help", "--help"}, a.text)
	})
}

// operand returns the first operand of arguments, or "" when there is none or it cannot be read.
func operand(args []arg) string {
	if i := options(args); i < len(args) && args[i].known {
		return args[i].text
	}
	return ""
}

func readGo(_ string, args []arg) (heavyCall, weight) {
	i := options(args, "-C")
	if i >= len(args) {
		return heavyCall{}, light
	}
	if !args[i].known {
		return heavyCall{}, unclear
	}
	sub := args[i].text
	guesses := map[string]string{"build": "build", "test": "test", "vet": "lint", "run": "", "generate": ""}
	guess, ok := guesses[sub]
	if !ok || asksHelp(args[i+1:]) {
		return heavyCall{}, light
	}
	return heavyCall{what: "go " + sub, key: "go " + sub, guess: guess}, heavy
}

func readGolangciLint(_ string, args []arg) (heavyCall, weight) {
	i := options(args, "-c", "--config")
	if i >= len(args) {
		return heavyCall{}, light
	}
	if !args[i].known {
		return heavyCall{}, unclear
	}
	switch sub := args[i].text; sub {
	case "run":
		return heavyCall{what: "golangci-lint run", key: "golangci-lint run", guess: "lint"}, heavy
	case "fmt":
		return heavyCall{what: "golangci-lint fmt", key: "golangci-lint fmt", guess: "format"}, heavy
	default:
		return heavyCall{}, light
	}
}

// jsTarget returns the script or the program a JavaScript tool runs, and its arguments: test of
// pnpm test, npm run test and npx test; install of every install; false when it runs nothing.
func jsTarget(name string, args []arg) (string, []arg, bool) {
	valued := []string{"--filter", "-F", "--dir", "-C", "--prefix", "--cwd", "--workspace"}
	if name == "npm" {
		valued = append(valued, "-w")
	}
	i := options(args, valued...)
	if i >= len(args) {
		if name == "yarn" {
			return "install", nil, true
		}
		return "", nil, false
	}
	if !args[i].known {
		return "?", nil, true
	}
	if slices.Contains([]string{"npx", "pnpx", "bunx"}, name) {
		return args[i].text, args[i+1:], true
	}
	sub, rest := args[i].text, args[i+1:]
	switch sub {
	case "run", "run-script", "exec", "x", "dlx":
		k := options(rest, valued...)
		if k >= len(rest) {
			return "", nil, false
		}
		if !rest[k].known {
			return "?", nil, true
		}
		return rest[k].text, rest[k+1:], true
	case "install", "i", "ci", "add", "remove", "rm", "uninstall", "un", "update", "up", "upgrade",
		"link", "unlink", "prune", "rebuild", "dedupe", "fetch", "import":
		return "install", rest, true
	case "t", "tst":
		return "test", rest, true
	}
	return sub, rest, true
}

// jsReads are the commands of the JavaScript tools that only read.
var jsReads = []string{
	"help", "view", "info", "show", "ls", "list", "ll", "la", "outdated", "why", "explain", "root",
	"bin", "prefix", "search", "whoami",
}

// jsReadsWith says whether a command of a JavaScript tool only reads with its first operand:
// npm config get, npm audit (but audit fix), pnpm store path, bun pm ls.
func jsReadsWith(target, next string) bool {
	switch target {
	case "config":
		return slices.Contains([]string{"get", "list", "ls"}, next)
	case "audit":
		return next != "fix"
	case "store":
		return next == "path"
	case "pm":
		return slices.Contains([]string{"ls", "bin", "hash", "hash-string"}, next)
	}
	return false
}

func readJS(name string, args []arg) (heavyCall, weight) {
	if informational(args, "--version", "-v", "-V", "--help", "-h") {
		return heavyCall{}, light
	}
	target, rest, ok := jsTarget(name, args)
	if !ok || slices.Contains(jsReads, target) || jsReadsWith(target, operand(rest)) {
		return heavyCall{}, light
	}
	if target == "?" {
		return heavyCall{}, unclear
	}
	call := heavyCall{what: name + " " + target, key: "js " + target}
	script, _, _ := strings.Cut(target, ":")
	switch {
	case slices.Contains(vocabulary, target):
		call.guess = target
	case slices.Contains(vocabulary, script):
		call.guess = script
	default:
		call.guess = map[string]string{
			"eslint": "lint", "biome": "lint", "oxlint": "lint", "tsc": "typecheck", "vue-tsc": "typecheck",
			"prettier": "format", "oxfmt": "format", "vitest": "test", "jest": "test", "mocha": "test",
		}[target]
	}
	return call, heavy
}

// xcodebuildReads are the options with which xcodebuild only reads.
var xcodebuildReads = []string{
	"-version", "-showsdks", "-list", "-help", "-usage", "-showBuildSettings", "-showdestinations",
	"-showTestPlans",
}

func readXcodebuild(_ string, args []arg) (heavyCall, weight) {
	action := "build"
	for _, a := range args {
		if !a.known {
			continue
		}
		if slices.Contains(xcodebuildReads, a.text) {
			return heavyCall{}, light
		}
		if slices.Contains([]string{"build", "test", "clean", "archive", "analyze", "build-for-testing", "test-without-building", "docbuild"}, a.text) {
			action = a.text
		}
	}
	guess := map[string]string{
		"build": "build", "build-for-testing": "build", "test": "test", "test-without-building": "test",
		"analyze": "lint",
	}[action]
	return heavyCall{what: "xcodebuild " + action, key: "xcodebuild " + action, guess: guess}, heavy
}

func readSwift(name string, args []arg) (heavyCall, weight) {
	sub, ok := strings.CutPrefix(name, "swift-")
	if !ok {
		i := options(args)
		if i >= len(args) {
			return heavyCall{}, light
		}
		if !args[i].known {
			return heavyCall{}, unclear
		}
		sub = args[i].text
	}
	guess, heavyOne := map[string]string{"build": "build", "test": "test", "run": ""}[sub]
	listing := slices.ContainsFunc(args, func(a arg) bool { return a.known && (a.text == "--list-tests" || a.text == "-l") })
	if !heavyOne || (sub == "test" && listing) || asksHelp(args) {
		return heavyCall{}, light
	}
	return heavyCall{what: "swift " + sub, key: "swift " + sub, guess: guess}, heavy
}

func readCargo(_ string, args []arg) (heavyCall, weight) {
	if informational(args, "--version", "-V", "--help", "-h", "help", "version", "--list") {
		return heavyCall{}, light
	}
	i := 0
	for i < len(args) && args[i].known && (strings.HasPrefix(args[i].text, "-") || strings.HasPrefix(args[i].text, "+")) {
		if slices.Contains([]string{"-Z", "--config", "-C", "--color"}, args[i].text) {
			i++
		}
		i++
	}
	if i >= len(args) {
		return heavyCall{}, light
	}
	if !args[i].known {
		return heavyCall{}, unclear
	}
	sub := args[i].text
	if slices.Contains([]string{"tree", "metadata", "search", "locate-project"}, sub) {
		return heavyCall{}, light
	}
	guess := map[string]string{
		"build": "build", "b": "build", "test": "test", "t": "test", "check": "typecheck", "c": "typecheck",
		"clippy": "lint", "fmt": "format",
	}[sub]
	return heavyCall{what: "cargo " + sub, key: "cargo " + sub, guess: guess}, heavy
}

func readGradle(name string, args []arg) (heavyCall, weight) {
	stops := slices.ContainsFunc(args, func(a arg) bool { return a.known && (a.text == "--stop" || a.text == "--status") })
	if informational(args, "--version", "-v", "--help", "-h", "-?") || stops {
		return heavyCall{}, light
	}
	i := options(args, "-p", "-b", "-c", "-x", "-I", "-g", "--project-dir", "--build-file",
		"--settings-file", "--exclude-task", "--init-script", "--gradle-user-home")
	task := ""
	if i < len(args) {
		task = args[i].text
		if !args[i].known {
			task = "?"
		}
	}
	if slices.Contains([]string{"tasks", "help", "projects"}, task) {
		return heavyCall{}, light
	}
	call := heavyCall{what: name, key: "gradle"}
	if task != "" {
		call.what += " " + task
		call.key += " " + task
	}
	switch {
	case strings.HasPrefix(task, "test"):
		call.guess = "test"
	case task == "build" || strings.HasPrefix(task, "assemble"):
		call.guess = "build"
	case strings.HasPrefix(task, "lint"):
		call.guess = "lint"
	}
	return call, heavy
}

// dockerReads are the commands of docker that only read.
var dockerReads = []string{
	"version", "info", "ps", "images", "logs", "inspect", "top", "stats",
	"compose ps", "compose logs", "compose ls", "compose config", "compose images", "compose top", "compose version",
	"image ls", "image list", "image inspect", "image history",
	"container ls", "container list", "container inspect", "container logs", "container top", "container stats",
	"system df", "system info", "volume ls", "volume list", "volume inspect", "network ls", "network list",
	"network inspect", "context ls", "context list", "context show", "context inspect", "buildx ls", "buildx version",
}

func readDocker(name string, args []arg) (heavyCall, weight) {
	if informational(args, "--version", "-v", "--help", "-h") {
		return heavyCall{}, light
	}
	valued := []string{"-H", "--host", "-c", "--context", "--config", "-l", "--log-level"}
	if name == "docker-compose" {
		args = append([]arg{{text: "compose", known: true}}, args...)
	}
	i := options(args, valued...)
	if i >= len(args) {
		return heavyCall{}, light
	}
	if !args[i].known {
		return heavyCall{}, unclear
	}
	sub := args[i].text
	if slices.Contains([]string{"compose", "image", "container", "system", "volume", "network", "context", "buildx"}, sub) {
		rest := args[i+1:]
		k := options(rest, "-f", "--file", "-p", "--project-name", "--profile", "--env-file", "--project-directory", "--ansi", "--progress")
		if k >= len(rest) {
			return heavyCall{}, light
		}
		if !rest[k].known {
			return heavyCall{}, unclear
		}
		sub += " " + rest[k].text
	}
	if slices.Contains(dockerReads, sub) {
		return heavyCall{}, light
	}
	return heavyCall{what: "docker " + sub, key: "docker " + sub}, heavy
}

// git judges git: the fetches go to colony sync, the stash and the worktrees are refused, and so
// is what points git elsewhere or hides what it runs; the rest, pushes included, runs.
func (j *judge) git(args []arg) {
	i := 0
	for i < len(args) {
		a := args[i]
		if !a.known {
			j.unreadable("git runs a subcommand the guard cannot read")
			return
		}
		if !strings.HasPrefix(a.text, "-") {
			break
		}
		option, value, inline := strings.Cut(a.text, "=")
		valued := slices.Contains([]string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--super-prefix", "--attr-source", "--list-cmds"}, option)
		if valued && !inline {
			if i+1 >= len(args) {
				return
			}
			i++
			if !args[i].known {
				if option == "-c" || option == "--config-env" {
					j.unreadable("git -c sets what the guard cannot read")
					return
				}
				i++
				continue
			}
			value = args[i].text
		}
		switch option {
		case "-c", "--config-env":
			if hidingConfig(value) {
				j.refuse(gitConfig("git " + option + " " + value))
				return
			}
		case "--git-dir", "--work-tree":
			j.refuse(gitEnvironment("git " + option))
			return
		case "--exec-path":
			if inline {
				j.refuse(gitConfig("git --exec-path=" + value))
				return
			}
		}
		i++
	}
	if i >= len(args) {
		return
	}
	sub, rest := args[i].text, args[i+1:]
	switch sub {
	case "fetch", "pull":
		j.refuse(gitSync("git " + sub))
	case "remote":
		if operand(rest) == "update" {
			j.refuse(gitSync("git remote update"))
		}
	case "rebase":
		j.rebase(rest)
	case "bisect":
		if k := options(rest); k < len(rest) && rest[k].known && rest[k].text == "run" {
			j.run(rest[k+1:], nil)
		}
	case "submodule":
		for k, a := range rest {
			if a.known && a.text == "foreach" {
				m := options(rest[k+1:])
				j.commandLine(rest[k+1+m:], "git submodule foreach")
				break
			}
		}
	case "stash":
		j.refuse(Verdict{
			Rule: RuleGitStash,
			Message: "the stash is shared by every environment of this repository, which would take each other's: " +
				"commit your work in progress instead (git commit -m wip), and reword or squash it later",
		})
	case "worktree":
		if i+1 < len(args) && args[i+1].known && args[i+1].text == "list" {
			return
		}
		j.refuse(Verdict{
			Rule:    RuleGitWorktree,
			Message: "your environment is a worktree of its own, and Colony makes the others → colony env new",
			Instead: []string{"colony env new"},
		})
	}
}

// gitSync refuses what fetches into the clone every environment shares.
func gitSync(what string) Verdict {
	return Verdict{
		Rule: RuleGitSync,
		Message: what + " is done by Colony, which fetches the clone every environment of this repository shares, " +
			"one fetch at a time → colony sync, then git rebase onto the default branch of origin",
		Instead: []string{"colony sync"},
	}
}

// rebase judges the commands git rebase --exec runs after each commit.
func (j *judge) rebase(args []arg) {
	for k := 0; k < len(args); k++ {
		a := args[k]
		if !a.known {
			continue
		}
		switch {
		case a.text == "-x" || a.text == "--exec":
			if k+1 < len(args) {
				k++
				j.commandLine(args[k:k+1], "git rebase --exec")
			}
		case strings.HasPrefix(a.text, "--exec="):
			j.inner(strings.TrimPrefix(a.text, "--exec="))
		case strings.HasPrefix(a.text, "-x"):
			j.inner(strings.TrimPrefix(a.text, "-x"))
		}
	}
}

// hidingConfig says whether a configuration given to git for one command may hide what it runs:
// an alias, or a file of configuration to include.
func hidingConfig(setting string) bool {
	key, _, _ := strings.Cut(strings.ToLower(setting), "=")
	return strings.HasPrefix(key, "alias.") || key == "include.path" || strings.HasPrefix(key, "includeif.")
}

func gitConfig(what string) Verdict {
	return Verdict{
		Rule: RuleGitConfig,
		Message: fmt.Sprintf("%s gives git a configuration of its own, which may hide what it runs (an alias, an include): "+
			"write the git command itself", what),
	}
}

func gitEnvironment(what string) Verdict {
	return Verdict{
		Rule: RuleGitEnvironment,
		Message: fmt.Sprintf("%s points git away from the worktree of your environment, maybe at the clone every environment "+
			"shares: run git in your worktree as it is", what),
	}
}

// variable judges a variable the command sets for git, and its value when the guard reads it.
// Turning the configuration of git off (GIT_CONFIG_NOSYSTEM, GIT_CONFIG_GLOBAL=/dev/null) hides
// nothing.
func (j *judge) variable(name, value string) {
	switch {
	case name == "GIT_CONFIG_NOSYSTEM",
		(name == "GIT_CONFIG_GLOBAL" || name == "GIT_CONFIG_SYSTEM") && value == "/dev/null":
	case slices.Contains([]string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	}, name):
		j.refuse(gitEnvironment(name))
	case strings.HasPrefix(name, "GIT_CONFIG") || name == "GIT_EXEC_PATH":
		j.refuse(gitConfig(name))
	}
}

// writers are the programs that write the files their arguments name, and which of them.
var writers = map[string]func(args []arg) []string{
	"tee": operands, "rm": operands, "rmdir": operands, "touch": operands, "mkdir": operands,
	"chmod": operands, "chown": operands, "truncate": operands, "unlink": operands,
	"cp": last, "mv": last, "ln": last, "install": last, "rsync": last, "ditto": last,
	"sed": inPlace, "perl": inPlace,
}

// operands are the arguments that are not options.
func operands(args []arg) []string {
	var out []string
	for _, a := range args {
		if a.known && !strings.HasPrefix(a.text, "-") {
			out = append(out, a.text)
		}
	}
	return out
}

// last is the destination of a copy: its last operand.
func last(args []arg) []string {
	all := operands(args)
	if len(all) == 0 {
		return nil
	}
	return all[len(all)-1:]
}

// inPlace are the files sed -i and perl -i edit.
func inPlace(args []arg) []string {
	for _, a := range args {
		if a.known && (a.text == "--in-place" || (strings.HasPrefix(a.text, "-") && !strings.HasPrefix(a.text, "--") && strings.Contains(a.text, "i"))) {
			return operands(args)
		}
	}
	return nil
}

// redirections are the redirections that write a file.
var redirections = []syntax.RedirOperator{
	syntax.RdrOut, syntax.AppOut, syntax.RdrInOut, syntax.DplOut, syntax.RdrClob, syntax.AppClob,
	syntax.RdrAll, syntax.RdrAllClob, syntax.AppAll, syntax.AppAllClob,
}

// descriptor matches the word of >&2 or >&-, which names a descriptor rather than a file.
var descriptor = regexp.MustCompile(`^([0-9]+-?|-)$`)

// redirect judges the file a redirection writes, >&file included.
func (j *judge) redirect(r *syntax.Redirect) {
	if !slices.Contains(redirections, r.Op) {
		return
	}
	fields, ok := j.fields(r.Word)
	if !ok || len(fields) != 1 {
		return
	}
	if r.Op == syntax.DplOut && descriptor.MatchString(fields[0]) {
		return
	}
	j.write(fields[0])
}

// write judges a file the command writes: under the root of Colony, only in the environments the
// command works in.
func (j *judge) write(path string) {
	for _, file := range j.resolve(path) {
		if !within(j.roots, file) {
			continue
		}
		if env := environment(j.roots, file); env != "" && j.own[env] {
			continue
		}
		j.refuse(Verdict{
			Rule: RuleSharedFolder,
			Message: fmt.Sprintf("%s is shared by the environments of Colony (the clone, base/, the other environments): "+
				"write in the worktree of your environment", path),
		})
		return
	}
}
