// Package services runs the containers of a workspace, one project per workspace behind the
// Containers of the Mac, and gives each environment its part of them: a database, a Redis
// database, a vhost, a bucket, a NATS account, the mails of its SMTP login (docs/services.md).
package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hubloo/colony/internal/colonyfile"
)

var (
	// ErrConflict is returned when two repositories of a workspace give one name two images.
	ErrConflict = errors.New("SERVICE_CONFLICT")
	// ErrInvalidService is returned for a service whose name is not one of a colony.yaml: it
	// would name a folder out of its workspace, or a container of another.
	ErrInvalidService = errors.New("INVALID_SERVICE")
)

// checkService refuses a service whose name a colony.yaml could not give.
func checkService(name string) error {
	if !colonyfile.ValidName(name) {
		return fmt.Errorf("%w: %q, lowercase letters, digits and dashes", ErrInvalidService, name)
	}
	return nil
}

// inside is the path of parts under folder, refused when it would leave it.
func inside(folder string, parts ...string) (string, error) {
	path := filepath.Join(append([]string{folder}, parts...)...)
	rel, err := filepath.Rel(folder, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %s leaves the folder of its workspace", ErrInvalidService, filepath.Join(parts...))
	}
	return path, nil
}

// Credentials of the typed services: local to the Mac, never reachable from outside it.
const (
	User     = "colony"
	Password = "colony-local"
)

// The types of services Colony runs in a container.
const (
	Postgres = "postgres"
	Redis    = "redis"
	AMQP     = "amqp"
	S3       = "s3"
	SMTP     = "smtp"
	NATS     = "nats"
	AnyImage = "container"
)

// defaultPorts are the ports each type listens on in its container.
var defaultPorts = map[string]int{
	Postgres: 5432,
	Redis:    6379,
	AMQP:     5672,
	S3:       3900,
	SMTP:     1025,
	NATS:     4222,
}

// Region is the S3 region of Garage.
const Region = "garage"

// Declared is a service of the workspace, with the repositories declaring it.
type Declared struct {
	Name    string
	Service colonyfile.Service
	Repos   []string
}

// Collect gathers the services the repositories of a workspace declare; the same name with
// another image in two of them is a conflict.
func Collect(files map[string]*colonyfile.File) (map[string]Declared, error) {
	all := map[string]Declared{}
	for _, repo := range slices.Sorted(maps.Keys(files)) {
		for _, name := range slices.Sorted(maps.Keys(files[repo].Services)) {
			s := files[repo].Services[name]
			if !s.Container() {
				continue
			}
			d, ok := all[name]
			if ok && (d.Service.Image != s.Image || d.Service.Type != s.Type) {
				return nil, fmt.Errorf("%w: %s is %s in %s and %s in %s", ErrConflict, name,
					d.Service.Image, strings.Join(d.Repos, ", "), s.Image, repo)
			}
			if !ok {
				d = Declared{Name: name, Service: s}
			}
			d.Service.Memory = max(d.Service.Memory, s.Memory)
			for _, e := range s.Extensions {
				if !slices.Contains(d.Service.Extensions, e) {
					d.Service.Extensions = append(d.Service.Extensions, e)
				}
			}
			d.Repos = append(d.Repos, repo)
			all[name] = d
		}
	}
	return all, nil
}

// Memory is the memory the services of workspaces declare on the default branch of their
// repositories, as they run: in each workspace, the largest a name is given (Collect), every
// workspace its own. The engine of containers takes it out of what the runs of the Mac may take.
func Memory(ctx context.Context, w Workspaces, workspaces []string) (colonyfile.Memory, error) {
	var total colonyfile.Memory
	for _, workspace := range workspaces {
		files, err := w.Files(ctx, workspace)
		if err != nil {
			return 0, fmt.Errorf("the colony.yaml of the repositories of %s: %w", workspace, err)
		}
		declared, err := Collect(files)
		if err != nil {
			return 0, err
		}
		for _, d := range declared {
			total += d.Service.Memory
		}
	}
	return total, nil
}

// Port is the port a service listens on in its container.
func Port(s colonyfile.Service) int {
	if s.Type == AnyImage {
		return s.Port
	}
	return defaultPorts[s.Type]
}

// readiness are the checks of the typed services, each verified on its image. Postgres is asked
// over TCP: the server its image runs to initialise a new cluster answers on its socket alone, and
// stops before the one that serves starts.
var readiness = map[string][]string{
	Postgres: {"pg_isready", "-h", "127.0.0.1", "-U", User, "-d", User},
	Redis:    {"redis-cli", "ping"},
	AMQP:     {"lavinmqctl", "list_vhosts"},
	S3:       {"/garage", "status"},
	SMTP:     {"/mailpit", "readyz"},
	NATS:     {"wget", "-q", "--spider", "http://localhost:8222/healthz"},
}

// Labels of the containers of Colony: every container carries LabelColony, and LabelRepos lists
// the repositories declaring it.
const (
	LabelColony = "colony"
	LabelRepos  = "colony.repos"
)

