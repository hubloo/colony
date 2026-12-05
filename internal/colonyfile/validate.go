package colonyfile

import (
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// Problem is one thing wrong in a file: where, and what to do about it.
type Problem struct {
	Path string
	// Line and Column are where the key is written, when the problem knows it.
	Line, Column int
	Message      string
}

// String is the problem as validate prints it: where, with its line when it is known, and what.
func (p Problem) String() string {
	if p.Line > 0 {
		return fmt.Sprintf("[%d:%d] %s: %s", p.Line, p.Column, p.Path, p.Message)
	}
	return p.Path + ": " + p.Message
}

// Vocabulary is the fixed set of commands every repository names the same way.
var Vocabulary = []string{"build", "test", "test:e2e", "lint", "typecheck", "format", "check"}

// Service types Colony knows how to isolate per environment, and the fields each one gives.
var serviceFields = map[string][]string{
	"postgres":  {"url", "host", "port", "database", "user", "password"},
	"redis":     {"url", "host", "port", "database", "prefix"},
	"amqp":      {"url", "host", "port", "vhost", "user", "password"},
	"s3":        {"endpoint", "bucket", "access_key", "secret_key", "region"},
	"smtp":      {"url", "host", "port"},
	"nats":      {"url", "host", "port", "user", "password"},
	"container": {"url", "host", "port"},
	"mock":      {"url"},
}

// Caches Colony knows where each tool keeps.
var knownCaches = []string{"go", "ccache", "gradle", "xcode", "cargo", "metro"}

// Toolchains Colony knows, by name.
var knownToolchains = []string{
	"node", "pnpm", "npm", "yarn", "bun", "go", "java", "ruby", "python", "rust", "xcode",
	"zephyr-sdk", "maestro", "ccache",
}

var generatedFormats = []string{"hex", "base64", "base64url", "password", "uuid", "ec-p256-pem", "rsa-2048-pem"}

// ValidName says whether a name of the file, a service, a port, a process or a scenario, is
// lowercase letters, digits and dashes, a letter first: a name a folder or a container can carry.
func ValidName(name string) bool { return namePattern.MatchString(name) }

var (
	namePattern  = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	extraPattern = regexp.MustCompile(`^[a-z][a-z0-9:-]*$`)
	envPattern   = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	repoPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	exactVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	xcodeVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+(\.[0-9]+)?$`)
	iosRuntime   = regexp.MustCompile(`^iOS [0-9]+\.[0-9]+$`)
	// referencePattern matches what reads as a reference of Colony (a namespace and a dot, or a
	// bare word): ${HOME} or ${URL##*/} are the shell's and left alone.
	referencePattern = regexp.MustCompile(`\$\{([a-z]+\.[^}]*|cpu|output)\}`)
	readyLog         = regexp.MustCompile(`^log ".+"$`)
)

// The values of an app Colony gives the tools of the devices, which read some of them through a
// shell (adb shell): each is held to the strict pattern of what it is, so that it never reads as
// more than a value.
var (
	// AppleBundleID is the id of an app on an Apple device (com.example.app).
	AppleBundleID = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
	// AndroidPackage is the id of an app on Android (com.example.app).
	AndroidPackage = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)
	// URLScheme is the scheme of the deep links of an app (example, exp+example).
	URLScheme = regexp.MustCompile(`^[a-z][a-z0-9+.-]*$`)
	// AndroidPermission is a permission of Android granted as it is (android.permission.CAMERA).
	AndroidPermission = regexp.MustCompile(`^android\.permission\.[A-Z][A-Z0-9_]*$`)
)

// maxPorts is the size of the block of ports of an environment.
const maxPorts = 10

type validator struct {
	file     *File
	problems []Problem
}

func (v *validator) add(at, format string, args ...any) {
	v.problems = append(v.problems, Problem{Path: at, Message: fmt.Sprintf(format, args...)})
}

// Validate checks a file beyond its syntax and returns every problem, in a stable order. It
// checks every key of the schema, those of a later version of Colony too, which Check refuses.
func Validate(f *File) []Problem {
	v := &validator{file: f}
	if f.Version != 1 {
		v.add("version", "must be 1")
	}
	v.toolchain()
	v.install()
	v.caches()
	v.services()
	v.generated()
	v.ports()
	v.env()
	v.pass()
	v.database()
	v.processes()
	v.commands()
	v.depends()
	v.builds()
	v.metro()
	v.app()
	v.devices()
	v.cleanup()
	if f.Git != nil && f.Git.Hooks != "" {
		v.relativePaths("git.hooks", []string{f.Git.Hooks})
	}
	v.packageManagers()
	return v.problems
}

// otherPackageManager finds npm, npx or yarn run as a program in a line of shell.
var otherPackageManager = regexp.MustCompile(`(^|[\s;&|()])(npm|npx|yarn)(\s|$)`)

// packageManagers refuses npm, npx and yarn in every line Colony runs: pnpm alone installs and
// runs the packages of a repository.
func (v *validator) packageManagers() {
	lines := map[string]string{}
	f := v.file
	if in := f.Install; in != nil {
		lines["install.run"], lines["install.update"] = in.Run, in.Update
		listed(lines, "install.after", in.After)
	}
	for name, c := range f.Commands {
		lines["commands."+name+".run"] = c.Run
	}
	for name, c := range f.Extra {
		lines["extra."+name+".run"] = c.Run
	}
	for name, p := range f.Processes {
		lines["processes."+name+".run"] = p.Run
	}
	for name, b := range f.Builds {
		lines["builds."+name+".run"] = b.Run
	}
	if d := f.Database; d != nil {
		lines["database.migrate.run"] = d.Migrate.Run
		for name, step := range d.Seed {
			lines["database.seed."+name+".run"] = step.Run
		}
	}
	if c := f.Cleanup; c != nil {
		listed(lines, "cleanup.on_stop", c.OnStop)
		listed(lines, "cleanup.on_remove", c.OnRemove)
	}
	for _, at := range sortedKeys(lines) {
		if m := otherPackageManager.FindStringSubmatch(lines[at]); m != nil {
			v.add(at, "%s is not used: pnpm alone installs and runs packages (pnpm install, pnpm exec, pnpm dlx)", m[2])
		}
	}
}

// listed adds the lines of a list, each at its index.
func listed(lines map[string]string, at string, list []string) {
	for i, line := range list {
		lines[fmt.Sprintf("%s[%d]", at, i)] = line
	}
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

func (v *validator) toolchain() {
	for _, name := range sortedKeys(v.file.Toolchain) {
		version := v.file.Toolchain[name]
		at := "toolchain." + name
		switch {
		case !slices.Contains(knownToolchains, name):
			v.add(at, "unknown toolchain; Colony knows %s", strings.Join(knownToolchains, ", "))
		case name == "xcode" && !xcodeVersion.MatchString(version):
			v.add(at, "%q is not an exact version (26.6)", version)
		case name != "xcode" && !exactVersion.MatchString(version):
			v.add(at, "%q is not an exact version (24.11.0)", version)
		}
	}
}

func (v *validator) install() {
	in := v.file.Install
	if in == nil {
		return
	}
	if strings.TrimSpace(in.Run) == "" {
		v.add("install.run", "is required")
	}
	if len(in.Clone) > 0 && len(in.When) == 0 {
		v.add("install.when", "is required with clone: it says when base/ can be cloned")
	}
	v.relativePaths("install.clone", in.Clone)
	v.relativePaths("install.when", in.When)
}

func (v *validator) caches() {
	for i, c := range v.file.Caches {
		if !slices.Contains(knownCaches, c) {
			v.add(fmt.Sprintf("caches[%d]", i), "unknown cache %q; Colony knows %s", c, strings.Join(knownCaches, ", "))
		}
	}
}

func (v *validator) services() {
	for _, name := range sortedKeys(v.file.Services) {
		s := v.file.Services[name]
		at := "services." + name
		if !namePattern.MatchString(name) {
			v.add(at, "name must be lowercase letters, digits and dashes")
		}
		if _, ok := serviceFields[s.Type]; !ok {
			v.add(at+".type", "unknown type %q; Colony knows %s", s.Type, strings.Join(sortedKeys(serviceFields), ", "))
		}
		if s.Type == "mock" {
			v.mock(at, s)
			continue
		}
		if s.Routes != "" {
			v.add(at+".routes", "only a mock has routes")
		}
		if problem := imageProblem(s.Image); problem != "" {
			v.add(at+".image", "%s", problem)
		}
		if s.Memory <= 0 {
			v.add(at+".memory", "is required (256m, 1g)")
		}
		if s.Type == "smtp" && tooOldMailpit(s.Image) {
			v.add(at+".image", "Mailpit records the SMTP login of a mail from v1.32.0 on: Colony tells environments apart by it")
		}
		if len(s.Extensions) > 0 && s.Type != "postgres" {
			v.add(at+".extensions", "only a postgres service has extensions")
		}
		switch {
		case s.Type == "container":
			if s.Port <= 0 {
				v.add(at+".port", "is required for a container")
			}
			if s.Isolation != "shared" && s.Isolation != "per-env" {
				v.add(at+".isolation", "must be shared or per-env")
			}
		case s.Isolation != "" || s.Port != 0 || len(s.Env) > 0 || (len(s.Args) > 0 && s.Type != "postgres"):
			v.add(at, "port, isolation, env and args are for a container only (args for a postgres too): Colony runs a %s itself", s.Type)
		}
		for _, name := range sortedKeys(s.Env) {
			if !envPattern.MatchString(name) {
				v.add(at+".env."+name, "name must be an environment variable name")
			}
		}
	}
}

// mock checks a service Colony answers itself: its routes, and nothing of a container.
func (v *validator) mock(at string, s Service) {
	switch {
	case s.Routes == "":
		v.add(at+".routes", "is required: the folder of its routes in the repository (mocks/sms)")
	case filepath.IsAbs(s.Routes) || !filepath.IsLocal(s.Routes):
		v.add(at+".routes", "must be a folder of the repository")
	}
	if s.Image != "" || s.Memory != 0 || s.Port != 0 || s.Isolation != "" || len(s.Env) > 0 || len(s.Args) > 0 || len(s.Extensions) > 0 {
		v.add(at, "a mock has routes only: Colony answers it itself, no container")
	}
}

// imageProblem says why an image is not pinned to an exact version, or nothing.
func imageProblem(image string) string {
	if image == "" {
		return "is required"
	}
	if strings.Contains(image, "@sha256:") {
		return ""
	}
	slash := strings.LastIndex(image, "/")
	colon := strings.LastIndex(image, ":")
	if colon < slash+1 {
		return fmt.Sprintf("%q has no tag: pin an exact version", image)
	}
	tag := image[colon+1:]
	if tag == "latest" || !strings.Contains(tag, ".") {
		return fmt.Sprintf("tag %q is not an exact version (postgres:18.1-alpine)", tag)
	}
	return ""
}

func (v *validator) generated() {
	for _, name := range sortedKeys(v.file.Generated) {
		g := v.file.Generated[name]
		at := "generated." + name
		if !envPattern.MatchString(name) {
			v.add(at, "name must be an environment variable name")
		}
		if !slices.Contains(generatedFormats, g.Format) {
			v.add(at+".format", "unknown format %q; Colony makes %s", g.Format, strings.Join(generatedFormats, ", "))
		}
		switch g.Format {
		case "hex", "base64", "base64url":
			if g.Bytes < MinGenerated || g.Bytes > MaxGeneratedBytes {
				v.add(at+".bytes", "from %d to %d", MinGenerated, MaxGeneratedBytes)
			}
		case "password":
			if g.Length < MinGenerated || g.Length > MaxGeneratedLength {
				v.add(at+".length", "from %d to %d", MinGenerated, MaxGeneratedLength)
			}
		}
		if g.Scope != "" && g.Scope != "workspace" && g.Scope != "env" {
			v.add(at+".scope", "must be workspace or env")
		}
	}
}

func (v *validator) ports() {
	if len(v.file.Ports) > maxPorts {
		v.add("ports", "at most %d ports in an environment", maxPorts)
	}
	seen := map[string]bool{}
	for i, p := range v.file.Ports {
		at := fmt.Sprintf("ports[%d]", i)
		if !namePattern.MatchString(p) {
			v.add(at, "name must be lowercase letters, digits and dashes")
		}
		if seen[p] {
			v.add(at, "%q is declared twice", p)
		}
		seen[p] = true
	}
	if v.file.Metro != nil && !seen["metro"] {
		v.add("ports", "metro needs a port named metro")
	}
}

func (v *validator) env() {
	for _, name := range sortedKeys(v.file.Env) {
		at := "env." + name
		if !envPattern.MatchString(name) {
			v.add(at, "name must be an environment variable name")
		}
		v.references(at, v.file.Env[name], inValue)
	}
}

// bothWays says why a variable cannot be both set by the file and taken from the caller.
const bothWays = "a variable comes from the file or from whoever runs the command, never both"

// pass checks the variables every command takes from its caller: names, each once, none env sets.
func (v *validator) pass() {
	v.passNames("pass", v.file.Pass, nil)
	for i, name := range v.file.Pass {
		if _, ok := v.file.Env[name]; ok {
			v.add(fmt.Sprintf("pass[%d]", i), "env sets %s too: %s", name, bothWays)
		}
	}
}

// passNames checks the names of a list of pass: variable names, each once, none of taken (those
// the file passes already).
func (v *validator) passNames(at string, names, taken []string) {
	seen := map[string]bool{}
	for i, name := range names {
		at := fmt.Sprintf("%s[%d]", at, i)
		switch {
		case !envPattern.MatchString(name):
			v.add(at, "name must be an environment variable name")
		case seen[name]:
			v.add(at, "%q is named twice", name)
		case slices.Contains(taken, name):
			v.add(at, "the pass of the file names %s already", name)
		}
		seen[name] = true
	}
}

// commandPass checks the variables a command takes from its caller: names, each once and not
// passed by the file already, and none its variables set, nor any it sets the file passes. A
// command taking a variable of env off (null) may pass it.
func (v *validator) commandPass(at string, c Command) {
	v.passNames(at+".pass", c.Pass, v.file.Pass)
	env := v.file.EnvOf(c)
	for i, name := range c.Pass {
		if _, ok := env[name]; ok {
			v.add(fmt.Sprintf("%s.pass[%d]", at, i), "env sets %s too: %s", name, bothWays)
		}
	}
	for _, name := range sortedKeys(c.Env) {
		if c.Env[name] != nil && slices.Contains(v.file.Pass, name) {
			v.add(at+".env."+name, "the pass of the file takes %s from the caller: %s", name, bothWays)
		}
	}
}

// commandEnv checks the variables of a command: names, references as in env, and only those env
// sets taken off.
func (v *validator) commandEnv(at string, vars map[string]*string) {
	for _, name := range sortedKeys(vars) {
		at := at + ".env." + name
		if !envPattern.MatchString(name) {
			v.add(at, "name must be an environment variable name")
		}
		value := vars[name]
		if value == nil {
			if _, ok := v.file.Env[name]; !ok {
				v.add(at, "null takes a variable of env off the command, and env does not set %s", name)
			}
			continue
		}
		v.references(at, *value, inValue)
	}
}

// place is where a value is written, which says what its references may name.
type place int

const (
	inValue place = iota // a value of env
	inLine               // the line of a command or a process
	inBuild              // the line of a build or of the app of a platform
)

// ownNamespaces are the references whose value is the environment's own (its folder, its name, its
// ports and services, the files it changed): never in the line of a build, whose output base/
// gives every environment.
var ownNamespaces = []string{"services", "ports", "deps", "env", "changed"}

// references checks every ${…} of a value names something the file declares.
func (v *validator) references(at, value string, in place) {
	for _, m := range referencePattern.FindAllStringSubmatch(value, -1) {
		if problem := v.reference(m[1], in); problem != "" {
			v.add(at, "${%s}: %s", m[1], problem)
		}
	}
}

func (v *validator) reference(ref string, in place) string {
	parts := strings.Split(ref, ".")
	if in == inBuild && slices.Contains(ownNamespaces, parts[0]) {
		return "the environment's own: a build is reused by every environment, its line names ${cpu} and ${output} alone"
	}
	switch parts[0] {
	case "services":
		if len(parts) != 3 {
			return "write services.<name>.<field>"
		}
		s, ok := v.file.Services[parts[1]]
		if !ok {
			return "no such service"
		}
		if !slices.Contains(serviceFields[s.Type], parts[2]) {
			return fmt.Sprintf("a %s gives %s", s.Type, strings.Join(serviceFields[s.Type], ", "))
		}
	case "ports":
		if len(parts) != 2 || !slices.Contains(v.file.Ports, parts[1]) {
			return "no such port"
		}
	case "deps":
		if len(parts) < 3 {
			return "write deps.<repository>.url or deps.<repository>.ports.<name>"
		}
		if _, ok := v.file.Depends[parts[1]]; !ok {
			return "no such dependency"
		}
		url := len(parts) == 3 && parts[2] == "url"
		port := len(parts) == 4 && parts[2] == "ports"
		if !url && !port {
			return "write deps.<repository>.url or deps.<repository>.ports.<name>"
		}
	case "generated":
		if in != inValue {
			return "a value generated reaches a command through env, never its line (its arguments are seen)"
		}
		if _, ok := v.file.Generated[strings.Join(parts[1:], ".")]; len(parts) != 2 || !ok {
			return "not declared in generated"
		}
	case "env":
		if len(parts) != 2 || !slices.Contains([]string{"name", "path", "base"}, parts[1]) {
			return "env gives name, path and base"
		}
	case "cpu":
		if in == inValue || len(parts) != 1 {
			return "only in a command"
		}
	case "output":
		if in != inBuild || len(parts) != 1 {
			return "only in the line of a build, which gives it the folder it builds into"
		}
	case "changed":
		if in == inValue || len(parts) != 2 || (parts[1] != "files" && parts[1] != "dirs") {
			return "changed.files or changed.dirs, in a command"
		}
	case "secrets":
		return "Colony keeps no secrets: name the variable in pass, and whoever runs the command gives its value"
	default:
		return "unknown namespace: services, ports, deps, generated, env, changed"
	}
	return ""
}

func (v *validator) database() {
	d := v.file.Database
	if d == nil {
		return
	}
	if s, ok := v.file.Services[d.Service]; !ok || s.Type != "postgres" {
		v.add("database.service", "must name a postgres service of the file")
	}
	for i, r := range d.SharedWith {
		if !repoPattern.MatchString(r) {
			v.add(fmt.Sprintf("database.shared_with[%d]", i), "%q is not a repository name", r)
		}
	}
	if d.Order < 0 {
		v.add("database.order", "cannot be negative")
	}
	v.step("database.migrate", d.Migrate)
	if _, ok := d.Seed["default"]; !ok {
		v.add("database.seed", "a default scenario is required")
	}
	for _, name := range sortedKeys(d.Seed) {
		if !namePattern.MatchString(name) {
			v.add("database.seed."+name, "name must be lowercase letters, digits and dashes")
		}
		v.step("database.seed."+name, d.Seed[name])
	}
	v.relativePaths("database.rebuild_when", d.RebuildWhen)
}

func (v *validator) step(at string, s Step) {
	if (s.Run != "") == s.HasSQL {
		v.add(at, "set run or sql, one of them")
	}
	v.relativePaths(at+".sql", s.SQL)
	for i, file := range s.SQL {
		if !strings.HasSuffix(file, ".sql") {
			v.add(fmt.Sprintf("%s.sql[%d]", at, i), "%q is not a .sql file or pattern", file)
		}
	}
}

func (v *validator) processes() {
	for _, name := range sortedKeys(v.file.Processes) {
		p := v.file.Processes[name]
		at := "processes." + name
		if !namePattern.MatchString(name) {
			v.add(at, "name must be lowercase letters, digits and dashes")
		}
		if name == MetroProcess && v.file.Metro != nil {
			v.add(at, "Colony runs metro from the metro section")
		}
		if command := v.sharingLog(name); command != "" {
			v.add(at, "its log would be that of %s, which a run of it empties: name it apart", command)
		}
		if strings.TrimSpace(p.Run) == "" {
			v.add(at+".run", "is required")
		}
		v.references(at+".run", p.Run, inLine)
		if p.Start != "" && p.Start != "auto" && p.Start != "manual" && p.Start != "never" {
			v.add(at+".start", "must be auto, manual or never")
		}
		if p.Port != "" && !slices.Contains(v.file.Ports, p.Port) {
			v.add(at+".port", "no such port")
		}
		if p.Ready != "" && !readyLog.MatchString(p.Ready) && !strings.HasPrefix(p.Ready, "/") {
			v.add(at+".ready", `an HTTP path (/health) or a line of its output (log "started")`)
		}
		if strings.HasPrefix(p.Ready, "/") && p.Port == "" {
			v.add(at+".ready", "an HTTP path needs the port of the process")
		}
		if p.Start != "never" {
			v.resources(at, p.CPU, p.Memory)
		}
	}
}

// sharingLog names the command whose log a process of that name would write, the commands of
// Colony's own included (install, its migrations, seeds and cleanup); empty when none. A log is
// named after its command, its colons made dashes.
func (v *validator) sharingLog(process string) string {
	if process == "install" || process == "install-update" || strings.HasPrefix(process, "colony-") {
		return "a command of Colony's own"
	}
	for _, commands := range []map[string]Command{v.file.Commands, v.file.Extra} {
		for _, name := range sortedKeys(commands) {
			if strings.ReplaceAll(name, ":", "-") == process {
				return "the command " + name
			}
		}
	}
	return ""
}

func (v *validator) resources(at string, cpu float64, memory Memory) {
	if cpu <= 0 {
		v.add(at+".cpu", "is required: the cores one run takes")
	}
	if memory <= 0 {
		v.add(at+".memory", "is required: the memory one run takes at most")
	}
}

func (v *validator) commands() {
	if _, ok := v.file.Commands["check"]; !ok {
		v.add("commands.check", "is required: the gate before a push")
	}
	for _, name := range sortedKeys(v.file.Commands) {
		if !slices.Contains(Vocabulary, name) {
			v.add("commands."+name, "not in the vocabulary (%s): move it to extra", strings.Join(Vocabulary, ", "))
			continue
		}
		v.command("commands."+name, name, v.file.Commands[name])
	}
	for _, name := range sortedKeys(v.file.Extra) {
		at := "extra." + name
		switch {
		case slices.Contains(Vocabulary, name):
			v.add(at, "%s belongs to commands", name)
		case !extraPattern.MatchString(name):
			v.add(at, "name must be lowercase letters, digits, colons and dashes")
		}
		v.command(at, name, v.file.Extra[name])
	}
}

func (v *validator) command(at, name string, c Command) {
	if name == "check" {
		v.check(at, c)
		return
	}
	if len(c.Steps) > 0 {
		v.add(at, "only check is a list")
		return
	}
	if strings.TrimSpace(c.Run) == "" {
		v.add(at+".run", "is required")
	}
	if strings.ReplaceAll(name, ":", "-") == MetroProcess && v.file.Metro != nil {
		v.add(at, "its log would be that of metro, which a run of it empties: name it apart")
	}
	v.references(at+".run", c.Run, inLine)
	v.commandEnv(at, c.Env)
	v.commandPass(at, c)
	v.resources(at, c.CPU, c.Memory)
	for i, pattern := range c.Inputs {
		if !doublestar.ValidatePattern(pattern) || strings.HasPrefix(pattern, "/") || strings.Contains(pattern, "..") {
			v.add(fmt.Sprintf("%s.inputs[%d]", at, i), "%q is not a pattern of the files of the repository", pattern)
		}
	}
	if c.Database != "" && c.Database != FreshDatabase {
		v.add(at+".database", "only fresh")
	}
	if c.Database == FreshDatabase && v.file.Database == nil {
		v.add(at+".database", "the file has no database")
	}
	for i, p := range c.Processes {
		_, declared := v.file.Processes[p]
		metro := p == MetroProcess && v.file.Metro != nil
		if !declared && !metro {
			v.add(fmt.Sprintf("%s.processes[%d]", at, i), "no such process")
		}
	}
	if c.Args != "" && c.Args != "required" {
		v.add(at+".args", "only required")
	}
	for i, b := range c.Builds {
		if _, ok := v.file.Target(b); !ok {
			v.add(fmt.Sprintf("%s.builds[%d]", at, i), "no such build (a target of builds, app-ios, app-android, bundle-ios, bundle-android)")
		}
	}
	for i, d := range c.Devices {
		if _, ok := v.file.Devices[d]; !ok {
			v.add(fmt.Sprintf("%s.devices[%d]", at, i), "no such device profile")
		}
	}
	if c.Concurrency < 0 {
		v.add(at+".concurrency", "cannot be negative")
	}
}

// check checks the list of check: steps naming what Colony can run, never one an agent names nor
// one on a device, and valid patterns.
func (v *validator) check(at string, c Command) {
	if c.Run != "" || len(c.Steps) == 0 {
		v.add(at, "is a list of other commands: [format, lint, typecheck, test]")
	}
	for i, step := range c.Steps {
		if !v.runnable(step.Do) || step.Do == "check" {
			v.add(fmt.Sprintf("%s[%d]", at, i), "%q is not a command, a build or the app bundle of the file", step.Do)
		}
		if sc, ok := v.file.Commands[step.Do]; ok && (len(sc.Devices) > 0 || sc.Args == "required") {
			v.add(fmt.Sprintf("%s[%d]", at, i), "%q runs on a device or on what an agent names: never a step of check", step.Do)
		}
		if sc, ok := v.file.Extra[step.Do]; ok && (len(sc.Devices) > 0 || sc.Args == "required") {
			v.add(fmt.Sprintf("%s[%d]", at, i), "%q runs on a device or on what an agent names: never a step of check", step.Do)
		}
		for j, pattern := range append(slices.Clone(step.When), step.Unless...) {
			if !doublestar.ValidatePattern(pattern) {
				v.add(fmt.Sprintf("%s[%d].when[%d]", at, i, j), "%q is not a valid pattern", pattern)
			}
		}
		if len(step.Unless) > 0 && len(step.When) == 0 {
			v.add(fmt.Sprintf("%s[%d].unless", at, i), "only with when")
		}
	}
}

// runnable says whether a step of check names something Colony can run.
func (v *validator) runnable(step string) bool {
	if _, ok := v.file.Commands[step]; ok {
		return true
	}
	if _, ok := v.file.Extra[step]; ok {
		return true
	}
	_, ok := v.file.Target(step)
	return ok
}

func (v *validator) depends() {
	for _, repo := range sortedKeys(v.file.Depends) {
		at := "depends." + repo
		if !repoPattern.MatchString(repo) {
			v.add(at, "not a repository name")
		}
		if len(v.file.Depends[repo].Processes) == 0 {
			v.add(at+".processes", "name the processes of the dependency to run")
		}
	}
}

func (v *validator) builds() {
	for _, name := range sortedKeys(v.file.Builds) {
		b := v.file.Builds[name]
		at := "builds." + name
		if !namePattern.MatchString(name) {
			v.add(at, "name must be lowercase letters, digits and dashes")
		}
		if strings.HasPrefix(name, "app-") || strings.HasPrefix(name, "bundle-") {
			v.add(at, "app-* and bundle-* are the targets of the app section")
		}
		v.native(at, b.Run, b.Key, b.Output, b.CPU, b.Memory, b.Inputs)
		for i, e := range b.Env {
			if !envPattern.MatchString(strings.TrimSuffix(e, "*")) {
				v.add(fmt.Sprintf("%s.env[%d]", at, i), "a variable name, or a prefix ending with *")
			}
		}
	}
}

// native checks what a build target and an app platform share.
func (v *validator) native(at, run, key, output string, cpu float64, memory Memory, inputs []string) {
	if strings.TrimSpace(run) == "" {
		v.add(at, "the command that builds is required")
	}
	v.references(at, run, inBuild)
	if key == "" && len(inputs) == 0 {
		v.add(at+".inputs", "set inputs or key: they say when the output can be reused")
	}
	if output == "" {
		v.add(at+".output", "is required")
	}
	v.relativePaths(at+".inputs", inputs)
	if output != "" {
		v.relativePaths(at+".output", []string{output})
	}
	v.resources(at, cpu, memory)
}

func (v *validator) metro() {
	m := v.file.Metro
	if m == nil {
		return
	}
	if m.Framework != "expo" && m.Framework != "react-native" {
		v.add("metro.framework", "must be expo or react-native")
	}
	v.resources("metro", m.CPU, m.Memory)
}

func (v *validator) app() {
	a := v.file.App
	if a == nil {
		return
	}
	if a.IOS == nil && a.Android == nil {
		v.add("app", "declare ios, android or both")
	}
	if a.ID.IOS != "" && !AppleBundleID.MatchString(a.ID.IOS) {
		v.add("app.id.ios", "%q is no bundle id: letters, digits and dashes, between dots (com.example.app)", a.ID.IOS)
	}
	if a.ID.Android != "" && !AndroidPackage.MatchString(a.ID.Android) {
		v.add("app.id.android", "%q is no package name: letters, digits and underscores, each part starting with a letter, between dots (com.example.app)", a.ID.Android)
	}
	if a.Scheme != "" && !URLScheme.MatchString(a.Scheme) {
		v.add("app.scheme", "%q is no scheme: a lowercase letter, then lowercase letters, digits, +, . and - (example)", a.Scheme)
	}
	if a.IOS != nil {
		if a.ID.IOS == "" {
			v.add("app.id.ios", "is required")
		}
		v.native("app.ios.build", a.IOS.Build, a.IOS.Key, a.IOS.Output, a.IOS.CPU, a.IOS.Memory, nil)
	}
	if a.Android != nil {
		if a.ID.Android == "" {
			v.add("app.id.android", "is required")
		}
		v.native("app.android.build", a.Android.Build, a.Android.Key, a.Android.Output, a.Android.CPU, a.Android.Memory, nil)
	}
	if a.Bundle != nil {
		if len(a.Bundle.Inputs) == 0 {
			v.add("app.bundle.inputs", "is required")
		}
		v.relativePaths("app.bundle.inputs", a.Bundle.Inputs)
		v.resources("app.bundle", a.Bundle.CPU, a.Bundle.Memory)
	}
	if v.file.Metro == nil {
		v.add("metro", "an app needs its metro section")
	}
}

func (v *validator) devices() {
	defaults := map[string]string{}
	for _, name := range sortedKeys(v.file.Devices) {
		d := v.file.Devices[name]
		at := "devices." + name
		if !namePattern.MatchString(name) {
			v.add(at, "name must be lowercase letters, digits and dashes")
		}
		switch d.Platform {
		case IOS:
			v.iosDevice(at, d)
		case Android:
			v.androidDevice(at, d)
		default:
			v.add(at+".platform", "must be ios or android")
		}
		if d.Default {
			if other, ok := defaults[d.Platform]; ok {
				v.add(at+".default", "%s is already the default of %s", other, d.Platform)
			}
			defaults[d.Platform] = name
		}
	}
}

func (v *validator) iosDevice(at string, d Device) {
	if d.Model == "" {
		v.add(at+".model", "is required")
	}
	if !iosRuntime.MatchString(d.Runtime) {
		v.add(at+".runtime", "an exact runtime (iOS 26.1)")
	}
	if v.file.App == nil || v.file.App.IOS == nil {
		v.add(at, "the app has no ios build to install")
	}
	for i, p := range d.Permissions {
		if !slices.Contains(IOSPermissions, p) {
			v.add(fmt.Sprintf("%s.permissions[%d]", at, i), "%q is not granted on a simulator; it grants %s", p, strings.Join(IOSPermissions, ", "))
		}
	}
	for i, k := range d.Keep {
		if !slices.Contains(SlimCategories, k) {
			v.add(fmt.Sprintf("%s.keep[%d]", at, i), "%q is no service of a simulator; it has %s", k, strings.Join(SlimCategories, ", "))
		}
	}
}

func (v *validator) androidDevice(at string, d Device) {
	if len(d.Keep) > 0 {
		v.add(at+".keep", "only an Apple simulator is slimmed")
	}
	if !strings.HasPrefix(d.Image, "system-images;") || !strings.HasSuffix(d.Image, ";arm64-v8a") {
		v.add(at+".image", "an arm64 system image (system-images;android-36;google_apis;arm64-v8a)")
	}
	if v.file.App == nil || v.file.App.Android == nil {
		v.add(at, "the app has no android build to install")
	}
	for i, p := range d.Permissions {
		if _, ok := AndroidPermissions[p]; !ok && !AndroidPermission.MatchString(p) {
			v.add(fmt.Sprintf("%s.permissions[%d]", at, i), "%q is no permission of an emulator: one of %s, or android.permission.<NAME>",
				p, strings.Join(slices.Sorted(maps.Keys(AndroidPermissions)), ", "))
		}
	}
}

func (v *validator) cleanup() {
	c := v.file.Cleanup
	if c == nil {
		return
	}
	v.relativePaths("cleanup.paths", c.Paths)
}

// relativePaths refuses paths leaving the worktree.
func (v *validator) relativePaths(at string, paths []string) {
	for i, p := range paths {
		clean := path.Clean(p)
		if p == "" || path.IsAbs(p) || clean == ".." || strings.HasPrefix(clean, "../") || clean == "." {
			v.add(fmt.Sprintf("%s[%d]", at, i), "%q must stay inside the repository", p)
		}
	}
}

// tooOldMailpit says whether an image is a Mailpit before v1.32.0, which does not record the
// SMTP login of a mail.
func tooOldMailpit(image string) bool {
	tag, ok := strings.CutPrefix(image, "axllent/mailpit:v")
	if !ok {
		return false
	}
	parts := strings.SplitN(tag, ".", 3)
	if len(parts) < 2 {
		return true
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return true
	}
	return major < 1 || (major == 1 && minor < 32)
}
