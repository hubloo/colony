// Package colonyfile reads colony.yaml, the file at the root of a repository that declares
// everything its work needs on a Mac: toolchains, install, variables, values generated, mocks,
// commands, processes, the repositories it runs with, devices, cleanup, and with later versions of
// Colony its containers, data and builds (docs/colony-yaml.md).
// Nothing a file does not declare runs through Colony.
package colonyfile

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
)

// FileName is the name of the file at the root of a repository.
const FileName = "colony.yaml"

var (
	// ErrInvalidFile is returned when a file cannot be read as a colony.yaml.
	ErrInvalidFile = errors.New("INVALID_COLONY_FILE")
	// ErrNoFile is returned when there is no colony.yaml where one is asked for.
	ErrNoFile = errors.New("NO_COLONY_FILE")
	// ErrProblems is returned when a colony.yaml reads but has problems.
	ErrProblems = errors.New("COLONY_FILE_PROBLEMS")
)

// File is a colony.yaml.
type File struct {
	Version   int                  `yaml:"version"`
	Toolchain map[string]string    `yaml:"toolchain"`
	Install   *Install             `yaml:"install"`
	Caches    []string             `yaml:"caches"`
	Services  map[string]Service   `yaml:"services"`
	Generated map[string]Generated `yaml:"generated"`
	Env       map[string]string    `yaml:"env"`
	// Pass are the variables every command takes from the environment of whoever runs it; their
	// values are never part of the file.
	Pass      []string              `yaml:"pass"`
	Database  *Database             `yaml:"database"`
	Ports     []string              `yaml:"ports"`
	Processes map[string]Process    `yaml:"processes"`
	Commands  map[string]Command    `yaml:"commands"`
	Extra     map[string]Command    `yaml:"extra"`
	Depends   map[string]Dependency `yaml:"depends"`
	Builds    map[string]Build      `yaml:"builds"`
	Metro     *Metro                `yaml:"metro"`
	App       *App                  `yaml:"app"`
	Devices   map[string]Device     `yaml:"devices"`
	Cleanup   *Cleanup              `yaml:"cleanup"`
	Git       *Git                  `yaml:"git"`
}

// Install says how the dependencies of a repository are installed.
type Install struct {
	Run string `yaml:"run"`
	// When lists the files whose change calls for a real install; the same as in base/, the
	// folders of Clone are cloned from base/ instead.
	When  []string `yaml:"when"`
	Clone []string `yaml:"clone"`
	After []string `yaml:"after"`
	// Update is the install that may change the lockfile (colony install --update).
	Update string `yaml:"update"`
	// CPU and Memory of an install; DefaultInstallCPU and DefaultInstallMemory when absent.
	CPU    float64 `yaml:"cpu"`
	Memory Memory  `yaml:"memory"`
}

// What an install takes when its file does not say.
const (
	DefaultInstallCPU    = 2
	DefaultInstallMemory = Memory(2 << 30)
)

// Command is the install as a command of Colony: its run and its after, in a row; update installs
// with the lockfile free to change.
func (in *Install) Command(update bool) Command {
	run := in.Run
	if update && in.Update != "" {
		run = in.Update
	}
	run = strings.Join(append([]string{run}, in.After...), " && ")
	c := Command{Run: run, CPU: in.CPU, Memory: in.Memory, Timeout: Duration(20 * time.Minute)}
	if c.CPU == 0 {
		c.CPU = DefaultInstallCPU
	}
	if c.Memory == 0 {
		c.Memory = DefaultInstallMemory
	}
	return c
}

// Service is a service a repository uses: a container of its workspace, or a mock Colony answers
// itself.
type Service struct {
	Type       string   `yaml:"type"`
	Image      string   `yaml:"image"`
	Extensions []string `yaml:"extensions"`
	Memory     Memory   `yaml:"memory"`
	// Port is the port of a service of type container.
	Port int `yaml:"port"`
	// Isolation of a service of type container: shared (one for every environment) or per-env.
	Isolation string `yaml:"isolation"`
	// Env and Args configure a service of type container; Colony configures the others itself.
	Env  map[string]string `yaml:"env"`
	Args []string          `yaml:"args"`
	// Routes is the folder of the routes of a service of type mock, in the repository: Colony
	// answers it itself, no container.
	Routes string `yaml:"routes"`
}

