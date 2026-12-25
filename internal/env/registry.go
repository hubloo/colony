package env

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
)

// Errors of the registry.
var (
	ErrEnvExists   = errors.New("ENV_EXISTS")
	ErrEnvNotFound = errors.New("ENV_NOT_FOUND")
	ErrInvalidName = errors.New("INVALID_ENV_NAME")
	ErrNoPorts     = errors.New("NO_PORTS_LEFT")
	ErrNoRedis     = errors.New("NO_REDIS_DATABASE_LEFT")
)

// RedisDatabases is how many databases the Redis of a workspace has; 0 is never given.
const RedisDatabases = 256

// Ports of the environments: blocks of BlockSize from FirstPort, up to LastPort.
const (
	FirstPort = 20000
	LastPort  = 29999
	BlockSize = 10
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// ValidName says whether a name can name an environment (a session, a task, a slug).
func ValidName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("%w: %q, lowercase letters, digits, - and _", ErrInvalidName, name)
	}
	return nil
}

// Record is what the registry keeps of an environment.
type Record struct {
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
	// Workspace is the workspace of its repository, whose services it shares.
	Workspace string         `json:"workspace,omitempty"`
	Checkouts []Checkout     `json:"checkouts"`
	Block     int            `json:"block"`
	Ports     map[string]int `json:"ports"`
	// Redis is the number of the Redis database of the environment.
	Redis int    `json:"redis"`
	State string `json:"state"`
	// Since is when the environment entered its state.
	Since time.Time `json:"since"`
	// Installed is the key of the install files its worktree was last installed for.
	Installed string `json:"installed,omitempty"`
	// Data is the scenario of seed its database was copied from; default when empty.
	Data string `json:"data,omitempty"`
	// Migrated is the key of the migration files its database was last migrated for.
	Migrated string `json:"migrated,omitempty"`
	// Provisioned are the parts of the services of its workspace the environment was given, which
	// removing it gives back: what was given, never what a colony.yaml a branch changes declares.
	Provisioned []Provisioned `json:"provisioned,omitempty"`
	// Link is the path of the link to the worktree of its repository, which goes with it; none when
	// empty.
	Link string `json:"link,omitempty"`
	// Fresh names the command whose run gets a throwaway database (database: fresh), never kept;
	// empty for the database of the environment.
	Fresh string `json:"-"`
	// Trusted is base/, whose install and builds the environments are given: its commands read and
	// write caches of their own, which no environment reaches.
	Trusted bool `json:"-"`
}

// DefaultData is the scenario of seed an environment starts from.
const DefaultData = "default"

// Scenario is the scenario of seed of the environment.
func (r Record) Scenario() string {
	if r.Data == "" {
		return DefaultData
	}
	return r.Data
}

// States of an environment. A record is written creating before its worktree is made, so that
// the cleanup never takes the folder of an environment being made for one it has no record of; it
// is removing from the moment its removal starts until its record goes.
const (
	StateCreating = "creating"
	StateReady    = "ready"
	StateParked   = "parked"
	StateRemoving = "removing"
)

// Abandoned is how long a record stays creating or removing before the cleanup takes it for left
// by a Colony that stopped in the middle, and finishes its removal.
const Abandoned = time.Hour

// Unfinished says whether a record was left creating or removing for longer than Abandoned.
func (r Record) Unfinished(now time.Time) bool {
	return (r.State == StateCreating || r.State == StateRemoving) && r.Since.Before(now.Add(-Abandoned))
}

// Checkout is the worktree of a repository in an environment.
type Checkout struct {
	Repo   string `json:"repo"`
	Path   string `json:"path"`
	Branch string `json:"branch"`
	// Start is the commit the worktree started from.
	Start string `json:"start"`
	// ReadOnly is a dependency, frozen on a commit.
	ReadOnly bool `json:"read_only"`
	// Base is what the work is checked against (colony check): a ref of origin, its default
	// branch when empty.
	Base string `json:"base,omitempty"`
}

// Provisioned is a part of a service of its workspace an environment was given, recorded before
// it is made: the one model of a part, which the services give and release.
type Provisioned struct {
	// Service is the name of the service in the colony.yaml it was given from.
	Service string `json:"service"`
	// Type is the type of the service (postgres, redis, amqp, s3, smtp, nats, container, mock).
	Type string `json:"type"`
	// Name is what the environment was given in it: its database, the number of its Redis
	// database, its vhost, its bucket, its NATS account or its SMTP login.
	Name string `json:"name"`
}

// Registry keeps the records of the environments of a Mac.
type Registry interface {
	// Lock holds the registry for one change at a time, across processes, until unlock. It is held
	// for reading and writing records only, never during slow work.
	Lock() (unlock func(), err error)
	// Load reads the record of an environment; ErrEnvNotFound when there is none, ErrInvalidName
	// for a name no environment can have.
	Load(name string) (Record, error)
	// Save writes a record whole, never half.
	Save(rec Record) error
	// Delete removes the record of an environment; one already gone is no error.
	Delete(name string) error
	// List returns every record, by name.
	List() ([]Record, error)
}

// FreeBlock returns the first block of ports no record holds; read the records under the lock.
func FreeBlock(records []Record) (int, error) {
	used := make([]int, 0, len(records))
	for _, rec := range records {
		used = append(used, rec.Block)
	}
	for block := FirstPort; block+BlockSize-1 <= LastPort; block += BlockSize {
		if !slices.Contains(used, block) {
			return block, nil
		}
	}
	return 0, ErrNoPorts
}

// FreeRedis returns the first Redis database no record holds; read the records under the lock.
func FreeRedis(records []Record) (int, error) {
	used := map[int]bool{}
	for _, rec := range records {
		used[rec.Redis] = true
	}
	for db := 1; db < RedisDatabases; db++ {
		if !used[db] {
			return db, nil
		}
	}
	return 0, ErrNoRedis
}
