// Package servicestest is the contract every implementation of services.Containers passes: its
// tests run Run on a real engine.
package servicestest

import (
	"context"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/services"
)

// Volumes looks at the volumes of an engine, for the contract to check that it leaves none.
type Volumes struct {
	// Of lists the volumes the containers of a workspace hold now.
	Of func(t *testing.T, workspace string) []string
	// Left lists those of names that still exist.
	Left func(t *testing.T, names []string) []string
}

// Run checks the contract of the Containers newContainers returns, with containers of image: an
// image of Postgres the engine holds already, so that nothing is downloaded. Every container it
// starts is removed before it returns, and so is every volume they held.
func Run(t *testing.T, newContainers func(t *testing.T) services.Containers, image string, volumes Volumes) {
	t.Helper()
	ctx := t.Context()
	c := newContainers(t)
	workspace := "contract-" + strings.ToLower(rand.Text()[:10])
	// held are the volumes the containers of the contract held, each of which must be gone at the
	// end.
	var held []string
	note := func() {
		for _, v := range volumes.Of(t, workspace) {
			if !slices.Contains(held, v) {
				held = append(held, v)
			}
		}
	}
	t.Cleanup(func() {
		assert.Empty(t, volumes.Left(t, held), "no volume of the contract is left")
	})
	// A short folder: the engine mounts it, and macOS bounds the paths of sockets under it.
	folder, err := os.MkdirTemp("/tmp", "colony-contract-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	down := false
	t.Cleanup(func() {
		if down {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		assert.NoError(t, c.Down(ctx, workspace), "every container of the contract is removed")
	})
	shared := filepath.Join(folder, "shared")
	require.NoError(t, os.MkdirAll(shared, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(shared, "note"), []byte("mounted\n"), 0o600))

	port := freePort(t)
	db := services.Container{
		Name:    "db",
		Image:   image,
		Env:     map[string]string{"POSTGRES_USER": "contract", "POSTGRES_PASSWORD": "contract", "MARK": "on", "LITERAL": "${HOME}/pa$word"},
		Command: []string{"postgres", "-c", "fsync=off"},
		Ports:   []services.Published{{Host: port, Container: 5432}},
		Memory:  256 << 20,
		Shm:     64 << 20,
		Mounts:  []services.Mount{{Source: shared, Target: "/shared", ReadOnly: true}},
		Ready:   []string{"pg_isready", "-h", "127.0.0.1", "-U", "contract"},
		Labels:  map[string]string{services.LabelColony: "true"},
	}
	// side stops at once when asked: sleep alone, the first process of its container, ignores it.
	side := services.Container{Name: "side", Image: image, Command: []string{"sh", "-c", "trap 'exit 0' TERM; sleep 600 & wait"}}
	p := services.Project{Workspace: workspace, Folder: folder, Containers: []services.Container{db, side}}

	require.NoError(t, c.Up(ctx, p), "brought up, and ready")
	note()
	require.NotEmpty(t, held, "the image declares a volume: an anonymous volume per container")
	other, service, _ := strings.Cut(workspace, "-")
	_, err = c.Exec(ctx, other, service+"-db", "true")
	require.Error(t, err, "a workspace never reaches the container of another, whatever their names")
	// Asked at once, over TCP: the server that serves, never the one that initialised the cluster
	// and stopped since.
	out, err := c.Exec(ctx, workspace, "db", "sh", "-c", "PGPASSWORD=contract psql -h 127.0.0.1 -U contract -tAc 'select 1'")
	require.NoError(t, err, "Up returns once the container is ready")
	assert.Equal(t, "1", out)
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(services.Loopback, strconv.Itoa(port)))
	require.NoError(t, err, "its port published on the loopback")
	_ = conn.Close()

	out, err = c.Exec(ctx, workspace, "db", "printenv", "MARK")
	require.NoError(t, err)
	assert.Equal(t, "on", out, "its variables")
	out, err = c.Exec(ctx, workspace, "db", "printenv", "LITERAL")
	require.NoError(t, err)
	assert.Equal(t, "${HOME}/pa$word", out, "a value reaches the container as it is written, never read as a variable")
	out, err = c.Exec(ctx, workspace, "db", "cat", "/shared/note")
	require.NoError(t, err)
	assert.Equal(t, "mounted", out, "its mounts")
	_, err = c.Exec(ctx, workspace, "db", "touch", "/shared/written")
	require.Error(t, err, "a mount read only")
	_, err = c.Exec(ctx, workspace, "db", "sh", "-c", "echo refused >&2; exit 3")
	require.ErrorContains(t, err, "refused", "a command that fails says what it printed")

	src := filepath.Join(folder, "copied.sql")
	require.NoError(t, os.WriteFile(src, []byte("select 1;\n"), 0o600))
	require.NoError(t, c.Copy(ctx, workspace, "db", src, "/tmp/copied.sql"))
	out, err = c.Exec(ctx, workspace, "db", "cat", "/tmp/copied.sql")
	require.NoError(t, err)
	assert.Equal(t, "select 1;", out)

	restarting, err := c.Restarting(ctx, p)
	require.NoError(t, err)
	assert.Empty(t, restarting, "none restarts")

	_, err = c.Exec(ctx, workspace, "db", "touch", "/tmp/marker")
	require.NoError(t, err)
	require.NoError(t, c.Renew(ctx, p, []string{"db"}))
	note()
	_, err = c.Exec(ctx, workspace, "db", "test", "-e", "/tmp/marker")
	require.Error(t, err, "made again: what it wrote is gone")
	out, err = c.Exec(ctx, workspace, "db", "pg_isready", "-h", "127.0.0.1", "-U", "contract")
	require.NoError(t, err)
	assert.Contains(t, out, "accepting connections", "Renew returns once it is ready again")

	// bad exits at once, has no check of readiness, and restarts over and over.
	bad := services.Container{Name: "bad", Image: image, Command: []string{"sh", "-c", "exit 1"}}
	p.Containers = []services.Container{db, bad}
	_ = c.Up(ctx, p) // bad may be seen running before it exits
	note()
	_, err = c.Exec(ctx, workspace, "side", "true")
	require.Error(t, err, "a container the project no longer has is removed")
	deadline := time.Now().Add(time.Minute)
	for {
		restarting, err = c.Restarting(ctx, p)
		require.NoError(t, err)
		if len(restarting) > 0 || time.Now().After(deadline) {
			break
		}
	}
	assert.Equal(t, []string{"bad"}, restarting, "the one restarting over and over")

	note()
	require.NoError(t, c.Down(ctx, workspace))
	down = true
	_, err = c.Exec(ctx, workspace, "db", "true")
	require.Error(t, err, "Down removes them")
	assert.Empty(t, volumes.Left(t, held), "with the volumes they held, those made again and those removed with them")
}

// freePort is a port of the loopback nothing listens on.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(services.Loopback, "0"))
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())
	return port
}
