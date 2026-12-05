package guard

import (
	"maps"
	"path/filepath"
	"slices"

	"github.com/hubloo/colony/internal/colonyfile"
)

// Declared returns the commands the colony.yaml of the environment dir is in declares under the
// root: the install, those of the vocabulary and those of extra, each with the line it runs, so
// that a refusal names the command of the repository that runs the same work. None outside an
// environment, nor when its colony.yaml does not read: the guard then names the vocabulary.
func Declared(root, dir string) []Command {
	env := environment(roots(clean(root)), clean(dir))
	if env == "" {
		return nil
	}
	f, err := colonyfile.Load(filepath.Join(env, colonyfile.FileName))
	if err != nil {
		return nil
	}
	var commands []Command
	if f.Install != nil && f.Install.Run != "" {
		commands = append(commands, Command{Name: "install", Run: f.Install.Run})
	}
	for _, declared := range []map[string]colonyfile.Command{f.Commands, f.Extra} {
		for _, name := range slices.Sorted(maps.Keys(declared)) {
			if run := declared[name].Run; run != "" {
				commands = append(commands, Command{Name: name, Run: run})
			}
		}
	}
	return commands
}
