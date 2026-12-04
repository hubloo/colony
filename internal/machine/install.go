package machine

import (
	"context"
	"errors"
	"maps"
	"slices"
)

// ErrMachineIncomplete is returned when the Mac lacks what machine.yaml wants installed.
var ErrMachineIncomplete = errors.New("MACHINE_INCOMPLETE")

// UserHas says whether the user already has a version of a toolchain, as their commands run it:
// Colony uses it as it is, and installs only what the user lacks.
type UserHas func(ctx context.Context, name, version string) bool

// Fix installs onto the Mac of paths what w wants and o lacks, as far as Colony can (colony doctor
// --fix), the versions the user has (has) left as they are; it tells progress each step, and
// returns what is left to the hand of the user.
type Fix func(ctx context.Context, paths Paths, w Wanted, o Observed, has UserHas, progress func(string)) (byHand []string, err error)

// Installs are how colony doctor installs what machine.yaml wants, and counts what the user has.
type Installs struct {
	// Fix installs what the Mac lacks; nil, colony doctor has no --fix.
	Fix Fix
	// UserHas says which versions of the toolchains the user has; nil, none.
	UserHas UserHas
	// Behind lists the tools of the root behind their pins, which --fix upgrades; nil, none.
	Behind func(paths Paths) ([]string, error)
}

// WithUser is o with the versions of versions the user already has among its toolchains: a
// toolchain the commands find in the environment of the user is one the Mac has. Xcode is
// measured as its apps, never asked.
func (o Observed) WithUser(ctx context.Context, versions map[string][]string, has UserHas) Observed {
	if has == nil {
		return o
	}
	toolchains := maps.Clone(o.Toolchains)
	if toolchains == nil {
		toolchains = map[string][]string{}
	}
	for _, name := range slices.Sorted(maps.Keys(versions)) {
		if name == "xcode" {
			continue
		}
		for _, version := range versions[name] {
			if !slices.Contains(toolchains[name], version) && has(ctx, name, version) {
				toolchains[name] = append(slices.Clone(toolchains[name]), version)
				slices.Sort(toolchains[name])
			}
		}
	}
	o.Toolchains = toolchains
	return o
}
