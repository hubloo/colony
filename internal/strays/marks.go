package strays

// Marks gives the runs of a root their marks, and kills what carries one: the strays of the runs
// of the run engine.
type Marks struct {
	scope string
}

// NewMarks gives the marks of the runs of root.
func NewMarks(root string) Marks { return Marks{scope: Scope(root)} }

// Marker is a new mark of a run of the root.
func (m Marks) Marker() string { return Marker(m.scope) }

// Kill kills every process of the user carrying marker, and says how many.
func (Marks) Kill(marker string) int { return Kill(marker) }