// Containers says whether the file declares a service Colony runs in a container.
func (f *File) Containers() bool {
	for _, s := range f.Services {
		if s.Container() {
			return true
		}
	}
	return false
}

// Container says whether Colony runs the service in a container of the workspace; a mock it
// answers itself.
func (s Service) Container() bool { return s.Type != "mock" }

// Bounds of the values generated: the bytes of one made of random bytes, the characters of a
// password. MinGenerated bounds both from below.
const (
	MinGenerated       = 16
	MaxGeneratedBytes  = 1024
	MaxGeneratedLength = 256
)

// Generated is a value Colony creates once and keeps local to the Mac.
type Generated struct {
	Format string `yaml:"format"`
	Bytes  int    `yaml:"bytes"`
	Length int    `yaml:"length"`
	// Scope is workspace (one value per workspace per Mac, the default) or env.
	Scope string `yaml:"scope"`
}

// Database is how the database of the repository is migrated and seeded.
type Database struct {
	Service     string          `yaml:"service"`
	SharedWith  []string        `yaml:"shared_with"`
	Order       int             `yaml:"order"`
	Migrate     Step            `yaml:"migrate"`
	Seed        map[string]Step `yaml:"seed"`
	RebuildWhen []string        `yaml:"rebuild_when"`
}

// Step is a command or a list of SQL files Colony runs inside the container.
type Step struct {
	Run string   `yaml:"run"`
	SQL []string `yaml:"sql"`
	// HasSQL tells an empty list of files (a scenario without data) from no list at all.
	HasSQL bool `yaml:"-"`
}

// UnmarshalYAML reads a step, telling `sql: []` from an absent list.
func (s *Step) UnmarshalYAML(unmarshal func(any) error) error {
	var raw struct {
		Run string    `yaml:"run"`
		SQL *[]string `yaml:"sql"`
	}
	if err := unmarshal(&raw); err != nil {
		return err
	}
	s.Run = raw.Run
	if raw.SQL != nil {
		s.SQL, s.HasSQL = *raw.SQL, true
	}
	return nil
}

// Process is a long-running program of an environment, started and watched by Colony.
type Process struct {
	Run  string `yaml:"run"`
	Port string `yaml:"port"`
	// Ready is an HTTP path on its port ("/health") or a line of its output (`log "started"`).
	Ready  string  `yaml:"ready"`
	Start  string  `yaml:"start"`
	CPU    float64 `yaml:"cpu"`
	Memory Memory  `yaml:"memory"`
	// Concurrency bounds how many run at once on a Mac for this repository; 0 is no bound.
	Concurrency int `yaml:"concurrency"`
}

// Command is what an agent runs: a line, or its options; check is a list of other commands.
type Command struct {
	Run         string   `yaml:"run"`
	Database    string   `yaml:"database"`
	Processes   []string `yaml:"processes"`
	Builds      []string `yaml:"builds"`
	Devices     []string `yaml:"devices"`
	CPU         float64  `yaml:"cpu"`
	Memory      Memory   `yaml:"memory"`
	Concurrency int      `yaml:"concurrency"`
	Timeout     Duration `yaml:"timeout"`
	// Cache keeps its successes by the files it reads, on unless false.
	Cache *bool `yaml:"cache"`
	// Inputs are the files it reads, the key of its results (patterns); every file when empty.
	Inputs []string `yaml:"inputs"`
	// Args is required when the command never runs whole: an agent names what to run (a flow, a
	// tag), never everything.
	Args string `yaml:"args"`
	// Env are its own variables, over those of the file; one set to null is taken off it: a test
	// runs with the variables its CI gives it, not those the app or a process needs.
	Env map[string]*string `yaml:"env"`
	// Pass are the variables it takes from the environment of whoever runs it, beyond those the
	// file passes to every command.
	Pass []string `yaml:"pass"`
	// Steps are the commands of a list (check), run in order.
	Steps []CheckStep `yaml:"-"`
}

