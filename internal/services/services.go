package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/env"
	"github.com/hubloo/colony/internal/machine"
	"github.com/hubloo/colony/internal/vars"
)

// Errors of the services.
var (
	// ErrNotOnMain is returned for a service the default branch of no repository of the workspace
	// declares: services take effect once merged.
	ErrNotOnMain = errors.New("SERVICE_NOT_ON_MAIN")
	// ErrGarage is returned when Garage answers what Colony cannot read.
	ErrGarage = errors.New("GARAGE_UNREADABLE")
)

// Services runs the services of the workspaces of the Mac and gives each environment its part of
// them.
type Services interface {
	// Up starts the services of a workspace, or changes them when the colony.yaml of the default
	// branch of one of its repositories changed them, and returns them.
	Up(ctx context.Context, workspace string) (map[string]Declared, error)
	// Share gives an environment its part of each service its colony.yaml uses, making it the
	// first time, and the values of ${services.…} that reach it.
	Share(ctx context.Context, workspace string, env Environment, f *colonyfile.File) (Share, error)
	// Release gives back the parts an environment holds.
	Release(ctx context.Context, workspace string, parts []Part) error
	// Address is where the Mac reaches a port of a service of a workspace.
	Address(workspace, service string, port int) (string, error)
	// Folder is the folder of a workspace under the root.
	Folder(workspace string) (string, error)
	// Generation names what the containers of a workspace hold: it changes each time they are made
	// again with fresh volumes.
	Generation(workspace string) string
	// RunSQL runs SQL files on a database of a postgres service, each in a transaction of its own;
	// with record, as migrations, each applied once.
	RunSQL(ctx context.Context, workspace, service, db string, files []string, record bool) error
	// Promote makes a template built under the name next the template, the previous one dropped.
	Promote(ctx context.Context, workspace, service, next, template string) error
	// DropDatabase removes a database, its connections ended.
	DropDatabase(ctx context.Context, workspace, service, db string) error
	// Catalog reads what the seed of a database made (colony_seed_catalog), of a kind or all.
	Catalog(ctx context.Context, workspace, service, db, kind string) ([]Entry, error)
	// Query runs one statement on a database in a read-only transaction and gives its rows as
	// text (ReadOnlyQuery).
	Query(ctx context.Context, workspace, service, db, statement string) (string, error)
	// Snapshot keeps the database of an environment in a service under a name, to restore later:
	// a part of the environment, given back with it.
	Snapshot(ctx context.Context, workspace string, env Environment, service, name string) error
	// Restore puts back the database of an environment in a service as a snapshot kept it.
	Restore(ctx context.Context, workspace string, env Environment, service, name string) error
}

// Workspaces gives the colony.yaml of the default branch of each repository of a workspace, by
// repository (owner/name): the services of a workspace are those its repositories declare there.
type Workspaces interface {
	Files(ctx context.Context, workspace string) (map[string]*colonyfile.File, error)
}

// Records keeps on the record of each environment the parts of the services it was given, before
// they are made: an environment gives back what was made for it, never what a colony.yaml that
// may have changed since declares, and takes up only what its record holds. Release is
// idempotent: a part given back already, or never made, is no error, so that a release that fails
// part way keeps every part on the record, and the next one gives them all back again.
type Records interface {
	// Held lists the parts the record of an environment holds.
	Held(ctx context.Context, env string) ([]Part, error)
	// Provisioned keeps parts on the record of an environment; a part kept twice is kept once.
	Provisioned(ctx context.Context, env string, parts []Part) error
}

// Environment is what the services know of an environment.
type Environment struct {
	Name string
	// Repo is the repository it works in (owner/name), which names the template of its database.
	Repo string
	// Redis is the number of its Redis database; none when zero.
	Redis int
	// Scenario is the scenario of seed its database is copied from; DefaultScenario when empty.
	Scenario string
	// Fresh names the command whose run gets a database of its own (database: fresh); empty for
	// the database of the environment.
	Fresh string
}

