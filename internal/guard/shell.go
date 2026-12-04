package guard

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// The bounds of what the guard follows: past them, it refuses rather than guess.
const (
	// maxDepth is how deep commands may nest in one another (bash -c 'eval "sh -c …"').
	maxDepth = 8
	// maxPrefixes is how many prefixes may run one another (sudo nice timeout 5 …).
	maxPrefixes = 16
	// maxDirs is how many folders the guard follows a command into.
	maxDirs = 32
)

// errUnknown stands for a value the guard cannot read: the output of a command substitution.
var errUnknown = errors.New("unknown value")

// judge reads one command line, the way the shell would run it, and keeps the first refusal.
type judge struct {
	context Context
	roots   []string
	vars    *variables
	// dirs are the folders the command may run in: the one it starts in, and those it changes to.
	dirs []string
	// environments are the environments of those folders: the guard judges only when there is one.
	environments map[string]bool
	// own is the environment the command works in: the one it starts in, or else those it changes
	// to. It writes there only, of all that is under the root.
	own map[string]bool
	// piped are the statements that read the output of a pipe.
	piped map[*syntax.Stmt]bool
	depth int
	// collect reads a run line of colony.yaml: it notes the heavy calls rather than refuse them.
	collect bool
	calls   []heavyCall
	refusal *Verdict
}

func newJudge(c Context) *judge {
	j := &judge{
		context:      c,
		roots:        roots(c.Root),
		vars:         newVariables(),
		environments: map[string]bool{},
		own:          map[string]bool{},
		piped:        map[*syntax.Stmt]bool{},
	}
	j.addDir(c.Dir)
	if env := environment(j.roots, c.Dir); env != "" {
		j.own[env] = true
	}
	return j
}

// child judges a command line the command runs itself (bash -c, eval): it runs where its parent
// does, knows what its parent assigned, and is judged in the same environments.
func (j *judge) child() *judge {
	return &judge{
		context:      j.context,
		roots:        j.roots,
		vars:         j.vars.clone(),
		dirs:         slices.Clone(j.dirs),
		environments: maps.Clone(j.environments),
		own:          maps.Clone(j.own),
		piped:        map[*syntax.Stmt]bool{},
		depth:        j.depth + 1,
		collect:      j.collect,
	}
}

// parse reads a command line as bash, then as zsh, the shells agents run their commands in.
func parse(command string) (*syntax.File, error) {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err == nil {
		return file, nil
	}
	if zsh, zshErr := syntax.NewParser(syntax.Variant(syntax.LangZsh)).Parse(strings.NewReader(command), ""); zshErr == nil {
		return zsh, nil
	}
	return nil, fmt.Errorf("parse: %w", err)
}

// script judges a command line.
func (j *judge) script(command string) {
	file, err := parse(command)
	if err != nil {
		j.refuse(Verdict{
			Rule:    RuleSyntax,
			Message: fmt.Sprintf("the guard cannot read this command as the shell would (%v): write it plainly", err),
		})
		return
	}
	j.vars.collect(file)
	j.directories(file)
	if len(j.own) == 0 {
		maps.Copy(j.own, j.environments)
	}
	j.walk(file)
}

// inner judges a command line the command runs itself.
func (j *judge) inner(command string) {
	if j.depth >= maxDepth {
		j.unreadable("commands nested this deep in one another")
		return
	}
	child := j.child()
	child.script(command)
	j.calls = append(j.calls, child.calls...)
	if j.refusal == nil && child.refusal != nil {
		j.refusal = child.refusal
	}
}

// refuse keeps the first refusal, in an environment only.
func (j *judge) refuse(v Verdict) {
	if j.collect || j.refusal != nil || len(j.environments) == 0 {
		return
	}
	j.refusal = &v
}

func (j *judge) unreadable(what string) {
	j.refuse(Verdict{
		Rule:    RuleUnreadable,
		Message: fmt.Sprintf("the guard cannot tell what runs: %s; write the command plainly", what),
	})
}

func (j *judge) stopped() bool {
	return j.refusal != nil
}

// walk judges every statement of a command line: in lists and pipelines, subshells, blocks,
// loops, conditions, function bodies, substitutions and here-documents alike.
func (j *judge) walk(file *syntax.File) {
	syntax.Walk(file, func(node syntax.Node) bool {
		if j.stopped() {
			return false
		}
		switch n := node.(type) {
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				j.pipe(n.Y)
			}
		case *syntax.Stmt:
			j.stmt(n)
		case *syntax.DeclClause:
			if !unexports(n) {
				j.assigns(n.Args)
			}
		}
		return true
	})
}

// pipe marks the statements that read the output of a pipe.
func (j *judge) pipe(s *syntax.Stmt) {
	syntax.Walk(s, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Stmt:
			j.piped[n] = true
		case *syntax.CmdSubst, *syntax.ProcSubst:
			return false
		}
		return true
	})
}

