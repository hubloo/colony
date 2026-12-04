package build

// RemoveIn and MoveIn are the removal and the move through the folder of a worktree, past the
// check of the links Clear and Replace make first: a link put in their way once checked.
var (
	RemoveIn = removeIn
	MoveIn   = moveIn
)