// DefaultScenario is the scenario of seed an environment starts from.
const DefaultScenario = "default"

// ScenarioOf is the scenario of seed of the environment.
func (e Environment) ScenarioOf() string {
	if e.Scenario == "" {
		return DefaultScenario
	}
	return e.Scenario
}

// Share is the part of the services of a workspace an environment holds: the values of
// ${services.…} its commands reach them with, and the parts Release gives back.
type Share struct {
	Values vars.Values
	Parts  []Part
}

// Part is what an environment holds of one service, as its record keeps it (env.Provisioned): its
// database, the number of its Redis database, its vhost, its bucket, its NATS account or its SMTP
// login, in a service of its workspace.
type Part = env.Provisioned

// Emptier empties a bucket of S3 with the key of its environment.
type Emptier func(ctx context.Context, endpoint, bucket, accessKey, secretKey string) error

// Options are what the services of the workspaces need.
type Options struct {
	// Paths are the folders of the root, which holds the folder of each workspace.
	Paths      machine.Paths
	Containers Containers
	Workspaces Workspaces
	Records    Records
	// Empty empties a bucket of Garage; nil is EmptyBucket.
	Empty Emptier
	// HTTP calls the API of Mailpit; nil is the default client.
	HTTP *http.Client
	// Now is the clock of the checks of the containers; nil is time.Now.
	Now func() time.Time
	// SampleEvery is the time between two looks at a container restarting, which must restart
	// at each of restartSamples looks to be made again; zero is DefaultSampleEvery.
	SampleEvery time.Duration
}

// A container is made again, its data lost, only once it was seen restarting restartSamples times
// in a row, DefaultSampleEvery apart: one that restarts once, or comes up slowly, keeps its data.
const (
	restartSamples     = 3
	DefaultSampleEvery = 5 * time.Second
)

