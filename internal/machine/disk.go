package machine

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/hubloo/colony/internal/colonyfile"
)

// Disk is the size of the volume of the root.
type Disk struct {
	Total colonyfile.Memory `json:"total" yaml:"total"`
	Free  colonyfile.Memory `json:"free" yaml:"free"`
	// Filesystem is the kind of the volume (apfs), as a Machine measures it: on another, a copy
	// replaces the clone of a folder, slower.
	Filesystem string `json:"filesystem" yaml:"filesystem"`
}

// APFS says whether the volume clones folders without copying them.
func (d Disk) APFS() bool { return d.Filesystem == "apfs" }

// DiskOf is the size and the free space of the volume holding path, measured on the nearest
// folder of it that exists: the root before Colony made it.
func DiskOf(path string) (Disk, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(existing(path), &st); err != nil {
		return Disk{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	block := int64(st.Bsize)
	return Disk{
		Total: colonyfile.Memory(int64(st.Blocks) * block), //nolint:gosec // block counts of a disk fit an int64
		Free:  colonyfile.Memory(int64(st.Bavail) * block), //nolint:gosec // block counts of a disk fit an int64
	}, nil
}

// existing is path, or its nearest parent that exists.
func existing(path string) string {
	for {
		if _, err := os.Stat(path); err == nil {
			return path
		}
		parent := filepath.Dir(path)
		if parent == path {
			return path
		}
		path = parent
	}
}
