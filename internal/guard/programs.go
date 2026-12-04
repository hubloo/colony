package guard

import (
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// program judges one program and its arguments. It returns the command a prefix runs in turn, or
// done once there is nothing more to judge.
func (j *judge) program(name string, args []arg, s *syntax.Stmt) (next []arg, done bool) {
	if p, ok := prefixes[name]; ok {
		return p.command(args), false
	}
	switch name {
	case "env":
		return j.env(args), false
	case "xargs":
		return j.xargs(args), false
	case "go":
		if tool, ok := goTool(args); ok {
			return tool, false
		}
	case "rtk":
		return j.rtk(args), false
	case "mise":
		return j.mise(args), false
	case "direnv":
		return direnv(args), false
	case "node":
		return node(args), false
	case "tmux":
		j.tmux(args)
		return nil, true
	case "bash", "sh", "zsh", "dash", "ksh", "mksh", "fish":
		j.shell(args, s)
		return nil, true
	case "eval":
		j.eval(args)
		return nil, true
	case "source", ".":
		if len(args) > 0 {
			j.scriptFile(args[0], s)
		}
		return nil, true
	case "trap":
		j.trap(args)
		return nil, true
	case "alias":
		j.alias(args)
		return nil, true
	case "watch":
		j.watch(args)
		return nil, true
	case "find":
		j.find(args)
		return nil, true
	case "git":
		j.git(args)
		return nil, true
	}
	j.tool(name, args)
	return nil, true
}

// A prefix runs the command that follows its options: the guard judges that command.
type prefix struct {
	// valued are the options that take the next argument as their value.
	valued []string
	// lookup are the options with which it runs nothing (command -v), and lookupLetters the
	// letters that do the same within a group of short options (command -pv).
	lookup        []string
	lookupLetters string
	// operands is how many operands of its own come before the command (the duration of timeout).
	operands int
}

var prefixes = map[string]prefix{
	"command":    {lookup: []string{"-v", "-V"}, lookupLetters: "vV"},
	"corepack":   {},
	"builtin":    {},
	"exec":       {valued: []string{"-a"}},
	"nohup":      {},
	"nice":       {valued: []string{"-n"}},
	"time":       {valued: []string{"-o"}},
	"timeout":    {valued: []string{"-s", "-k", "--signal", "--kill-after"}, operands: 1},
	"gtimeout":   {valued: []string{"-s", "-k", "--signal", "--kill-after"}, operands: 1},
	"caffeinate": {valued: []string{"-t", "-w"}},
	"arch":       {valued: []string{"-arch", "-e", "-d"}},
	"sudo":       {valued: []string{"-u", "-g", "-h", "-p", "-C", "-D", "-r", "-t", "-U", "-T"}},
	"doas":       {valued: []string{"-u", "-C"}},
	"stdbuf":     {valued: []string{"-i", "-o", "-e"}},
	"unbuffer":   {},
	"chronic":    {},
	"noglob":     {},
	"nocorrect":  {},
	"-":          {},
	"script":     {valued: []string{"-t", "-F", "-T"}, operands: 1},
	"xcrun": {
		valued: []string{"--sdk", "-sdk", "--toolchain", "-toolchain"},
		lookup: []string{
			"-f", "--find", "--show-sdk-path", "--show-sdk-version", "--show-sdk-build-version",
			"--show-sdk-platform-path", "--show-sdk-platform-version", "--show-toolchain-path",
			"--version", "-h", "--help",
		},
	},
}

// command returns the command a prefix runs, or none.
func (p prefix) command(args []arg) []arg {
	i := 0
	for i < len(args) {
		a := args[i]
		if !a.known {
			break
		}
		if a.text == "--" {
			i++
			break
		}
		if slices.Contains(p.lookup, a.text) ||
			(p.lookupLetters != "" && !strings.HasPrefix(a.text, "--") && strings.ContainsAny(strings.TrimPrefix(a.text, "-"), p.lookupLetters)) {
			return nil
		}
		if !strings.HasPrefix(a.text, "-") || a.text == "-" {
			break
		}
		if slices.Contains(p.valued, a.text) {
			i++
		}
		i++
	}
	i += p.operands
	if i >= len(args) {
		return nil
	}
	return args[i:]
}

// options skips the options of a program, and the values of those in valued; it returns the
// index of its first operand, or len(args).
func options(args []arg, valued ...string) int {
	i := 0
	for i < len(args) {
		a := args[i]
		if !a.known || !strings.HasPrefix(a.text, "-") || a.text == "-" {
			return i
		}
		if a.text == "--" {
			return i + 1
		}
		if slices.Contains(valued, a.text) {
			i++
		}
		i++
	}
	return i
}

// env runs a command with the variables it sets: the variables are judged, then the command.
func (j *judge) env(args []arg) []arg {
	i := 0
	for i < len(args) {
		a := args[i]
		if !a.known {
			return args[i:]
		}
		switch {
		case a.text == "--":
			i++
		case a.text == "-S" || a.text == "--split-string":
			if i+1 >= len(args) {
				return nil
			}
			j.commandLine(args[i+1:], "env -S")
			return nil
		case strings.HasPrefix(a.text, "--split-string="):
			j.commandLine(append([]arg{{text: strings.TrimPrefix(a.text, "--split-string="), known: true}}, args[i+1:]...), "env -S")
			return nil
		case slices.Contains([]string{"-u", "-C", "-P", "--unset", "--chdir"}, a.text):
			i += 2
			continue
		case strings.HasPrefix(a.text, "-"):
			i++
			continue
		case strings.Contains(a.text, "="):
			n, value, _ := strings.Cut(a.text, "=")
			j.variable(n, value)
			i++
			continue
		}
		break
	}
	if i >= len(args) {
		return nil
	}
	return args[i:]
}

// xargs runs a command on the items of its input: the command is judged, unless it is the item
// itself, which the guard cannot read.
func (j *judge) xargs(args []arg) []arg {
	replace := ""
	i := 0
	for i < len(args) {
		a := args[i]
		if !a.known || !strings.HasPrefix(a.text, "-") {
			break
		}
		switch {
		case a.text == "--":
			i++
		case slices.Contains([]string{"-I", "-J"}, a.text):
			if i+1 < len(args) {
				replace = args[i+1].text
			}
			i += 2
			continue
		case strings.HasPrefix(a.text, "-I") || strings.HasPrefix(a.text, "-J"):
			replace = a.text[2:]
			i++
			continue
		case slices.Contains([]string{"-L", "-n", "-P", "-s", "-E", "-d", "-a", "-R", "-S"}, a.text):
			i += 2
			continue
		case strings.HasPrefix(a.text, "-i"):
			replace = strings.TrimPrefix(a.text, "-i")
			if replace == "" {
				replace = "{}"
			}
			i++
			continue
		default:
			i++
			continue
		}
		break
	}
	return placeholders(args[i:], replace)
}

// placeholders makes unknown the arguments a program fills in itself: the items of xargs -I, the
// files of find -exec.
func placeholders(args []arg, placeholder string) []arg {
	if placeholder == "" {
		return args
	}
	out := slices.Clone(args)
	for i, a := range out {
		if a.known && strings.Contains(a.text, placeholder) {
			out[i] = arg{}
		}
	}
	return out
}

// goTool returns the tool go tool runs (go tool golangci-lint runs golangci-lint).
func goTool(args []arg) ([]arg, bool) {
	i := options(args, "-C")
	if i >= len(args) || !args[i].known || args[i].text != "tool" {
		return nil, false
	}
	rest := args[i+1:]
	k := options(rest, "-modfile")
	if k >= len(rest) {
		return nil, false
	}
	return rest[k:], true
}

// rtk runs the command it is given (rtk go test, rtk proxy make, rtk run 'make').
func (j *judge) rtk(args []arg) []arg {
	i := options(args)
	if i >= len(args) {
		return nil
	}
	if !args[i].known {
		return args[i:]
	}
	switch args[i].text {
	case "proxy", "err", "test", "summary":
		return args[i+1:]
	case "run":
		j.commandLine(args[i+1:], "rtk run")
		return nil
	}
	return args[i:]
}

// commandLine judges arguments a program joins into a command line and gives a shell.
func (j *judge) commandLine(args []arg, what string) {
	texts := make([]string, 0, len(args))
	for _, a := range args {
		text, ok := a.commandText()
		if !ok {
			j.unreadable(what + " runs a command line the guard cannot read")
			return
		}
		texts = append(texts, text)
	}
	if len(texts) > 0 {
		j.inner(strings.Join(texts, " "))
	}
}

// commandText is an argument as a shell reads it again as a command line.
func (a arg) commandText() (string, bool) {
	if a.known {
		return a.text, true
	}
	return a.line, a.line != ""
}

// shell judges what a shell runs: the command line of -c, its input (a here-document, a pipe), or
// a script, which runs as any script does.
func (j *judge) shell(args []arg, s *syntax.Stmt) {
	// command is -c: the first operand is the command line; input is -s: the commands come from
	// the input, and the operands are only arguments.
	command, input := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !a.known {
			switch {
			case command && a.line != "":
				j.inner(a.line)
			case input && !command:
				j.stdin(s)
			case command || a.tail == "":
				j.unreadable("a shell runs what the guard cannot read")
			default:
				j.run(args[i:], nil)
			}
			return
		}
		t := a.text
		switch {
		case t == "--" || t == "-":
			if i+1 < len(args) && !input {
				j.shellOperand(args[i+1:], command, s)
				return
			}
			if !command {
				j.stdin(s)
				return
			}
		case slices.Contains([]string{"-o", "+o", "-O", "+O", "--rcfile", "--init-file"}, t):
			i++
		case strings.HasPrefix(t, "--"):
		case strings.HasPrefix(t, "-") || strings.HasPrefix(t, "+"):
			command = command || (t[0] == '-' && strings.ContainsRune(t[1:], 'c'))
			input = input || (t[0] == '-' && strings.ContainsRune(t[1:], 's'))
		default:
			if input && !command {
				j.stdin(s)
				return
			}
			j.shellOperand(args[i:], command, s)
			return
		}
	}
	if command {
		// The command line comes from elsewhere: the items of xargs, the files of find.
		j.unreadable("a shell runs a command line it is given elsewhere")
		return
	}
	j.stdin(s)
}