// New returns the services of the workspaces under a root.
func New(o Options) Services {
	s := &workspaces{
		paths:       o.Paths,
		containers:  o.Containers,
		files:       o.Workspaces,
		records:     o.Records,
		empty:       o.Empty,
		http:        o.HTTP,
		now:         o.Now,
		sampleEvery: o.SampleEvery,
		spaces:      map[string]*workspace{},
	}
	if s.sampleEvery <= 0 {
		s.sampleEvery = DefaultSampleEvery
	}
	if s.empty == nil {
		s.empty = EmptyBucket
	}
	if s.http == nil {
		s.http = http.DefaultClient
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s
}

type workspaces struct {
	paths       machine.Paths
	containers  Containers
	files       Workspaces
	records     Records
	empty       Emptier
	http        *http.Client
	now         func() time.Time
	sampleEvery time.Duration

	// mu holds spaces.
	mu     sync.Mutex
	spaces map[string]*workspace
	// portsMu holds the ports files of the workspaces for one change at a time.
	portsMu sync.Mutex
	// natsMu holds the accounts files of NATS for one change at a time.
	natsMu sync.Mutex
}

// workspace is the state of the services of one workspace. Its lock holds its fields alone and is
// never held during a call to the containers: a slow container of one workspace holds no other,
// and two calls asking the same work wait for the one doing it.
type workspace struct {
	mu sync.Mutex
	// up is the hash of the project running, so that an unchanged one is not brought up again.
	up string
	// checked is when its containers were last looked at (heal).
	checked time.Time
	// starting is closed when the Up in flight ends; nil when none is.
	starting chan struct{}
	// made holds the parts already made (a database, a vhost, a bucket), and the keys of Garage.
	made map[string]string
	// renewals counts the times its containers were made again, and given the times each part was
	// given back: a part being made meanwhile is not kept as made.
	renewals int
	given    map[string]int
	// making holds the parts being made, each closed once it is.
	making map[string]chan struct{}
}

func (s *workspaces) workspace(name string) *workspace {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.spaces[name]
	if !ok {
		w = &workspace{made: map[string]string{}, making: map[string]chan struct{}{}, given: map[string]int{}}
		s.spaces[name] = w
	}
	return w
}

// Folder is the folder of a workspace under the root.
func (s *workspaces) Folder(workspace string) (string, error) {
	folder, err := s.paths.Workspace(workspace)
	if err != nil {
		return "", fmt.Errorf("the folder of a workspace: %w", err)
	}
	return folder, nil
}

// Up starts the services of a workspace, or changes them when its files changed, then makes what a
// typed service needs once (the user of LavinMQ, the layout of Garage). Calls for the same
// workspace at once wait for the one bringing it up.
func (s *workspaces) Up(ctx context.Context, name string) (map[string]Declared, error) {
	files, err := s.files.Files(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("the colony.yaml of the repositories of %s: %w", name, err)
	}
	declared, err := Collect(files)
	if err != nil {
		return nil, err
	}
	if len(declared) == 0 {
		return declared, nil
	}
	folder, err := s.Folder(name)
	if err != nil {
		return nil, err
	}
	published, err := s.publish(name, declared)
	if err != nil {
		return nil, err
	}
	p, err := project(name, declared, folder, published)
	if err != nil {
		return nil, err
	}
	described, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("project of %s: %w", name, err)
	}
	sum := sha256.Sum256(described)
	hash := hex.EncodeToString(sum[:])
	w := s.workspace(name)
	for {
		w.mu.Lock()
		if wait := w.starting; wait != nil {
			w.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, fmt.Errorf("wait for the services of %s: %w", name, ctx.Err())
			}
		}
		heal := w.up == hash
		if heal && s.now().Sub(w.checked) < healEvery {
			w.mu.Unlock()
			return declared, nil
		}
		if heal {
			w.checked = s.now()
		}
		done := make(chan struct{})
		w.starting = done
		w.mu.Unlock()

		err := s.bring(ctx, w, p, declared, heal)

		w.mu.Lock()
		if err == nil {
			w.up = hash
		}
		w.starting = nil
		close(done)
		w.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return declared, nil
	}
}

// bring starts the containers of a workspace, or heals those running, then prepares each typed
// service.
func (s *workspaces) bring(ctx context.Context, w *workspace, p Project, declared map[string]Declared, heal bool) error {
	if heal {
		renewed, err := s.renew(ctx, w, p)
		if err != nil || !renewed {
			return err
		}
	} else if err := s.start(ctx, w, p, declared); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		if err := s.prepare(ctx, p.Workspace, name, declared[name].Service.Type); err != nil {
			return err
		}
	}
	return nil
}

// start writes the files the services of a workspace mount and brings them up.
func (s *workspaces) start(ctx context.Context, w *workspace, p Project, declared map[string]Declared) error {
	if err := os.MkdirAll(filepath.Join(p.Folder, "data"), 0o750); err != nil {
		return fmt.Errorf("workspace %s: %w", p.Workspace, err)
	}
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		switch d := declared[name]; d.Service.Type {
		case S3:
			if err := garageConfig(p.Folder); err != nil {
				return err
			}
		case NATS:
			if err := s.natsConfig(p.Workspace, name, d.Service); err != nil {
				return err
			}
		}
	}
	err := s.containers.Up(ctx, p)
	if err == nil {
		return nil
	}
	// One restarting over and over is made again; one only slow to come up is not: its data stays.
	renewed, rerr := s.renew(ctx, w, p)
	switch {
	case rerr != nil:
		return rerr
	case !renewed:
		return fmt.Errorf("the services of %s: %w", p.Workspace, err)
	}
	return nil
}

// healEvery is how often the containers of a workspace running already are looked at.
const healEvery = time.Minute

// generationFile holds the generation of the data of a workspace (Generation).
const generationFile = "generation"

