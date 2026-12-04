// Package compose runs the containers of each workspace as a project of docker compose, on the
// engine of OrbStack when the Mac has it, else on the engine of Docker.
package compose

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/hubloo/colony/internal/machine/darwin"
	"github.com/hubloo/colony/internal/services"
)

// FileName is the compose file of a workspace, in its folder.
const FileName = "compose.yaml"

// systemSocket is the socket of an engine of the system.
const systemSocket = "/var/run/docker.sock"

// ErrInvalidName is returned for a workspace or a service whose name would not keep its containers
// apart from those of another.
var ErrInvalidName = errors.New("INVALID_CONTAINER_NAME")

// Project is the compose project of a workspace.
func Project(workspace string) string { return "colony-" + workspace }

// Name is the name of the container of a service of a workspace, which docker reaches it by: much
// faster than through compose, for the many commands Colony runs in a container. A dot, which
// neither a workspace nor a service holds, keeps it apart from the container of any other
// workspace.
func Name(workspace, service string) string { return Project(workspace) + "." + service }

// name is a lowercase name, of letters, digits, - and _, which compose takes as a project and no
// dot breaks.
var name = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// checkNames refuses a workspace or a service its containers could not be told apart by.
func checkNames(workspace string, services ...string) error {
	for _, n := range append([]string{workspace}, services...) {
		if !name.MatchString(n) {
			return fmt.Errorf("%w: %q, lowercase letters, digits, - and _", ErrInvalidName, n)
		}
	}
	return nil
}

type compose struct {
	docker  string
	socket  string
	environ []string
}

// New returns the Containers of docker compose, on the engine Engine finds in home. Docker runs
// with the variables of environ it needs alone (dockerEnv), the folder of its program first on its
// PATH, where its plugins and helpers are.
func New(home string, environ []string) services.Containers {
	docker, socket := Engine(home)
	return &compose{docker: docker, socket: socket, environ: withPathFirst(dockerEnv(environ), filepath.Dir(docker))}
}

// dockerVariables are the variables of the service docker runs with: where to find its programs,
// its configuration and its credentials, never a variable a compose file could read, nor one
// naming another engine than the socket Colony names.
var dockerVariables = []string{"PATH", "HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "LC_ALL", "DOCKER_CONFIG"}

// dockerEnv is the part of environ docker runs with.
func dockerEnv(environ []string) []string {
	var out []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(dockerVariables, name) {
			out = append(out, kv)
		}
	}
	return out
}

// Engine finds the docker program and the socket of the engine of the Mac: OrbStack's when it
// runs, else Docker Desktop's, else the socket of the system. The program is docker on the PATH,
// else the one of OrbStack. The socket is always named, never the docker context the user chose,
// which may be another machine.
func Engine(home string) (program, socket string) {
	program = darwin.OrbStackProgram("docker")
	for _, socket := range []string{
		filepath.Join(home, ".orbstack", "run", "docker.sock"),
		filepath.Join(home, ".docker", "run", "docker.sock"),
	} {
		if _, err := os.Stat(socket); err == nil {
			return program, socket
		}
	}
	return program, systemSocket
}

// withPathFirst is environ with dir first on its PATH.
func withPathFirst(environ []string, dir string) []string {
	out := make([]string, 0, len(environ)+1)
	found := false
	for _, kv := range environ {
		if path, ok := strings.CutPrefix(kv, "PATH="); ok {
			kv, found = "PATH="+dir+string(os.PathListSeparator)+path, true
		}
		out = append(out, kv)
	}
	if !found {
		out = append(out, "PATH="+dir)
	}
	return out
}

// run runs docker on the socket of the engine and returns what it printed.
func (c *compose) run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.docker, append([]string{"--host", "unix://" + c.socket}, args...)...) //nolint:gosec // the fixed commands of Colony
	cmd.Env = c.environ
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, text)
	}
	return text, nil
}

