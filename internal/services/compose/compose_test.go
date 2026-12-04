package compose_test

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/services"
	"github.com/hubloo/colony/internal/services/compose"
	"github.com/hubloo/colony/internal/services/servicestest"
)

// image is the image of Postgres the tests run, when the engine holds it already: a test never
// downloads one.
const image = "postgres:18.1-alpine"

// engine skips the test unless an engine answers on the Mac and holds image.
func engine(t *testing.T) (home string) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home to find an engine of containers in")
	}
	docker, socket := compose.Engine(home)
	if _, err := os.Stat(socket); err != nil {
		t.Skip("no engine of containers on this Mac")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, docker, "--host", "unix://"+socket, "image", "inspect", image).Run(); err != nil {
		t.Skipf("the engine of containers does not answer or holds no %s: docker pull %s", image, image)
	}
	return home
}

func TestTheContractOfContainers(t *testing.T) {
	t.Parallel()
	home := engine(t)
	servicestest.Run(t, func(*testing.T) services.Containers {
		return compose.New(home, os.Environ())
	}, image, volumes(home))
}

// volumes looks at the volumes of the engine with docker itself.
func volumes(home string) servicestest.Volumes {
	docker, socket := compose.Engine(home)
	run := func(t *testing.T, args ...string) (string, error) {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), docker, append([]string{"--host", "unix://" + socket}, args...)...).Output()
		return strings.TrimSpace(string(out)), err
	}
	return servicestest.Volumes{
		Of: func(t *testing.T, workspace string) []string {
			t.Helper()
			ids, err := run(t, "ps", "--all", "--quiet", "--filter", "label=com.docker.compose.project="+compose.Project(workspace))
			require.NoError(t, err)
			if ids == "" {
				return nil
			}
			out, err := run(t, append([]string{"inspect", "--format", `{{range .Mounts}}{{if eq .Type "volume"}}{{.Name}} {{end}}{{end}}`}, strings.Fields(ids)...)...)
			require.NoError(t, err)
			return strings.Fields(out)
		},
		Left: func(t *testing.T, names []string) []string {
			t.Helper()
			var left []string
			for _, name := range names {
				if _, err := run(t, "volume", "inspect", name); err == nil {
					left = append(left, name)
				}
			}
			return left
		},
	}
}