// Generation names what the containers of a workspace hold: it changes each time they are made
// again with fresh volumes, so that what was built on what they held (the databases of the
// environments migrated, the templates) is built again. Empty until the first time.
func (s *workspaces) Generation(workspace string) string {
	folder, err := s.Folder(workspace)
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(folder, generationFile)) //nolint:gosec // a file of the root
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// renew makes again, empty, the containers of a workspace restarting over and over: an engine
// stopped under a database run without fsync, it never starts again. Their data goes, in their
// anonymous volumes (Postgres up to 17 keeps it in one) and in data/ of the workspace: a new
// generation of the workspace, and the parts made in it made again. It says whether one was.
func (s *workspaces) renew(ctx context.Context, w *workspace, p Project) (bool, error) {
	restarting := s.restarting(ctx, p)
	if len(restarting) == 0 {
		return false, nil
	}
	if err := writeFile(filepath.Join(p.Folder, generationFile), []byte(rand.Text()+"\n"), 0o600); err != nil {
		return true, fmt.Errorf("generation of %s: %w", p.Workspace, err)
	}
	w.mu.Lock()
	clear(w.made)
	w.renewals++
	w.mu.Unlock()
	for _, name := range restarting {
		// A name the engine gave: only the folder of a service, never data/ itself nor out of it.
		if err := checkService(name); err != nil {
			return true, fmt.Errorf("data of %q: %w", name, err)
		}
		data, err := inside(p.Folder, "data", name)
		if err != nil {
			return true, err
		}
		if err := os.RemoveAll(data); err != nil {
			return true, fmt.Errorf("data of %s: %w", name, err)
		}
	}
	if err := s.containers.Renew(ctx, p, restarting); err != nil {
		return true, fmt.Errorf("make again %s of %s: %w", strings.Join(restarting, ", "), p.Workspace, err)
	}
	return true, nil
}

// restarting lists the containers of a workspace seen restarting at each of restartSamples looks,
// sampleEvery apart. A look that fails changes nothing: the commands say what they reach.
func (s *workspaces) restarting(ctx context.Context, p Project) []string {
	var restarting []string
	for i := range restartSamples {
		if i > 0 {
			select {
			case <-time.After(s.sampleEvery):
			case <-ctx.Done():
				return nil
			}
		}
		seen, err := s.containers.Restarting(ctx, p)
		if err != nil {
			return nil
		}
		if i > 0 {
			seen = slices.DeleteFunc(seen, func(name string) bool { return !slices.Contains(restarting, name) })
		}
		if restarting = seen; len(restarting) == 0 {
			return nil
		}
	}
	return restarting
}

// garageConfig writes the configuration of the Garage of a workspace once, with a secret of its
// own; it never changes after, or Garage would no longer read its data.
func garageConfig(folder string) error {
	path := filepath.Join(folder, "garage.toml")
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	if err := writeFile(path, GarageConfig(hex.EncodeToString(secret)), 0o600); err != nil {
		return fmt.Errorf("garage config: %w", err)
	}
	return nil
}

// prepare makes, once per start, what a typed service needs before environments use it.
func (s *workspaces) prepare(ctx context.Context, workspace, service, kind string) error {
	switch kind {
	case AMQP:
		if _, err := s.exec(ctx, workspace, service, "lavinmqctl", "add_user", User, Password); err != nil && !strings.Contains(err.Error(), "exists") {
			return err
		}
		_, err := s.exec(ctx, workspace, service, "lavinmqctl", "set_user_tags", User, "administrator")
		return err
	case S3:
		layout, err := s.exec(ctx, workspace, service, "/garage", "layout", "show")
		if err != nil {
			return err
		}
		if !strings.Contains(layout, "No nodes currently have a role") {
			return nil
		}
		status, err := s.exec(ctx, workspace, service, "/garage", "node", "id", "--quiet")
		if err != nil {
			return err
		}
		node, _, _ := strings.Cut(strings.TrimSpace(status), "@")
		if _, err := s.exec(ctx, workspace, service, "/garage", "layout", "assign", "--zone", "colony", "--capacity", "100G", node); err != nil {
			return err
		}
		_, err = s.exec(ctx, workspace, service, "/garage", "layout", "apply", "--version", "1")
		return err
	}
	return nil
}