func (c *compose) file(p services.Project) string { return filepath.Join(p.Folder, FileName) }

// Up writes the compose file of a workspace in its folder and brings its project to it. The
// containers the project no longer has are removed with their anonymous volumes first.
func (c *compose) Up(ctx context.Context, p services.Project) error {
	names := make([]string, 0, len(p.Containers))
	for _, container := range p.Containers {
		names = append(names, container.Name)
	}
	if err := checkNames(p.Workspace, names...); err != nil {
		return err
	}
	data, err := Render(p)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.Folder, 0o750); err != nil {
		return fmt.Errorf("compose of %s: %w", p.Workspace, err)
	}
	if err := os.WriteFile(c.file(p), data, 0o600); err != nil {
		return fmt.Errorf("compose of %s: %w", p.Workspace, err)
	}
	running, err := c.containers(ctx, p.Workspace)
	if err != nil {
		return err
	}
	kept := make([]string, 0, len(names))
	for _, n := range names {
		kept = append(kept, Name(p.Workspace, n))
	}
	if err := c.remove(ctx, slices.DeleteFunc(running, func(n string) bool { return slices.Contains(kept, n) })); err != nil {
		return err
	}
	_, err = c.run(ctx, "compose", "-p", Project(p.Workspace), "-f", c.file(p), "up", "--detach", "--wait", "--remove-orphans")
	return err
}

// containers lists the containers of the project of a workspace, by name, running or not.
func (c *compose) containers(ctx context.Context, workspace string) ([]string, error) {
	out, err := c.run(ctx, "ps", "--all", "--filter", "label=com.docker.compose.project="+Project(workspace), "--format", "{{.Names}}")
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

// remove removes containers and their anonymous volumes, which removing a container alone leaves
// behind.
func (c *compose) remove(ctx context.Context, containers []string) error {
	if len(containers) == 0 {
		return nil
	}
	_, err := c.run(ctx, append([]string{"rm", "--force", "--volumes"}, containers...)...)
	return err
}

// Restarting lists the containers of a workspace restarting over and over.
func (c *compose) Restarting(ctx context.Context, p services.Project) ([]string, error) {
	if err := checkNames(p.Workspace); err != nil {
		return nil, err
	}
	out, err := c.run(ctx, "compose", "-p", Project(p.Workspace), "-f", c.file(p), "ps", "--status", "restarting", "--services")
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

// Renew makes containers of a workspace again: removed with their anonymous volumes, then
// brought up fresh.
func (c *compose) Renew(ctx context.Context, p services.Project, names []string) error {
	if err := checkNames(p.Workspace, names...); err != nil {
		return err
	}
	project := []string{"compose", "-p", Project(p.Workspace), "-f", c.file(p)}
	if _, err := c.run(ctx, slices.Concat(project, []string{"rm", "--stop", "--force", "--volumes"}, names)...); err != nil {
		return err
	}
	_, err := c.run(ctx, slices.Concat(project, []string{"up", "--detach", "--wait"}, names)...)
	return err
}

// Exec runs a command in a container of a workspace, with no terminal.
func (c *compose) Exec(ctx context.Context, workspace, container string, args ...string) (string, error) {
	if err := checkNames(workspace, container); err != nil {
		return "", err
	}
	return c.run(ctx, append([]string{"exec", Name(workspace, container)}, args...)...)
}

// Copy copies a file of the Mac into a container of a workspace.
func (c *compose) Copy(ctx context.Context, workspace, container, src, dst string) error {
	if err := checkNames(workspace, container); err != nil {
		return err
	}
	_, err := c.run(ctx, "cp", src, Name(workspace, container)+":"+dst)
	return err
}

// Down removes the containers of a workspace with their anonymous volumes, then what compose made
// for them.
func (c *compose) Down(ctx context.Context, workspace string) error {
	if err := checkNames(workspace); err != nil {
		return err
	}
	running, err := c.containers(ctx, workspace)
	if err != nil {
		return err
	}
	if err := c.remove(ctx, running); err != nil {
		return err
	}
	_, err = c.run(ctx, "compose", "-p", Project(workspace), "down", "--volumes", "--remove-orphans")
	return err
}

type file struct {
	Name     string             `yaml:"name"`
	Services map[string]service `yaml:"services"`
}

type service struct {
	Image         string            `yaml:"image"`
	ContainerName string            `yaml:"container_name"`
	Environment   map[string]string `yaml:"environment,omitempty"`
	Command       []string          `yaml:"command,omitempty"`
	Ports         []string          `yaml:"ports,omitempty"`
	MemLimit      string            `yaml:"mem_limit,omitempty"`
	ShmSize       string            `yaml:"shm_size,omitempty"`
	Volumes       []string          `yaml:"volumes,omitempty"`
	Restart       string            `yaml:"restart"`
	Labels        map[string]string `yaml:"labels,omitempty"`
	Healthcheck   *healthcheck      `yaml:"healthcheck,omitempty"`
}

// healthcheck says when a container is ready: up --wait waits for it, so that no command reaches
// a database still starting.
type healthcheck struct {
	Test          []string `yaml:"test"`
	Interval      string   `yaml:"interval"`
	Timeout       string   `yaml:"timeout"`
	Retries       int      `yaml:"retries"`
	StartPeriod   string   `yaml:"start_period"`
	StartInterval string   `yaml:"start_interval"`
}

// literal escapes the $ of a value: compose reads ${…} in its file as a variable of its own
// environment, and a value of a colony.yaml reaches a container as it is written.
func literal(s string) string { return strings.ReplaceAll(s, "$", "$$") }

func literals(values []string) []string {
	if values == nil {
		return nil
	}
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = literal(v)
	}
	return out
}

func literalMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	out := make(map[string]string, len(values))
	for k, v := range values {
		out[literal(k)] = literal(v)
	}
	return out
}