// shellOperand judges the first operand of a shell and what follows it: the command line of -c,
// or a script, which runs as the program it is (sh ./gradlew build runs gradlew).
func (j *judge) shellOperand(args []arg, command bool, s *syntax.Stmt) {
	if command {
		j.commandLine(args[:1], "a shell")
		return
	}
	if j.scriptFile(args[0], s) {
		j.run(args, nil)
	}
}

// scriptFile judges a script a shell runs or sources: a file runs as any script does, but one
// that is the input of the shell or a substitution is judged as what it holds. It says whether
// the script is a file.
func (j *judge) scriptFile(a arg, s *syntax.Stmt) bool {
	switch {
	case !a.known:
		if a.tail == "" {
			j.unreadable("a shell runs a script the guard cannot name")
			return false
		}
	case a.text == "/dev/stdin" || a.text == "-":
		j.stdin(s)
		return false
	case strings.HasPrefix(a.text, "/dev/fd/"):
		j.unreadable("a shell runs what a substitution or a descriptor holds")
		return false
	}
	return true
}

// stdin judges the commands a shell reads from its input: a here-document or a here-string is
// judged, a pipe or a descriptor cannot be, and a file is a script.
func (j *judge) stdin(s *syntax.Stmt) {
	if s == nil {
		return
	}
	for _, r := range s.Redirs {
		switch r.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			if text, ok := j.lineText(r.Hdoc, expand.Document); ok {
				j.inner(text)
			} else {
				j.unreadable("a shell runs a here-document the guard cannot read")
			}
			return
		case syntax.WordHdoc:
			if text, ok := j.lineText(r.Word, expand.Literal); ok {
				j.inner(text)
			} else {
				j.unreadable("a shell runs a here-string the guard cannot read")
			}
			return
		case syntax.RdrIn:
			if fields, ok := j.fields(r.Word); ok && len(fields) == 1 {
				j.scriptFile(arg{text: fields[0], known: true}, nil)
			} else {
				j.unreadable("a shell runs a file the guard cannot name")
			}
			return
		case syntax.DplIn:
			j.unreadable("a shell runs what a descriptor holds")
			return
		case syntax.RdrOut, syntax.AppOut, syntax.RdrInOut, syntax.DplOut, syntax.RdrClob, syntax.AppClob,
			syntax.RdrAll, syntax.RdrAllClob, syntax.AppAll, syntax.AppAllClob:
		}
	}
	if j.piped[s] {
		j.unreadable("a shell runs what a pipe gives it")
	}
}