// Share gives the variables of the services of an environment, making its part of each first.
func (s *workspaces) Share(ctx context.Context, workspace string, e Environment, f *colonyfile.File) (Share, error) {
	share := Share{Values: vars.Values{}}
	if !f.Containers() {
		return share, nil
	}
	declared, err := s.Up(ctx, workspace)
	if err != nil {
		return Share{}, err
	}
	for _, name := range slices.Sorted(maps.Keys(f.Services)) {
		if !f.Services[name].Container() {
			continue
		}
		d, ok := declared[name]
		if !ok {
			return Share{}, fmt.Errorf("%w: %s, services take effect once merged", ErrNotOnMain, name)
		}
		address, err := s.Address(workspace, name, Port(d.Service))
		if err != nil {
			return Share{}, err
		}
		host, port, _ := net.SplitHostPort(address)
		set := func(field, value string) { share.Values["services."+name+"."+field] = value }
		set("host", host)
		set("port", port)
		part := func(value string) Part { return Part{Service: name, Type: d.Service.Type, Name: value} }
		var held *Part
		switch d.Service.Type {
		case Postgres:
			db := Database(e.Name)
			if f.Database != nil && f.Database.Service == name {
				db = DatabaseOf(e)
			}
			p := part(db)
			held = &p
			if err := s.database(ctx, workspace, e, p, templateOf(e, f, name), d.Service.Extensions); err != nil {
				return Share{}, err
			}
			set("database", db)
			set("user", User)
			set("password", Password)
			set("url", postgresURL(host, port, db))
		case Redis:
			if e.Redis > 0 {
				p := part(strconv.Itoa(e.Redis))
				held = &p
				if _, err := s.once(ctx, workspace, p, func() (string, error) { return "", s.hold(ctx, workspace, e, p) }); err != nil {
					return Share{}, err
				}
			}
			set("database", strconv.Itoa(e.Redis))
			set("prefix", e.Name+":")
			set("url", fmt.Sprintf("redis://%s:%s/%d", host, port, e.Redis))
		case AMQP:
			p := part(e.Name)
			held = &p
			if err := s.vhost(ctx, workspace, e, p); err != nil {
				return Share{}, err
			}
			set("vhost", e.Name)
			set("user", User)
			set("password", Password)
			set("url", fmt.Sprintf("amqp://%s:%s@%s:%s/%s", User, Password, host, port, e.Name))
		case S3:
			p := part(Bucket(e.Name))
			held = &p
			id, secret, err := s.bucket(ctx, workspace, e, p)
			if err != nil {
				return Share{}, err
			}
			set("endpoint", "http://"+host+":"+port)
			set("bucket", p.Name)
			set("access_key", id)
			set("secret_key", secret)
			set("region", Region)
		case SMTP:
			p := part(e.Name)
			held = &p
			if _, err := s.once(ctx, workspace, p, func() (string, error) { return "", s.hold(ctx, workspace, e, p) }); err != nil {
				return Share{}, err
			}
			set("url", fmt.Sprintf("smtp://%s:%s@%s:%s", e.Name, User, host, port))
		case NATS:
			p := part(Account(e.Name))
			held = &p
			password, err := s.account(ctx, workspace, e, p)
			if err != nil {
				return Share{}, err
			}
			set("user", p.Name)
			set("password", password)
			set("url", fmt.Sprintf("nats://%s:%s@%s:%s", p.Name, password, host, port))
		case AnyImage:
			set("url", "http://"+host+":"+port)
		}
		if held != nil {
			share.Parts = append(share.Parts, *held)
		}
	}
	return share, nil
}

