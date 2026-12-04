// Package vars resolves the references of a colony.yaml: services.<name>.<field>, ports.<name>,
// deps.<repo>.url, generated.<NAME>, env.name, env.path, env.base, changed.files, changed.dirs, cpu
// and output.
package vars

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// ErrUnresolved is returned when a value names something Colony does not have.
var ErrUnresolved = errors.New("UNRESOLVED_VARIABLE")

// reference matches the references of Colony only: ${cpu}, ${output} and ${<namespace>.…}; any
// other ${…} is the shell's (${HOME}, ${URL##*/}) and is left to it.
var reference = regexp.MustCompile(`\$\{((?:services|ports|deps|generated|env|changed)\.[^}]+|cpu|output)\}`)

// Values are what references resolve to, by their full name ("ports.http").
type Values map[string]string

// Resolve replaces every ${…} of s; one it cannot resolve fails, naming it.
func (v Values) Resolve(s string) (string, error) {
	var missing []string
	out := reference.ReplaceAllStringFunc(s, func(m string) string {
		name := m[2 : len(m)-1]
		value, ok := v[name]
		if !ok {
			missing = append(missing, name)
			return m
		}
		return value
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("%w: ${%s}", ErrUnresolved, strings.Join(missing, "}, ${"))
	}
	return out, nil
}

// Env resolves every value of a set of variables, in a stable order, as NAME=value lines.
func (v Values) Env(variables map[string]string) ([]string, error) {
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		value, err := v.Resolve(variables[name])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		lines = append(lines, name+"="+value)
	}
	return lines, nil
}

// EnvKnown is Env leaving out the variables naming a value it lacks: base/ has no ports nor mocks,
// and needs none to install and build.
func (v Values) EnvKnown(variables map[string]string) ([]string, error) {
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		value, err := v.Resolve(variables[name])
		if errors.Is(err, ErrUnresolved) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		lines = append(lines, name+"="+value)
	}
	return lines, nil
}

// With returns the values with others added, the others winning.
func (v Values) With(others Values) Values {
	merged := maps.Clone(v)
	if merged == nil {
		merged = Values{}
	}
	maps.Copy(merged, others)
	return merged
}