// eval runs its arguments as a command line, in the same shell. The output of a program that
// sets up the environment of a shell (eval "$(brew shellenv)") is not judged: it only sets
// variables.
func (j *judge) eval(args []arg) {
	if len(args) == 1 && args[0].subst != nil && j.setsUpTheShell(args[0].subst) {
		return
	}
	j.commandLine(args, "eval")
}

// shellSetups are the programs whose output sets up the environment of a shell, and the
// subcommands that print it; none when any does.
var shellSetups = map[string][]string{
	"brew": {"shellenv"}, "ssh-agent": nil, "direnv": {"export", "hook"}, "pyenv": {"init"},
	"rbenv": {"init"}, "nodenv": {"init"}, "goenv": {"init"}, "mise": {"activate", "env", "hook-env"},
	"fnm": {"env"}, "opam": {"env"}, "zoxide": {"init"}, "starship": {"init"},
}

// setsUpTheShell says whether a substitution only runs a program that prints the setup of a shell.
func (j *judge) setsUpTheShell(subst *syntax.CmdSubst) bool {
	if len(subst.Stmts) != 1 {
		return false
	}
	call, ok := subst.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	argv := j.args(call.Args)
	name, ok := program(argv[0])
	if !ok {
		return false
	}
	subs, setup := shellSetups[name]
	return setup && (subs == nil || slices.Contains(subs, operand(argv[1:])))
}