// EnvOf is the variables a command runs with: those of the file, its own over them, without
// those it takes off.
func (f *File) EnvOf(c Command) map[string]string {
	if len(c.Env) == 0 {
		return f.Env
	}
	vars := maps.Clone(f.Env)
	if vars == nil {
		vars = map[string]string{}
	}
	for name, value := range c.Env {
		if value == nil {
			delete(vars, name)
			continue
		}
		vars[name] = *value
	}
	return vars
}

// PassOf is the names of the variables a command takes from the environment of whoever runs it:
// those the file passes and its own, sorted, each once.
func (f *File) PassOf(c Command) []string {
	names := slices.Concat(f.Pass, c.Pass)
	slices.Sort(names)
	return slices.Compact(names)
}

// RunsAlike says whether a command or a target runs the same way in two files: the same
// definition, the same processes it starts and targets it builds first, and the same parts of
// the file every command runs with (toolchains, install, caches, services, generated values,
// variables and those taken from the caller, database, ports, dependencies, git). The other
// commands, the list of check, and what only a cleanup reads, are no part of it.
func RunsAlike(a, b *File, name string) bool {
	return reflect.DeepEqual(a.runsWith(name), b.runsWith(name))
}

type conditions struct {
	Shared    File
	Command   *Command
	Target    *Target
	Processes []any
	Builds    []Target
}

func (f *File) runsWith(name string) conditions {
	w := conditions{Shared: File{
		Version: f.Version, Toolchain: f.Toolchain, Install: f.Install, Caches: f.Caches,
		Services: f.Services, Generated: f.Generated, Env: f.Env, Pass: f.Pass, Database: f.Database,
		Ports: f.Ports, Depends: f.Depends, Git: f.Git,
	}}
	c, ok := f.Commands[name]
	if !ok {
		c, ok = f.Extra[name]
	}
	if !ok {
		if t, ok := f.Target(name); ok {
			w.Target = &t
		}
		return w
	}
	w.Command = &c
	for _, p := range c.Processes {
		if p == MetroProcess && f.Metro != nil {
			w.Processes = append(w.Processes, *f.Metro)
			continue
		}
		w.Processes = append(w.Processes, f.Processes[p])
	}
	for _, b := range c.Builds {
		t, _ := f.Target(b)
		w.Builds = append(w.Builds, t)
	}
	return w
}

// FreshDatabase is the database of a command that runs on a database of its own, copied from a
// template for each run (database: fresh).
const FreshDatabase = "fresh"

// Cached says whether the successes of a command are kept: on by default, never for one reading
// what runs (processes, devices), nor for one on a database of its own, copied from a template
// base/ builds from the default branch: neither is told by its files.
func (c Command) Cached() bool {
	if c.Cache != nil && !*c.Cache {
		return false
	}
	return len(c.Processes) == 0 && len(c.Devices) == 0 && c.Database != FreshDatabase
}

// ReachesDependencies says whether a command names the address of a dependency (${deps.<repo>.…})
// in its line or in the variables it runs with: it reads what runs, which its files do not tell.
func (f *File) ReachesDependencies(c Command) bool {
	if strings.Contains(c.Run, "${deps.") {
		return true
	}
	for _, value := range f.EnvOf(c) {
		if strings.Contains(value, "${deps.") {
			return true
		}
	}
	return false
}

// CheckStep is a step of check: a command, run only when files changed since the base of the
// environment match When and are not all matched by Unless.
type CheckStep struct {
	Do     string   `yaml:"do"`
	When   []string `yaml:"when"`
	Unless []string `yaml:"unless"`
}

// UnmarshalYAML reads a step written as the name of a command, or with its conditions.
func (s *CheckStep) UnmarshalYAML(unmarshal func(any) error) error {
	var name string
	if err := unmarshal(&name); err == nil {
		s.Do = name
		return nil
	}
	type options CheckStep
	var o options
	if err := unmarshal(&o); err != nil {
		return err
	}
	*s = CheckStep(o)
	return nil
}