// project describes the containers of a workspace; folder holds their data and the
// configuration of Garage and of NATS; published gives the port on the loopback of each port of a
// service.
func project(workspace string, declared map[string]Declared, folder string, published map[string]int) (Project, error) {
	p := Project{Workspace: workspace, Folder: folder}
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		if err := checkService(name); err != nil {
			return Project{}, err
		}
		data, err := inside(folder, "data", name)
		if err != nil {
			return Project{}, err
		}
		nats, err := inside(folder, "nats", name)
		if err != nil {
			return Project{}, err
		}
		s := declared[name].Service
		c := Container{
			Name:   name,
			Image:  s.Image,
			Memory: s.Memory,
			Labels: map[string]string{LabelColony: "true", LabelRepos: strings.Join(declared[name].Repos, ",")},
			Ready:  readiness[s.Type],
		}
		for _, port := range containerPorts(s) {
			if host, ok := published[publishedKey(name, port)]; ok {
				c.Ports = append(c.Ports, Published{Host: host, Container: port})
			}
		}
		switch s.Type {
		case Postgres:
			c.Env = map[string]string{"POSTGRES_USER": User, "POSTGRES_PASSWORD": Password, "POSTGRES_DB": User}
			c.Command = append([]string{
				"postgres", "-c", "max_connections=1000", "-c", "fsync=off", "-c", "synchronous_commit=off",
				"-c", "full_page_writes=off",
			}, s.Args...)
			c.Shm = 256 << 20
			c.Mounts = []Mount{{Source: data, Target: "/var/lib/postgresql"}}
		case Redis:
			maxMemory := strconv.FormatInt(int64(s.Memory)*9/10>>20, 10) + "mb"
			c.Command = []string{
				"redis-server", "--databases", strconv.Itoa(RedisDatabases), "--maxmemory", maxMemory,
				"--maxmemory-policy", "allkeys-lru", "--save", "", "--appendonly", "no",
			}
		case AMQP:
			c.Mounts = []Mount{{Source: data, Target: "/var/lib/lavinmq"}}
		case S3:
			c.Mounts = []Mount{
				{Source: data, Target: "/var/lib/garage"},
				{Source: filepath.Join(folder, "garage.toml"), Target: "/etc/garage.toml", ReadOnly: true},
			}
		case SMTP:
			c.Env = map[string]string{"MP_SMTP_AUTH_ACCEPT_ANY": "1", "MP_SMTP_AUTH_ALLOW_INSECURE": "1"}
		case NATS:
			c.Command = []string{"-c", "/etc/colony-nats/nats.conf"}
			c.Mounts = []Mount{
				{Source: nats, Target: "/etc/colony-nats", ReadOnly: true},
				{Source: data, Target: "/data"},
			}
		case AnyImage:
			c.Env = s.Env
			c.Command = s.Args
		}
		p.Containers = append(p.Containers, c)
	}
	return p, nil
}

// RedisDatabases is how many databases the Redis of a workspace has: one per environment.
const RedisDatabases = 256

var unsafeName = regexp.MustCompile(`[^a-z0-9_]`)

// hashLength is how many hexadecimal digits of the hash of its original a derived name ends with.
const hashLength = 10

// maxName is the longest name of a database of Postgres, of a bucket of S3, in bytes.
const maxName = 63

// derived is a name Colony gives a part of a service from an original: the prefix, the original
// lowercased with each character unsafe matches replaced by sep and cut to fit maxName, then sep
// and a short hash of the exact original. It reads like its original, and two originals never
// share it, however alike they read.
func derived(prefix, original string, unsafe *regexp.Regexp, sep string) string {
	sum := sha256.Sum256([]byte(original))
	readable := unsafe.ReplaceAllString(strings.ToLower(original), sep)
	if room := maxName - len(prefix) - len(sep) - hashLength; len(readable) > room {
		readable = readable[:room]
	}
	return prefix + readable + sep + hex.EncodeToString(sum[:])[:hashLength]
}

// Database is the name of the database of an environment.
func Database(env string) string {
	return derived("t_", env, unsafeName, "_")
}

// freshSeparator separates the name of an environment from the command of a fresh run: no name of
// an environment holds it.
const freshSeparator = ":fresh:"

// DatabaseOf is the database an environment reaches: the throwaway one of the command it names
// (database: fresh), else its own.
func DatabaseOf(e Environment) string {
	if e.Fresh == "" {
		return Database(e.Name)
	}
	return Database(e.Name + freshSeparator + e.Fresh)
}

// GarageConfig is the configuration of the Garage of a workspace: one node, its data in the folder
// of the workspace, its secret its own.
func GarageConfig(secret string) []byte {
	return []byte(`metadata_dir = "/var/lib/garage/meta"
data_dir = "/var/lib/garage/data"
db_engine = "sqlite"
replication_factor = 1
rpc_bind_addr = "[::]:3901"
rpc_public_addr = "127.0.0.1:3901"
rpc_secret = "` + secret + `"

[s3_api]
s3_region = "` + Region + `"
api_bind_addr = "[::]:3900"
root_domain = ".s3.garage.localhost"
`)
}