// trap runs its action later: the action is judged as a command line.
func (j *judge) trap(args []arg) {
	if len(args) > 0 && args[0].known && args[0].text == "--" {
		args = args[1:]
	}
	if len(args) < 2 {
		return
	}
	action := args[0]
	if action.known && (action.text == "-" || strings.HasPrefix(action.text, "-")) {
		return
	}
	j.commandLine(args[:1], "trap")
}

// alias defines words that run their value: each value is judged as a command line.
func (j *judge) alias(args []arg) {
	for _, a := range args {
		text, ok := a.commandText()
		if !ok {
			j.unreadable("alias defines what the guard cannot read")
			return
		}
		if _, value, ok := strings.Cut(text, "="); ok {
			j.inner(value)
		}
	}
}

// watch runs its arguments again and again, joined into a command line for a shell, or as a
// program with -x.
func (j *judge) watch(args []arg) {
	i := 0
	direct := false
	for i < len(args) && args[i].known && strings.HasPrefix(args[i].text, "-") {
		switch args[i].text {
		case "-n", "--interval", "-q", "--equexit":
			i++
		case "-x", "--exec":
			direct = true
		}
		i++
	}
	if direct {
		j.run(args[i:], nil)
		return
	}
	j.commandLine(args[i:], "watch")
}

// find lists files; the commands of its -exec, -execdir, -ok and -okdir are judged.
func (j *judge) find(args []arg) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !a.known || !slices.Contains([]string{"-exec", "-execdir", "-ok", "-okdir"}, a.text) {
			continue
		}
		end := i + 1
		for end < len(args) && (!args[end].known || (args[end].text != ";" && args[end].text != "+")) {
			end++
		}
		j.run(placeholders(args[i+1:end], "{}"), nil)
		if j.stopped() {
			return
		}
		i = end
	}
}

// mise exec runs a command with the tools it pins: what follows -- , or the command line of -c.
func (j *judge) mise(args []arg) []arg {
	i := options(args)
	if i >= len(args) || !args[i].known || (args[i].text != "exec" && args[i].text != "x") {
		return nil
	}
	rest := args[i+1:]
	for k, a := range rest {
		switch {
		case !a.known:
		case a.text == "--":
			return rest[k+1:]
		case (a.text == "-c" || a.text == "--command") && k+1 < len(rest):
			j.commandLine(rest[k+1:k+2], "mise exec -c")
			return nil
		}
	}
	return nil
}

// direnv exec runs a command with the environment of a folder.
func direnv(args []arg) []arg {
	i := options(args)
	if i+1 >= len(args) || !args[i].known || args[i].text != "exec" {
		return nil
	}
	return args[i+2:]
}

// node runs a script: one of node_modules/.bin runs as the package manager would run it.
func node(args []arg) []arg {
	i := options(args, "-r", "--require", "--import", "--loader", "-e", "--eval", "-p", "--print")
	if i >= len(args) {
		return nil
	}
	if bin, ok := packageBinary(args[i]); ok {
		return append([]arg{{text: "npx", known: true}, {text: bin, known: true}}, args[i+1:]...)
	}
	return nil
}

// tmux runs the command line of a new session, window or pane, and types the keys of send-keys
// into a shell: each is judged as a command line.
func (j *judge) tmux(args []arg) {
	i := options(args, "-L", "-S", "-f", "-c", "-T")
	if i >= len(args) || !args[i].known {
		return
	}
	sub, rest := args[i].text, args[i+1:]
	valued := []string{"-s", "-n", "-c", "-t", "-x", "-y", "-e", "-F", "-f", "-l", "-p", "-N", "-X"}
	switch sub {
	case "new-session", "new", "new-window", "neww", "split-window", "splitw", "respawn-pane", "respawnp",
		"respawn-window", "respawnw":
		k := options(rest, valued...)
		j.commandLine(rest[k:], "tmux "+sub)
	case "send-keys", "send":
		k := options(rest, valued...)
		var keys strings.Builder
		for _, a := range rest[k:] {
			text, ok := a.commandText()
			if !ok {
				j.unreadable("tmux send-keys types what the guard cannot read")
				return
			}
			switch {
			case text == "Space":
				keys.WriteString(" ")
			case slices.Contains(tmuxKeys, text):
				keys.WriteString("\n")
			default:
				keys.WriteString(text)
			}
		}
		j.inner(keys.String())
	}
}

// tmuxKeys are the names of the keys of tmux that end or cut a line typed into a shell.
var tmuxKeys = []string{"Enter", "C-m", "C-j", "KPEnter", "C-c", "C-d", "C-z", "C-u", "Escape"}
