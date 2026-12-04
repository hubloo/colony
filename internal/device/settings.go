package device

import "slices"

// DefaultPool is how many devices a pool keeps for a profile the configuration of the Mac does not
// size.
const DefaultPool = 2

// Settings are the devices of the configuration of the Mac (machine.yaml), which reads and checks
// them: how many boot at once, and how many devices a pool keeps for each profile.
type Settings struct {
	// MaxBooted bounds the devices booted at once; 0 boots as many as the memory of the queue
	// holds.
	MaxBooted int
	// Pools are how many devices a pool keeps for a profile, by its name as colony.yaml writes it
	// (iphone): a name an administrator writes, whatever the device it stands for.
	Pools map[string]int
}

// Size is how many devices the pool of a profile keeps for a lease of that profile, by its name
// (iphone); DefaultPool when the configuration does not say.
func (s Settings) Size(profile string) int {
	if n, ok := s.Pools[profile]; ok && n > 0 {
		return n
	}
	return DefaultPool
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
