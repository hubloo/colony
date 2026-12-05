package gc

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/hubloo/colony/internal/env"
)

// Part is a part of the root and the bytes it holds.
type Part struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// Usage is what the root holds, and the free space of its volume.
type Usage struct {
	Parts []Part `json:"parts"`
	// Free and Total are the free space and the size of the volume of the root; zero when they
	// cannot be read.
	Free  int64 `json:"free"`
	Total int64 `json:"total"`
}

// Usage says what the root holds: by repository, its clone, environments, caches, logs, artifacts,
// homes and builds; for the Mac, the tools, the caches and the state of Colony; and the free space
// of its volume.
func (c *Collector) Usage() (Usage, error) {
	out := Usage{}
	for _, top := range []string{c.Paths.Tools(), c.Paths.Cache(), c.Paths.TrustedCache(), c.Paths.Colony()} {
		out.Parts = append(out.Parts, Part{Name: filepath.Base(top), Bytes: Size(top)})
	}
	repos, err := c.Envs.AllRepos()
	if err != nil {
		return Usage{}, err //nolint:wrapcheck // names what failed
	}
	for _, r := range repos {
		p, err := env.PathsOf(c.Paths, r)
		if err != nil {
			return Usage{}, err //nolint:wrapcheck // names what is invalid
		}
		for _, kind := range []string{"git", "envs", "cache", "cache-trusted", "logs", "artifacts", "homes", "builds"} {
			out.Parts = append(out.Parts, Part{Name: r.String() + " " + kind, Bytes: Size(filepath.Join(p.Root, kind))})
		}
	}
	slices.SortFunc(out.Parts, func(a, b Part) int { return strings.Compare(a.Name, b.Name) })
	if c.Disk != nil {
		if disk, err := c.Disk(); err == nil {
			out.Free, out.Total = int64(disk.Free), int64(disk.Total)
		}
	}
	return out, nil
}