func (j *judge) stmt(s *syntax.Stmt) {
	for _, r := range s.Redirs {
		j.redirect(r)
	}
	call, ok := s.Cmd.(*syntax.CallExpr)
	if !ok {
		return
	}
	j.assigns(call.Assigns)
	if len(call.Args) > 0 {
		j.run(j.args(call.Args), s)
	}
}

// assigns judges the variables a command sets.
func (j *judge) assigns(assigns []*syntax.Assign) {
	for _, a := range assigns {
		if a.Name == nil {
			continue
		}
		value := ""
		if a.Value != nil {
			value, _ = j.literal(a.Value, 0)
		}
		j.variable(a.Name.Value, value)
	}
}

// unexports says whether a declaration only takes variables out of the environment (export -n).
func unexports(d *syntax.DeclClause) bool {
	return d.Variant != nil && d.Variant.Value == "export" && slices.ContainsFunc(d.Args, func(a *syntax.Assign) bool {
		flag := ""
		if a.Name == nil && a.Value != nil {
			flag = a.Value.Lit()
		}
		return strings.HasPrefix(flag, "-") && strings.Contains(flag, "n")
	})
}

// arg is an argument of a command, after the expansions of the shell.
type arg struct {
	text  string
	known bool
	// tail is the last element of the path an unknown argument names, when it is written plainly:
	// golangci-lint, of $(go env GOPATH)/bin/golangci-lint.
	tail string
	// line is an unknown argument as a command line run again by a shell (sh -c, eval) reads it:
	// what the guard cannot read stands as a variable it does not know, so that it decides nothing
	// unless it is where the program is.
	line string
	// subst is the command substitution an unknown argument is made of alone: $(brew shellenv).
	subst *syntax.CmdSubst
}

// unknownValue stands, in a command line run again by a shell, for a value the guard cannot read.
const unknownValue = "${__colony_unknown}"

// args expands words into the arguments the shell gives a program: a word the guard cannot read
// stays one unknown argument.
func (j *judge) args(words []*syntax.Word) []arg {
	var out []arg
	for _, w := range words {
		fields, ok := j.fields(w)
		if !ok {
			line, _ := j.lineText(w, expand.Literal)
			out = append(out, arg{tail: tail(w), line: line, subst: substitution(w)})
			continue
		}
		for _, f := range fields {
			out = append(out, arg{text: f, known: true})
		}
	}
	return out
}

// fields expands a word as the shell does (quotes, escapes, $'…', braces, ~, the variables the
// command assigns), without globbing; false when it needs what the guard cannot read.
func (j *judge) fields(w *syntax.Word) (fields []string, ok bool) {
	env := &environ{judge: j}
	defer func() {
		if recover() != nil {
			fields, ok = nil, false
		}
	}()
	fields, err := expand.Fields(j.config(env), w)
	if err != nil || env.missed {
		return nil, false
	}
	return fields, true
}

// literal expands a word as one string, as an assignment or a here-string does.
func (j *judge) literal(w *syntax.Word, depth int) (text string, ok bool) {
	env := &environ{judge: j, depth: depth}
	defer func() {
		if recover() != nil {
			text, ok = "", false
		}
	}()
	text, err := expand.Literal(j.config(env), w)
	if err != nil || env.missed {
		return "", false
	}
	return text, true
}

// lineText expands a word a shell runs again as a command line (the string of sh -c, a
// here-document given to a shell): what the guard cannot read becomes unknownValue.
func (j *judge) lineText(w *syntax.Word, expansion func(*expand.Config, *syntax.Word) (string, error)) (text string, ok bool) {
	env := &environ{judge: j, lenient: true}
	defer func() {
		if recover() != nil {
			text, ok = "", false
		}
	}()
	cfg := j.config(env)
	cfg.CmdSubst = func(out io.Writer, _ *syntax.CmdSubst) error {
		_, err := io.WriteString(out, unknownValue)
		return err //nolint:wrapcheck // the writer of the expansion, which never fails
	}
	text, err := expansion(cfg, w)
	if err != nil {
		return "", false
	}
	return text, true
}

// substitution returns the command substitution a word is made of alone, quoted or not.
func substitution(w *syntax.Word) *syntax.CmdSubst {
	parts := flatten(w.Parts)
	if len(parts) != 1 {
		return nil
	}
	subst, _ := parts[0].(*syntax.CmdSubst)
	return subst
}

func (j *judge) config(env *environ) *expand.Config {
	return &expand.Config{
		Env:      env,
		CmdSubst: func(io.Writer, *syntax.CmdSubst) error { return errUnknown },
		// A process substitution is a file of the system, whose content the guard cannot read.
		ProcSubst: func(*syntax.ProcSubst) (string, error) { return "/dev/fd/63", nil },
	}
}

