// Package mock is the service of type mock of colony.yaml: the service of Colony answers the
// requests of an environment to an outside API it fakes (SMS, push, payments), from the routes its
// repository keeps (services.<name>.routes, a folder of YAML files), and keeps what it was asked,
// for the tests and the agent to check (docs/mocks.md).
package mock

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/token"
)

// ErrInvalidRoutes is returned when the routes of a mock cannot be read.
var ErrInvalidRoutes = errors.New("INVALID_MOCK_ROUTES")

// Route is how a mock answers a request it matches.
type Route struct {
	Name    string  `yaml:"name"`
	When    When    `yaml:"when"`
	Respond Respond `yaml:"respond"`
	// At is the file of the route and its place in it (sms.yaml#2).
	At string `yaml:"-"`
}

// When is what a request must be: each field given must match, a value "*" only being present.
type When struct {
	Method string `yaml:"method"`
	// Path is matched segment by segment: {name} takes one segment, ** at the end the rest.
	Path    string            `yaml:"path"`
	Query   map[string]string `yaml:"query"`
	Headers map[string]string `yaml:"headers"`
	// Body holds fields of a JSON body (a.b for a nested one) or of a form.
	Body map[string]string `yaml:"body"`
}

// Respond is the answer: a status, headers, and a JSON value or a text. Their strings may name
// what was asked: {{path.id}}, {{query.page}}, {{body.to}}.
type Respond struct {
	Status  int               `yaml:"status"`
	Headers map[string]string `yaml:"headers"`
	JSON    any               `yaml:"json"`
	Body    string            `yaml:"body"`
}

// Load reads the routes of a folder of a worktree, its files in alphabetical order, each a list of
// routes. Everything is opened through the worktree as a root (os.Root), which no link nor rename
// leads out of, a file must be no link and have no other name, and an error names the file and
// line, never its text: the routes are the repository's, read by the service.
func Load(worktree, folder string) ([]Route, error) {
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidRoutes, err)
	}
	defer func() { _ = root.Close() }()
	dir, err := root.OpenRoot(folder)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s: no such folder", ErrInvalidRoutes, folder)
		}
		// os.Root refuses a path leading out of the worktree, a link or .. on the way.
		return nil, fmt.Errorf("%w: %s is outside the worktree or no folder", ErrInvalidRoutes, folder)
	}
	defer func() { _ = dir.Close() }()
	listing, err := dir.Open(".")
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidRoutes, folder, errors.Unwrap(err))
	}
	entries, err := listing.ReadDir(-1)
	_ = listing.Close()
	if err != nil {
		return nil, fmt.Errorf("%w: %s: unreadable", ErrInvalidRoutes, folder)
	}
	var names []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".yaml") && !strings.HasSuffix(e.Name(), ".yml") {
			continue
		}
		// A link is refused, never skipped: the routes it would give are missing.
		if e.Type()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: %s: a link, not a file of its own", ErrInvalidRoutes, e.Name())
		}
		names = append(names, e.Name())
	}
	slices.Sort(names)
	var all []Route
	for _, name := range names {
		data, err := readRegular(dir, name)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrInvalidRoutes, name, err)
		}
		var routes []Route
		if err := yaml.UnmarshalWithOptions(data, &routes, yaml.Strict()); err != nil {
			return nil, fmt.Errorf("%w: %s: %s", ErrInvalidRoutes, name, yamlProblem(err))
		}
		for i := range routes {
			routes[i].At = fmt.Sprintf("%s#%d", name, i+1)
			if err := routes[i].check(); err != nil {
				return nil, fmt.Errorf("%w: %s: %w", ErrInvalidRoutes, routes[i].At, err)
			}
		}
		all = append(all, routes...)
	}
	return all, nil
}

// readRegular reads a file of a folder that is no link, even one swapped in since it was listed.
func readRegular(dir *os.Root, name string) ([]byte, error) {
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errors.New("not a file of its own")
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	// A hard link may name a file outside the worktree: one name only.
	if err != nil || !info.Mode().IsRegular() || links(info) != 1 {
		return nil, errors.New("not a file of its own")
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, errors.New("unreadable")
	}
	return data, nil
}

func links(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 0
}

// yamlProblem says where a file is not routes, without quoting it.
func yamlProblem(err error) string {
	var located interface{ GetToken() *token.Token }
	if errors.As(err, &located) && located.GetToken() != nil && located.GetToken().Position != nil {
		return fmt.Sprintf("line %d: not a list of routes", located.GetToken().Position.Line)
	}
	return "not a list of routes"
}

func (r Route) check() error {
	if !strings.HasPrefix(r.When.Path, "/") {
		return errors.New("when.path must start with /")
	}
	if i := strings.Index(r.When.Path, "**"); i >= 0 && i != len(r.When.Path)-2 {
		return errors.New("** ends a path only")
	}
	if r.Respond.Status != 0 && (r.Respond.Status < 100 || r.Respond.Status > 599) {
		return fmt.Errorf("respond.status %d is not an HTTP status", r.Respond.Status)
	}
	if r.Respond.JSON != nil && r.Respond.Body != "" {
		return errors.New("respond has json or body, not both")
	}
	return nil
}

// request is what a route is matched against.
type request struct {
	method  string
	path    string
	query   url.Values
	headers map[string]string
	// fields are those of its JSON body (a.b nested) or of its form.
	fields map[string]string
}

// match says whether a route matches a request, and the segments its path named.
func (r Route) match(req request) (map[string]string, bool) {
	if r.When.Method != "" && !strings.EqualFold(r.When.Method, req.method) {
		return nil, false
	}
	params, ok := matchPath(r.When.Path, req.path)
	if !ok {
		return nil, false
	}
	for k, want := range r.When.Query {
		if !matchValue(want, req.query.Get(k), req.query.Has(k)) {
			return nil, false
		}
	}
	for k, want := range r.When.Headers {
		got, has := req.headers[strings.ToLower(k)]
		if !matchValue(want, got, has) {
			return nil, false
		}
	}
	for k, want := range r.When.Body {
		got, has := req.fields[k]
		if !matchValue(want, got, has) {
			return nil, false
		}
	}
	return params, true
}

func matchValue(want, got string, has bool) bool {
	if want == "*" {
		return has
	}
	return has && want == got
}

func matchPath(pattern, path string) (map[string]string, bool) {
	params := map[string]string{}
	want := strings.Split(strings.Trim(pattern, "/"), "/")
	got := strings.Split(strings.Trim(path, "/"), "/")
	for i, w := range want {
		if w == "**" {
			params["rest"] = strings.Join(got[min(i, len(got)):], "/")
			return params, true
		}
		if i >= len(got) {
			return nil, false
		}
		if name, ok := strings.CutPrefix(w, "{"); ok && strings.HasSuffix(name, "}") {
			params[strings.TrimSuffix(name, "}")] = got[i]
			continue
		}
		if w != got[i] {
			return nil, false
		}
	}
	return params, len(want) == len(got)
}