// hold makes sure the record of an environment holds a part before the part is made or taken up.
// A part its record does not hold yet is kept on it, and what a container holds under its name is
// a leftover of another environment, gone: it is given back first, so that the environment starts
// from its own. A template is no environment and has no record.
func (s *workspaces) hold(ctx context.Context, workspace string, e Environment, p Part) error {
	if strings.HasPrefix(e.Name, TemplatePrefix) || s.records == nil {
		return nil
	}
	held, err := s.records.Held(ctx, e.Name)
	if err != nil {
		return fmt.Errorf("the record of %s: %w", e.Name, err)
	}
	if slices.Contains(held, p) {
		return nil
	}
	// Given back before it is kept: a give-back that fails leaves the record without it, and the
	// next try gives it back again rather than take up what another environment left.
	if err := s.release(ctx, workspace, p); err != nil {
		return fmt.Errorf("give back what %s holds before %s takes it: %w", p.Name, e.Name, err)
	}
	if err := s.records.Provisioned(ctx, e.Name, []Part{p}); err != nil {
		return fmt.Errorf("keep %s of %s on the record of %s: %w", p.Name, p.Service, e.Name, err)
	}
	return nil
}

// exec runs a command in a service of a workspace.
func (s *workspaces) exec(ctx context.Context, workspace, service string, args ...string) (string, error) {
	out, err := s.containers.Exec(ctx, workspace, service, args...)
	if err != nil {
		return "", fmt.Errorf("%s of %s: %w", service, workspace, err)
	}
	return out, nil
}

// partKey is the key of a part in what a workspace made.
func partKey(p Part) string { return p.Service + "/" + p.Name }

// once makes a part of a workspace the first time only, and keeps what it gave. Calls asking the
// same part at once wait for the one making it, no lock held meanwhile.
func (s *workspaces) once(ctx context.Context, workspace string, p Part, build func() (string, error)) (string, error) {
	w := s.workspace(workspace)
	key := partKey(p)
	for {
		w.mu.Lock()
		if value, ok := w.made[key]; ok {
			w.mu.Unlock()
			return value, nil
		}
		if wait, ok := w.making[key]; ok {
			w.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return "", fmt.Errorf("wait for %s of %s: %w", p.Name, p.Service, ctx.Err())
			}
		}
		done := make(chan struct{})
		w.making[key] = done
		renewals, given := w.renewals, w.given[key]
		w.mu.Unlock()

		value, err := build()

		w.mu.Lock()
		delete(w.making, key)
		if err == nil && renewals == w.renewals && given == w.given[key] {
			w.made[key] = value
		}
		close(done)
		w.mu.Unlock()
		return value, err
	}
}

// gone drops a part given back from what a workspace made, so that it is made again when asked,
// and so that one being made meanwhile is not kept as made.
func (s *workspaces) gone(workspace string, p Part) {
	w := s.workspace(workspace)
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.made, partKey(p))
	w.given[partKey(p)]++
}

var identifier = regexp.MustCompile(`^[a-z0-9_]+$`)

// templateOf is the template the database of an environment is copied from: the one of the group
// and scenario of its repository, for the service its database section names; none for a template
// itself.
func templateOf(e Environment, f *colonyfile.File, service string) string {
	if strings.HasPrefix(e.Name, TemplatePrefix) || f.Database == nil || f.Database.Service != service || e.Repo == "" {
		return ""
	}
	return Template(Group(e.Repo, f.Database.SharedWith), e.ScenarioOf())
}

