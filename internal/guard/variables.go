package guard

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// variableName matches the name of a shell variable.
var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// variables are what a command line assigns itself. A variable assigned once, to a value the guard
// reads, is known (x=make; $x runs make); one assigned twice, in a loop, by read, through a
// reference, or not at all, is not: wherever its value decides what runs, the guard refuses.
type variables struct {
	words map[string][]*syntax.Word
	// unknown are the variables assigned in a way the guard does not follow.
	unknown map[string]bool
	// opaque is set when a reference (declare -n) may assign any variable.
	opaque    bool
	resolving map[string]bool
}

func newVariables() *variables {
	return &variables{
		words:     map[string][]*syntax.Word{},
		unknown:   map[string]bool{},
		resolving: map[string]bool{},
	}
}

func (v *variables) clone() *variables {
	c := newVariables()
	for k, ws := range v.words {
		c.words[k] = slices.Clone(ws)
	}
	c.unknown = maps.Clone(v.unknown)
	c.opaque = v.opaque
	return c
}

// collect notes every assignment of a command line, wherever it is.
func (v *variables) collect(file *syntax.File) {
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Assign:
			v.assign(n)
		case *syntax.DeclClause:
			v.declare(n)
		case *syntax.CallExpr:
			v.arguments(n.Args)
		case *syntax.WordIter:
			v.unknown[n.Name.Value] = true
		case *syntax.ParamExp:
			if n.Exp != nil && (n.Exp.Op == syntax.AssignUnset || n.Exp.Op == syntax.AssignUnsetOrNull) && n.Param != nil {
				v.unknown[n.Param.Value] = true
			}
		case *syntax.ArithmCmd, *syntax.ArithmExp, *syntax.LetClause, *syntax.CStyleLoop:
			v.arithmetic(n)
		}
		return true
	})
}

func (v *variables) assign(a *syntax.Assign) {
	if a.Name == nil {
		return
	}
	if a.Naked || a.Append || a.Index != nil || a.Array != nil {
		v.unknown[a.Name.Value] = true
		return
	}
	value := a.Value
	if value == nil {
		value = &syntax.Word{}
	}
	v.words[a.Name.Value] = append(v.words[a.Name.Value], value)
}

// declare notes a reference (declare -n, nameref), which may assign any variable; export -n only
// takes a variable out of the environment.
func (v *variables) declare(d *syntax.DeclClause) {
	if d.Variant == nil || d.Variant.Value == "export" {
		return
	}
	if d.Variant.Value == "nameref" {
		v.opaque = true
	}
	for _, a := range d.Args {
		if a.Name == nil && a.Value != nil {
			if flag := a.Value.Lit(); strings.HasPrefix(flag, "-") && strings.Contains(flag, "n") {
				v.opaque = true
			}
		}
	}
}

// arguments marks the variables a command may assign by their name: read x, printf -v x,
// mapfile x, unset x, eval x=….
func (v *variables) arguments(words []*syntax.Word) {
	for _, w := range words {
		text, ok := literalText(w)
		if !ok {
			continue
		}
		n, _, _ := strings.Cut(text, "=")
		n, _, _ = strings.Cut(n, "[")
		if variableName.MatchString(n) {
			v.unknown[n] = true
		}
	}
}

// arithmetic marks the variables an arithmetic expression may assign.
func (v *variables) arithmetic(node syntax.Node) {
	syntax.Walk(node, func(n syntax.Node) bool {
		if lit, ok := n.(*syntax.Lit); ok && variableName.MatchString(lit.Value) {
			v.unknown[lit.Value] = true
		}
		return true
	})
}

// literalText is the text of a word without expansions, its quotes removed.
func literalText(w *syntax.Word) (string, bool) {
	var b strings.Builder
	for _, part := range flatten(w.Parts) {
		piece, ok := plain(part)
		if !ok {
			return "", false
		}
		b.WriteString(piece)
	}
	return b.String(), true
}

// value returns the value of a variable the command assigns once, to a value the guard reads.
func (v *variables) value(j *judge, name string, depth int) (string, bool) {
	words, assigned := v.words[name]
	if v.opaque || v.unknown[name] || !assigned || len(words) != 1 || v.resolving[name] || depth > maxDepth {
		return "", false
	}
	v.resolving[name] = true
	defer delete(v.resolving, name)
	return j.literal(words[0], depth+1)
}

// assigned says whether the command assigns a variable, in any way.
func (v *variables) assigned(name string) bool {
	_, ok := v.words[name]
	return ok || v.unknown[name] || v.opaque
}

// environ gives the expansions of the shell the variables of the command; it notes when an
// expansion needs one the guard cannot read.
type environ struct {
	judge *judge
	depth int
	// lenient gives unknownValue for a variable the guard cannot read, rather than miss it.
	lenient bool
	missed  bool
}

func (e *environ) Get(name string) expand.Variable {
	vars := e.judge.vars
	// The expansions read IFS and PWD for themselves, the value of IFS included: unset, the shell
	// splits on blanks, and PWD only serves the globs the guard does not expand.
	if (name == "IFS" && (!vars.assigned(name) || vars.resolving[name])) || (name == "PWD" && e.judge.context.Dir == "") {
		return expand.Variable{}
	}
	if !vars.assigned(name) {
		switch name {
		case "HOME":
			if home := e.judge.context.Home; home != "" {
				return text(home)
			}
		case "PWD":
			return text(e.judge.context.Dir)
		}
	}
	value, ok := vars.value(e.judge, name, e.depth)
	switch {
	case ok:
		return text(value)
	case e.lenient && name != "IFS":
		return text(unknownValue)
	default:
		e.missed = true
		return expand.Variable{}
	}
}

func (e *environ) Each(func(string, expand.Variable) bool) {}

func text(value string) expand.Variable {
	return expand.Variable{Set: true, Kind: expand.String, Str: value}
}
