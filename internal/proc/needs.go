package proc

import (
	"slices"

	"github.com/hubloo/colony/internal/colonyfile"
)

// lookup finds a command of the file, in commands or in extra.
func lookup(f *colonyfile.File, name string) (colonyfile.Command, bool) {
	if c, ok := f.Commands[name]; ok {
		return c, true
	}
	c, ok := f.Extra[name]
	return c, ok
}

// Needed lists the processes a command needs, and those of the steps of a list (check), each once;
// those of a command with database: fresh are started by its run, on its own database
// (StartFresh).
func Needed(f *colonyfile.File, name string) []string {
	var all []string
	add := func(c colonyfile.Command) {
		if c.Database == colonyfile.FreshDatabase {
			return
		}
		for _, p := range c.Processes {
			if !slices.Contains(all, p) {
				all = append(all, p)
			}
		}
	}
	c, ok := lookup(f, name)
	if !ok {
		return nil
	}
	add(c)
	for _, step := range c.Steps {
		if sc, ok := lookup(f, step.Do); ok {
			add(sc)
		}
	}
	return all
}

// ReachesDependencies says whether a command names the address of a dependency (${deps.<repo>.…})
// in its line or in those of its steps, or in the variables they run with.
func ReachesDependencies(f *colonyfile.File, name string) bool {
	if len(f.Depends) == 0 {
		return false
	}
	c, ok := lookup(f, name)
	if !ok {
		return false
	}
	// A list runs its steps alone.
	commands := []colonyfile.Command{c}
	if len(c.Steps) > 0 {
		commands = nil
	}
	for _, step := range c.Steps {
		if sc, ok := lookup(f, step.Do); ok {
			commands = append(commands, sc)
		}
	}
	return slices.ContainsFunc(commands, f.ReachesDependencies)
}

// AutoStarted are the processes colony start starts when it names none: those of start: auto, the
// default, by name.
func AutoStarted(f *colonyfile.File) []string {
	var names []string
	for name, p := range f.AllProcesses() {
		if p.Start == "" || p.Start == "auto" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}