// database makes the database of an environment, a copy of its template when there is one, with
// the extensions its repositories declare.
func (s *workspaces) database(ctx context.Context, workspace string, e Environment, p Part, from string, extensions []string) error {
	if !identifier.MatchString(p.Name) {
		return fmt.Errorf("database %q: not an identifier", p.Name)
	}
	for _, x := range extensions {
		if !identifier.MatchString(x) {
			return fmt.Errorf("extension %q: not an identifier", x)
		}
	}
	_, err := s.once(ctx, workspace, p, func() (string, error) {
		if err := s.hold(ctx, workspace, e, p); err != nil {
			return "", err
		}
		found, err := s.exists(ctx, workspace, p.Service, p.Name)
		if err != nil {
			return "", err
		}
		if !found {
			copied := false
			if from != "" {
				template, err := s.exists(ctx, workspace, p.Service, from)
				if err != nil {
					return "", err
				}
				if template {
					if err := s.copyDatabase(ctx, workspace, p.Service, from, p.Name); err != nil {
						return "", err
					}
					copied = true
				}
			}
			if !copied {
				if _, err := s.psql(ctx, workspace, p.Service, User, "-c", `CREATE DATABASE "`+p.Name+`"`); err != nil {
					return "", err
				}
			}
		}
		for _, x := range extensions {
			if _, err := s.psql(ctx, workspace, p.Service, p.Name, "-c", "CREATE EXTENSION IF NOT EXISTS "+x); err != nil {
				return "", err
			}
		}
		return "", nil
	})
	return err
}

// vhost makes the vhost of an environment in LavinMQ, open to the user of Colony.
func (s *workspaces) vhost(ctx context.Context, workspace string, e Environment, p Part) error {
	_, err := s.once(ctx, workspace, p, func() (string, error) {
		if err := s.hold(ctx, workspace, e, p); err != nil {
			return "", err
		}
		if _, err := s.exec(ctx, workspace, p.Service, "lavinmqctl", "add_vhost", p.Name); err != nil && !strings.Contains(err.Error(), "exists") {
			return "", err
		}
		_, err := s.exec(ctx, workspace, p.Service, "lavinmqctl", "set_permissions", "-p", p.Name, User, ".*", ".*", ".*")
		return "", err
	})
	return err
}

var bucketUnsafe = regexp.MustCompile(`[^a-z0-9-]`)

// Bucket is the name of the bucket of an environment (S3 names: lowercase, digits, dashes).
func Bucket(env string) string {
	return derived("colony-", env, bucketUnsafe, "-")
}

var (
	keyID     = regexp.MustCompile(`(?m)^Key ID:\s*(\S+)`)
	keySecret = regexp.MustCompile(`(?m)^Secret key:\s*(\S+)`)
)

// bucket makes the bucket of an environment in Garage, with a key of its own allowed on it alone,
// and returns that key.
func (s *workspaces) bucket(ctx context.Context, workspace string, e Environment, p Part) (string, string, error) {
	key, err := s.once(ctx, workspace, p, func() (string, error) {
		if err := s.hold(ctx, workspace, e, p); err != nil {
			return "", err
		}
		info, err := s.exec(ctx, workspace, p.Service, "/garage", "key", "info", "--show-secret", p.Name)
		if err != nil {
			if _, err := s.exec(ctx, workspace, p.Service, "/garage", "bucket", "create", p.Name); err != nil && !strings.Contains(err.Error(), "already exists") {
				return "", err
			}
			if info, err = s.exec(ctx, workspace, p.Service, "/garage", "key", "create", p.Name); err != nil {
				return "", err
			}
			if _, err := s.exec(ctx, workspace, p.Service, "/garage", "bucket", "allow", "--read", "--write", "--owner", p.Name, "--key", p.Name); err != nil {
				return "", err
			}
		}
		id, secret := keyID.FindStringSubmatch(info), keySecret.FindStringSubmatch(info)
		if id == nil || secret == nil {
			return "", fmt.Errorf("%w: the key of %s", ErrGarage, p.Name)
		}
		return id[1] + "\n" + secret[1], nil
	})
	if err != nil {
		return "", "", err
	}
	id, secret, _ := strings.Cut(key, "\n")
	return id, secret, nil
}
