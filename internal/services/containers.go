package services

import (
	"context"

	"github.com/hubloo/colony/internal/colonyfile"
)

// Containers runs the containers of the workspaces of the Mac: one project per workspace, each
// container with its ports published on the loopback alone.
type Containers interface {
	// Up brings the project of a workspace to what p describes, the containers it no longer has
	// removed, and returns once each container is ready: its check of readiness passes.
	Up(ctx context.Context, p Project) error
	// Restarting lists the containers of the project of a workspace that restart over and over.
	Restarting(ctx context.Context, p Project) ([]string, error)
	// Renew makes containers of the project of a workspace again, their anonymous volumes fresh,
	// and returns once they are ready.
	Renew(ctx context.Context, p Project, names []string) error
	// Exec runs a command in a container of a workspace and returns what it printed.
	Exec(ctx context.Context, workspace, container string, args ...string) (string, error)
	// Copy copies the file src of the Mac to dst in a container of a workspace.
	Copy(ctx context.Context, workspace, container, src, dst string) error
	// Down removes the project of a workspace: its containers and their anonymous volumes. What
	// they mount from the folder of the workspace stays.
	Down(ctx context.Context, workspace string) error
}

// Project is the containers of a workspace.
type Project struct {
	Workspace string
	// Folder is the folder of the workspace, which holds what its containers mount.
	Folder     string
	Containers []Container
}

// Container is a service of a workspace, as it runs.
type Container struct {
	Name    string
	Image   string
	Env     map[string]string
	Command []string
	// Ports are published on Loopback, never on an address of the local network.
	Ports  []Published
	Memory colonyfile.Memory
	// Shm is the size of its shared memory; the default of the engine when zero.
	Shm    colonyfile.Memory
	Mounts []Mount
	// Ready is the command, run in the container, whose success says it is ready; none for a
	// container ready once it runs.
	Ready  []string
	Labels map[string]string
}

// Published is a port of a container, reached on the loopback of the Mac at Host.
type Published struct {
	Host      int
	Container int
}

// Mount is a folder or a file of the Mac a container reaches at Target.
type Mount struct {
	Source   string
	Target   string
	ReadOnly bool
}