// Render is the compose file of the project of a workspace: each container restarted unless
// stopped, its ports published on the loopback alone, every value as it is written.
func Render(p services.Project) ([]byte, error) {
	f := file{Name: literal(Project(p.Workspace)), Services: map[string]service{}}
	for _, c := range p.Containers {
		s := service{
			Image:         literal(c.Image),
			ContainerName: literal(Name(p.Workspace, c.Name)),
			Environment:   literalMap(c.Env),
			Command:       literals(c.Command),
			Restart:       "unless-stopped",
			Labels:        literalMap(c.Labels),
		}
		if c.Memory > 0 {
			s.MemLimit = megabytes(int64(c.Memory))
		}
		if c.Shm > 0 {
			s.ShmSize = megabytes(int64(c.Shm))
		}
		for _, port := range c.Ports {
			s.Ports = append(s.Ports, services.Loopback+":"+strconv.Itoa(port.Host)+":"+strconv.Itoa(port.Container))
		}
		for _, m := range c.Mounts {
			volume := literal(m.Source) + ":" + literal(m.Target)
			if m.ReadOnly {
				volume += ":ro"
			}
			s.Volumes = append(s.Volumes, volume)
		}
		if len(c.Ready) > 0 {
			s.Healthcheck = &healthcheck{
				Test: append([]string{"CMD"}, literals(c.Ready)...), Interval: "2s", Timeout: "5s", Retries: 60,
				StartPeriod: "60s", StartInterval: "500ms",
			}
		}
		f.Services[literal(c.Name)] = s
	}
	out, err := yaml.MarshalWithOptions(f, yaml.UseLiteralStyleIfMultiline(true))
	if err != nil {
		return nil, fmt.Errorf("compose of %s: %w", p.Workspace, err)
	}
	return out, nil
}

func megabytes(bytes int64) string { return strconv.FormatInt(bytes>>20, 10) + "m" }