// UnmarshalYAML reads a command written as a line, a list of commands, or its options.
func (c *Command) UnmarshalYAML(unmarshal func(any) error) error {
	var line string
	if err := unmarshal(&line); err == nil {
		c.Run = line
		return nil
	}
	var steps []CheckStep
	if err := unmarshal(&steps); err == nil {
		c.Steps = steps
		return nil
	}
	type options Command
	var o options
	if err := unmarshal(&o); err != nil {
		return err
	}
	*c = Command(o)
	return nil
}

// Dependency is another repository of the workspace an environment runs.
type Dependency struct {
	Processes []string `yaml:"processes"`
	OpenAPI   string   `yaml:"openapi"`
}

// Build is a target whose output Colony reuses while its key is unchanged.
type Build struct {
	Run    string   `yaml:"run"`
	Inputs []string `yaml:"inputs"`
	// Key is a command printing the key, in place of the contents of Inputs.
	Key    string   `yaml:"key"`
	Env    []string `yaml:"env"`
	Output string   `yaml:"output"`
	CPU    float64  `yaml:"cpu"`
	Memory Memory   `yaml:"memory"`
}

// Metro is the JavaScript server of a React Native app, run by Colony in server mode only.
type Metro struct {
	Framework string  `yaml:"framework"`
	CPU       float64 `yaml:"cpu"`
	Memory    Memory  `yaml:"memory"`
}

// MetroProcess is the process Colony runs from the metro section.
const MetroProcess = "metro"

// Process is how Colony runs metro: a server on the port metro of the environment, on the Mac
// alone, never building, installing nor opening an app (no terminal: it asks nothing). Its
// transform cache, keyed by what it transforms, is the repository's, shared by its environments.
func (m Metro) Process() Process {
	// expo listens on localhost, which Node resolves to ::1 first: on IPv4, as the app, adb reverse
	// and the check of its readiness reach it (127.0.0.1).
	start := `NODE_OPTIONS="$NODE_OPTIONS --dns-result-order=ipv4first" exec pnpm exec expo start --dev-client --localhost --port ${ports.metro}`
	if m.Framework == "react-native" {
		start = "exec pnpm exec react-native start --host 127.0.0.1 --port ${ports.metro}"
	}
	return Process{
		Run: `mkdir -p "$COLONY_CACHE/metro" && TMPDIR="$COLONY_CACHE/metro" ` +
			`EXPO_NO_TELEMETRY=1 ` + start,
		Port:   "metro",
		Ready:  "/status",
		CPU:    m.CPU,
		Memory: m.Memory,
	}
}

// AllProcesses are the processes of the file and metro, when it has one.
func (f *File) AllProcesses() map[string]Process {
	if f.Metro == nil {
		return f.Processes
	}
	all := make(map[string]Process, len(f.Processes)+1)
	maps.Copy(all, f.Processes)
	all[MetroProcess] = f.Metro.Process()
	return all
}

// App is how a mobile app is built and bundled; Colony alone installs it.
type App struct {
	ID      AppID   `yaml:"id"`
	Scheme  string  `yaml:"scheme"`
	IOS     *Native `yaml:"ios"`
	Android *Native `yaml:"android"`
	Bundle  *Bundle `yaml:"bundle"`
}

// AppID is the identifier of the app on each platform.
type AppID struct {
	IOS     string `yaml:"ios"`
	Android string `yaml:"android"`
}

// Native is the native build of an app for one platform.
type Native struct {
	Build  string  `yaml:"build"`
	Key    string  `yaml:"key"`
	Output string  `yaml:"output"`
	CPU    float64 `yaml:"cpu"`
	Memory Memory  `yaml:"memory"`
}

// Target is something Colony builds and reuses while its key is unchanged: a target of builds,
// the app of a platform (app-ios, app-android), or its frozen bundle (bundle-ios, bundle-android).
type Target struct {
	Name   string
	Run    string
	Inputs []string
	// Key is a command printing the key, in place of the contents of Inputs.
	Key string
	// Env are the variables (or prefixes ending with *) whose values are part of the key.
	Env    []string
	Output string
	CPU    float64
	Memory Memory
}