// tail returns the last element of the path a word names, when the end of the word is written
// plainly and holds a slash.
func tail(w *syntax.Word) string {
	parts := flatten(w.Parts)
	text := ""
	for i := len(parts) - 1; i >= 0; i-- {
		piece, ok := plain(parts[i])
		if !ok {
			break
		}
		text = piece + text
	}
	i := strings.LastIndex(text, "/")
	if i < 0 {
		return ""
	}
	return text[i+1:]
}

func flatten(parts []syntax.WordPart) []syntax.WordPart {
	var out []syntax.WordPart
	for _, p := range parts {
		if q, ok := p.(*syntax.DblQuoted); ok {
			out = append(out, flatten(q.Parts)...)
			continue
		}
		out = append(out, p)
	}
	return out
}

// plain returns the text of a part written plainly: a literal, its escapes removed, or a quoted
// string.
func plain(part syntax.WordPart) (string, bool) {
	switch p := part.(type) {
	case *syntax.Lit:
		var b strings.Builder
		escaped := false
		for _, r := range p.Value {
			if r == '\\' && !escaped {
				escaped = true
				continue
			}
			escaped = false
			b.WriteRune(r)
		}
		return b.String(), true
	case *syntax.SglQuoted:
		return p.Value, !p.Dollar
	}
	return "", false
}

// program returns the name a program is run by: the last element of its path, without the = of
// zsh (=make runs make). False when the guard cannot read it.
func program(a arg) (string, bool) {
	text := a.text
	if !a.known {
		if a.tail == "" {
			return "", false
		}
		text = a.tail
	}
	name := filepath.Base(text)
	if text == "" {
		name = ""
	}
	if strings.HasPrefix(name, "=") && !strings.Contains(text, "/") {
		name = name[1:]
	}
	return name, true
}

// run judges a program and its arguments, and the program a prefix runs in turn (sudo make).
func (j *judge) run(argv []arg, s *syntax.Stmt) {
	for range maxPrefixes {
		if len(argv) == 0 || j.stopped() {
			return
		}
		name, ok := program(argv[0])
		if !ok {
			j.unreadable("the program is not written plainly (a variable from outside, a substitution)")
			return
		}
		if bin, ok := packageBinary(argv[0]); ok {
			name, argv = "npx", append([]arg{{text: "npx", known: true}, {text: bin, known: true}}, argv[1:]...)
		}
		next, done := j.program(name, argv[1:], s)
		if done {
			return
		}
		argv = next
	}
	j.unreadable("too many prefixes before the program")
}

// packageBinary returns the program of a package a command runs directly from node_modules/.bin,
// which runs as the package manager would run it.
func packageBinary(a arg) (string, bool) {
	dir, bin, ok := strings.Cut(a.text, "node_modules/.bin/")
	if !a.known || !ok || bin == "" || strings.Contains(bin, "/") || (dir != "" && !strings.HasSuffix(dir, "/")) {
		return "", false
	}
	return bin, true
}

// directories follows the command into the folders it changes to (cd, pushd), so that a command
// changing to an environment is judged there.
func (j *judge) directories(file *syntax.File) {
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		args := j.args(call.Args)
		for len(args) > 0 && args[0].known && (args[0].text == "builtin" || args[0].text == "command") {
			args = args[1:]
		}
		if len(args) == 0 || !args[0].known || (args[0].text != "cd" && args[0].text != "pushd") {
			return true
		}
		target := arg{text: j.context.Home, known: j.context.Home != ""}
		for _, a := range args[1:] {
			if a.known && strings.HasPrefix(a.text, "-") && a.text != "-" {
				continue
			}
			target = a
			break
		}
		if target.known && target.text != "-" {
			j.enter(target.text)
		}
		return true
	})
}

// enter adds the folders a command reaches by changing to target from each folder it may be in.
func (j *judge) enter(target string) {
	if filepath.IsAbs(target) {
		j.addDir(target)
		return
	}
	for _, dir := range slices.Clone(j.dirs) {
		j.addDir(filepath.Join(dir, target))
	}
}

func (j *judge) addDir(dir string) {
	if dir == "" || len(j.dirs) >= maxDirs {
		return
	}
	dir = filepath.Clean(dir)
	if slices.Contains(j.dirs, dir) {
		return
	}
	j.dirs = append(j.dirs, dir)
	if env := environment(j.roots, dir); env != "" {
		j.environments[env] = true
	}
}

// resolve returns the files a path names from each folder the command may be in.
func (j *judge) resolve(path string) []string {
	if filepath.IsAbs(path) {
		return []string{filepath.Clean(path)}
	}
	out := make([]string, 0, len(j.dirs))
	for _, dir := range j.dirs {
		out = append(out, filepath.Join(dir, path))
	}
	return out
}
