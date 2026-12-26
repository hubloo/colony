// Package share opens files of a shared root (docs/shared-root.md) to the group of its accounts.
package share

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"strconv"
)

// ErrUnknownGroup is returned for a group the Mac does not have.
var ErrUnknownGroup = errors.New("UNKNOWN_GROUP")

// Open gives path to group, then the mode: never the mode first, which would open path to the
// group it had before.
func Open(path, group string, mode fs.FileMode) error {
	found, err := user.LookupGroup(group)
	if err != nil {
		return fmt.Errorf("%w: %q (COLONY_GROUP): %w", ErrUnknownGroup, group, err)
	}
	gid, err := strconv.Atoi(found.Gid)
	if err != nil {
		return fmt.Errorf("%w: %q (COLONY_GROUP): %w", ErrUnknownGroup, group, err)
	}
	if err := os.Chown(path, -1, gid); err != nil {
		return fmt.Errorf("give %s to the group %s: %w", path, group, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("open %s to the group %s: %w", path, group, err)
	}
	return nil
}