// Platforms of an app.
const (
	IOS     = "ios"
	Android = "android"
)

// Targets are the names of the targets the file builds, sorted.
func (f *File) Targets() []string {
	var names []string
	for name := range f.Builds {
		names = append(names, name)
	}
	for _, name := range []string{"app-ios", "app-android", "bundle-ios", "bundle-android"} {
		if _, ok := f.Target(name); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// Target gives a target Colony builds, by name.
func (f *File) Target(name string) (Target, bool) {
	if b, ok := f.Builds[name]; ok {
		return Target{Name: name, Run: b.Run, Inputs: b.Inputs, Key: b.Key, Env: b.Env, Output: b.Output, CPU: b.CPU, Memory: b.Memory}, true
	}
	if f.App == nil {
		return Target{}, false
	}
	for _, platform := range []string{IOS, Android} {
		n := f.App.native(platform)
		if n == nil {
			continue
		}
		switch name {
		case "app-" + platform:
			return Target{Name: name, Run: n.Build, Key: n.Key, Output: n.Output, CPU: n.CPU, Memory: n.Memory}, true
		case "bundle-" + platform:
			if f.App.Bundle == nil {
				return Target{}, false
			}
			return f.bundle(platform), true
		}
	}
	return Target{}, false
}

func (a *App) native(platform string) *Native {
	if platform == IOS {
		return a.IOS
	}
	return a.Android
}

// entryFile prints the entry of the app, as Metro starts from it: main of package.json, a file of
// the repository or a module (expo-router/entry), index.js without one.
const entryFile = `const m = require('./package.json').main || 'index';` +
	`try { console.log(require.resolve('./' + m)) } catch { console.log(require.resolve(m)) }`

// bundle is the frozen JavaScript bundle of a platform, as a release of the app would hold it:
// built from the inputs of the bundle, the EXPO_PUBLIC_ variables inlined, under node_modules
// (which git ignores).
func (f *File) bundle(platform string) Target {
	out := "node_modules/.cache/colony/bundle-" + platform
	run := "pnpm exec expo export:embed --platform " + platform + " --dev false"
	if f.Metro != nil && f.Metro.Framework == "react-native" {
		run = "pnpm exec react-native bundle --platform " + platform + " --dev false"
	}
	run = `rm -rf "${output}" && mkdir -p "${output}" && ` + run +
		` --entry-file "$(node -e "` + entryFile + `")"` +
		` --bundle-output "${output}/main.jsbundle" --assets-dest "${output}"`
	return Target{
		Name: "bundle-" + platform, Run: run, Inputs: f.App.Bundle.Inputs, Env: []string{"EXPO_PUBLIC_*"},
		Output: out, CPU: f.App.Bundle.CPU, Memory: f.App.Bundle.Memory,
	}
}

// Bundle is the frozen JavaScript bundle of an app.
type Bundle struct {
	Inputs []string `yaml:"inputs"`
	CPU    float64  `yaml:"cpu"`
	Memory Memory   `yaml:"memory"`
}

// Device is a profile of simulator or emulator a repository works on.
type Device struct {
	Platform    string   `yaml:"platform"`
	Model       string   `yaml:"model"`
	Runtime     string   `yaml:"runtime"`
	Image       string   `yaml:"image"`
	Profile     string   `yaml:"profile"`
	Permissions []string `yaml:"permissions"`
	Default     bool     `yaml:"default"`
	// Keep are the services of an Apple simulator its tests need, which slimming leaves on (store:
	// push notifications; web: universal links).
	Keep []string `yaml:"keep"`
}

// AndroidPermissions are the names of permissions a profile may give, as on an Apple simulator,
// each with the permissions of Android it grants; a permission of Android (android.permission.…)
// is granted as it is.
var AndroidPermissions = map[string][]string{
	"location":        {"android.permission.ACCESS_FINE_LOCATION", "android.permission.ACCESS_COARSE_LOCATION"},
	"location-always": {"android.permission.ACCESS_FINE_LOCATION", "android.permission.ACCESS_COARSE_LOCATION", "android.permission.ACCESS_BACKGROUND_LOCATION"},
	"notifications":   {"android.permission.POST_NOTIFICATIONS"},
	"camera":          {"android.permission.CAMERA"},
	"microphone":      {"android.permission.RECORD_AUDIO"},
	"contacts":        {"android.permission.READ_CONTACTS"},
	"photos":          {"android.permission.READ_MEDIA_IMAGES"},
	"bluetooth":       {"android.permission.BLUETOOTH_SCAN", "android.permission.BLUETOOTH_CONNECT"},
	"calendar":        {"android.permission.READ_CALENDAR", "android.permission.WRITE_CALENDAR"},
}

// IOSPermissions are the permissions Colony grants an app on an Apple simulator (simctl privacy).
var IOSPermissions = []string{
	"calendar", "contacts-limited", "contacts", "location", "location-always", "photos-add", "photos",
	"media-library", "microphone", "motion", "reminders", "siri",
}

// SlimCategories are the services of an Apple simulator slimming turns off, which a profile may
// keep.
var SlimCategories = []string{
	"widgets", "siri", "search", "icloud", "store", "pim", "web", "family", "health", "photos", "apps",
	"messaging", "connectivity", "telemetry", "other",
}

// Cleanup is what Colony may empty in an environment, and the commands of the repository it runs.
type Cleanup struct {
	Paths    []string `yaml:"paths"`
	OnStop   []string `yaml:"on_stop"`
	OnRemove []string `yaml:"on_remove"`
}

// Git holds what the clone of the repository needs beyond plain git.
type Git struct {
	LFS        bool `yaml:"lfs"`
	Submodules bool `yaml:"submodules"`
	// Hooks is the folder of the hooks of the repository (.husky), which the worktrees of its
	// environments run; none run without it.
	Hooks string `yaml:"hooks"`
}

// Parse reads a colony.yaml strictly: an unknown key is an error naming its line. It reads every
// key of the schema, those of a later version of Colony too, which Check refuses.
func Parse(data []byte) (*File, error) {
	f, _, err := parse(data)
	return f, err
}

// parse reads a file and its syntax tree, which tells where each key is written. A file is one
// YAML document, which the decoder reads alone. It takes no tag (!!map): the decoder panics on a
// tagged mapping where it expects a list, and a panic of it on any other file is an invalid file
// too, never a crash.
func parse(data []byte) (f *File, tree *ast.File, err error) {
	defer func() {
		if r := recover(); r != nil {
			f, tree, err = nil, nil, fmt.Errorf("%w: the file cannot be read: %v", ErrInvalidFile, r)
		}
	}()
	tree, err = parser.ParseBytes(data, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %s", ErrInvalidFile, yaml.FormatError(err, false, true))
	}
	if len(tree.Docs) > 1 {
		// A second document starts with its ---, which tells its line even when it is empty.
		at := tree.Docs[1].Start
		if at == nil {
			at = tree.Docs[1].GetToken()
		}
		return nil, nil, fmt.Errorf("%w: [%d:%d] a %s is one YAML document", ErrInvalidFile, at.Position.Line, at.Position.Column, FileName)
	}
	if len(tree.Docs) == 1 && tree.Docs[0].Body != nil {
		if tags := ast.Filter(ast.TagType, tree.Docs[0].Body); len(tags) > 0 {
			at := tags[0].GetToken()
			return nil, nil, fmt.Errorf("%w: [%d:%d] %s: a %s takes no tag", ErrInvalidFile, at.Position.Line, at.Position.Column, at.Value, FileName)
		}
	}
	f = &File{}
	if err := yaml.UnmarshalWithOptions(data, f, yaml.DisallowUnknownField()); err != nil {
		return nil, nil, fmt.Errorf("%w: %s", ErrInvalidFile, yaml.FormatError(err, false, true))
	}
	return f, tree, nil
}

// Load reads the colony.yaml at path.
func Load(path string) (*File, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the path of a file its caller names
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return Parse(data)
}
