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
// which * stands for any name, and the values of a list, as the path of the list and [the value].
// The schema keeps them, and Validate checks them; Check refuses each, with its line, until the
// version that brings its work takes it off this table.
var later = []string{
	"services", // the containers of a workspace, and the mocks (services of type mock)
	"generated",
	"database",
	"processes",
	"depends",
	"builds",
	"metro",
	"app",
	"devices",
	"cleanup.on_stop", // run once the processes of an environment stop
	"caches[metro]",   // the cache of metro, which comes with it
	"commands.*.processes",
	"commands.*.builds",
	"commands.*.devices",
	"commands.*.database",
	"extra.*.processes",
	"extra.*.builds",
	"extra.*.devices",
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
		keys = append(keys, laterKeys(doc.Body, nil)...)
	}
	problems := slices.Clone(keys)
	for _, p := range Validate(f) {
		if !slices.ContainsFunc(keys, func(key Problem) bool { return within(p.Path, key.Path) }) {
			problems = append(problems, p)
		}
	}
	return f, problems, nil
}

// laterKeys finds the keys and values of later in a mapping at path, in the order the file writes
// them. A key reached through an alias is found where its anchor writes it.
func laterKeys(node ast.Node, path []string) []Problem {
	var problems []Problem
	for _, pair := range pairs(node) {
		key := pair.Key.GetToken()
		at := append(slices.Clone(path), key.Value)
		whole, prefix, values := matchLater(at)
		if whole {
			problems = append(problems, notYetSupported(strings.Join(at, "."), key))
			continue
		}
		for i, item := range items(pair.Value) {
			if value := item.GetToken(); slices.Contains(values, value.Value) {
				problems = append(problems, notYetSupported(fmt.Sprintf("%s[%d]", strings.Join(at, "."), i), value))
			}
		}
		if prefix {
			problems = append(problems, laterKeys(pair.Value, at)...)
		}
	}
	return problems
}

// notYetSupported is the problem of a key or a value of later, where the file writes it.
func notYetSupported(at string, where *token.Token) Problem {
	return Problem{
		Path: at, Line: where.Position.Line, Column: where.Position.Column,
		Message: NotYetSupported + ": comes with a later version of Colony",
	}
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

// items are the values of a list, through its anchor.
func items(node ast.Node) []ast.Node {
	switch n := node.(type) {
	case *ast.SequenceNode:
		return n.Values
	case *ast.AnchorNode:
		return items(n.Value)
	default:
		return nil
	}
}

// matchLater says whether a path is a key of later or leads to one, and the values of later its
// list may hold.
func matchLater(path []string) (whole, prefix bool, values []string) {
	for _, entry := range later {
		key, value, isValue := strings.Cut(entry, "[")
		segments := strings.Split(key, ".")
		if len(segments) < len(path) {
			continue
		}
		if !slices.EqualFunc(path, segments[:len(path)], func(name, segment string) bool {
			return segment == "*" || segment == name
		}) {
			continue
		}
		switch {
		case len(segments) > len(path):
			prefix = true
		case isValue:
			values = append(values, strings.TrimSuffix(value, "]"))
		default:
			whole = true
		}
	}
	return whole, prefix, values
}

// within says whether a path of Validate is the key at, or under it.
func within(path, at string) bool {
	return path == at || strings.HasPrefix(path, at+".") || strings.HasPrefix(path, at+"[")
}
