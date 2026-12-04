package colonyfile

import (
	"fmt"
	"slices"
	"strings"

	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/token"
)

// NotYetSupported is the code of a key whose work comes with a later version of Colony.
const NotYetSupported = "NOT_YET_SUPPORTED"

// later are the keys of a colony.yaml whose work comes with a later version of Colony, as paths in
// which * stands for any name. The schema keeps them, and Validate checks them; Check refuses each,
// with its line, until the version that brings its work takes it off this table.
var later = []string{
	"services.*", // the containers of a workspace; a mock (type: mock) runs now (switchedOn)
	"database",
	"processes",
	"depends",
	"builds",
	"app.bundle",      // the frozen bundle of an app, a target of the builds
	"cleanup.on_stop", // run once the processes of an environment stop
	"commands.*.processes",
	"commands.*.builds",
	"commands.*.database",
	"extra.*.processes",
	"extra.*.builds",
	"extra.*.database",
}

// Check reads a colony.yaml and returns it with every problem it has: first the keys of a later
// version of Colony, each with its line, then those Validate finds outside them. A file that does
// not read is an error (ErrInvalidFile).
func Check(data []byte) (*File, []Problem, error) {
	f, tree, err := parse(data)
	if err != nil {
		return nil, nil, err
	}
	var keys []Problem
	for _, doc := range tree.Docs {
		keys = append(keys, laterKeys(f, doc.Body, nil)...)
	}
	keys = append(keys, mergedServices(f, keys)...)
	problems := slices.Clone(keys)
	for _, p := range Validate(f) {
		if !slices.ContainsFunc(keys, func(key Problem) bool { return within(p.Path, key.Path) }) {
			problems = append(problems, p)
		}
	}
	return f, problems, nil
}

// laterKeys finds the keys of later in a mapping at path, in the order the file writes them, but
// those f switches on. A key reached through an alias is found where its anchor writes it.
func laterKeys(f *File, node ast.Node, path []string) []Problem {
	var problems []Problem
	for _, pair := range pairs(node) {
		key := pair.Key.GetToken()
		at := append(slices.Clone(path), key.Value)
		whole, prefix := matchLater(at)
		if whole {
			if !switchedOn(f, at) {
				problems = append(problems, notYetSupported(strings.Join(at, "."), key, laterMessage(f, at)))
			}
			continue
		}
		if prefix {
			problems = append(problems, laterKeys(f, pair.Value, at)...)
		}
	}
	return problems
}

// switchedOn says whether this version runs a key of later all the same, for what the file gives
// it: a service Colony answers itself (type: mock), and one of a type it does not know, which
// Validate refuses with the types it knows.
func switchedOn(f *File, at []string) bool {
	if len(at) != 2 || at[0] != "services" {
		return false
	}
	return !laterService(f.Services[at[1]])
}

// laterService says whether a service comes with a later version: a container of a type Colony
// knows.
func laterService(s Service) bool {
	_, known := serviceFields[s.Type]
	return known && s.Container()
}

// mergedServices refuses the services of a later version the file writes nowhere the syntax tree
// tells, those a merge key (<<) brings, without a line.
func mergedServices(f *File, found []Problem) []Problem {
	var problems []Problem
	for _, name := range sortedKeys(f.Services) {
		at := "services." + name
		if laterService(f.Services[name]) && !slices.ContainsFunc(found, func(p Problem) bool { return p.Path == at }) {
			problems = append(problems, Problem{Path: at, Message: laterMessage(f, []string{"services", name})})
		}
	}
	return problems
}

// laterMessage says why a key of later is refused.
func laterMessage(f *File, at []string) string {
	if len(at) == 2 && at[0] == "services" {
		return fmt.Sprintf("%s: a service of type %s comes with a later version of Colony; a mock (type: mock) runs now",
			NotYetSupported, f.Services[at[1]].Type)
	}
	return NotYetSupported + ": comes with a later version of Colony"
}

// notYetSupported is the problem of a key of later, where the file writes it.
func notYetSupported(at string, where *token.Token, message string) Problem {
	return Problem{Path: at, Line: where.Position.Line, Column: where.Position.Column, Message: message}
}

// pairs are the keys and values of a mapping, through its anchor.
func pairs(node ast.Node) []*ast.MappingValueNode {
	switch n := node.(type) {
	case *ast.MappingNode:
		return n.Values
	case *ast.MappingValueNode:
		return []*ast.MappingValueNode{n}
	case *ast.AnchorNode:
		return pairs(n.Value)
	default:
		return nil
	}
}

// matchLater says whether a path is a key of later or leads to one.
func matchLater(path []string) (whole, prefix bool) {
	for _, entry := range later {
		segments := strings.Split(entry, ".")
		if len(segments) < len(path) {
			continue
		}
		if !slices.EqualFunc(path, segments[:len(path)], func(name, segment string) bool {
			return segment == "*" || segment == name
		}) {
			continue
		}
		if len(segments) > len(path) {
			prefix = true
		} else {
			whole = true
		}
	}
	return whole, prefix
}

// within says whether a path of Validate is the key at, or under it.
func within(path, at string) bool {
	return path == at || strings.HasPrefix(path, at+".") || strings.HasPrefix(path, at+"[")
}
