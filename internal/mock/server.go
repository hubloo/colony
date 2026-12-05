package mock

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Bounds of what a mock keeps, and where.
const (
	// DefaultAddr is where the service answers the mocks: on the Mac alone.
	DefaultAddr = "127.0.0.1:19990"
	// MaxCalls is how many calls a mock of an environment keeps, the oldest dropped first.
	MaxCalls = 1000
	// MaxBody is how much of the body of a call is read and kept.
	MaxBody = 256 << 10
	// CallsPath, under the URL of a mock, lists its calls (GET) or forgets them (DELETE).
	CallsPath = "_colony/calls"
)

var (
	// ErrUnknownMock is returned when an environment has no mock of that name.
	ErrUnknownMock = errors.New("UNKNOWN_MOCK")
	// ErrNoSecret is returned for keys asked without the secret of the root they are made with.
	ErrNoSecret = errors.New("NO_MOCK_SECRET")
)

// Hidden is what a call keeps of the value of a header that carries a credential.
const Hidden = "(hidden)"

// credentialWords are the words of the names of headers that carry a credential, whose values the
// calls never keep: authorization, proxy-authorization, cookie, x-api-key, x-auth-token…
var credentialWords = []string{"auth", "cookie", "token", "secret", "password", "session", "signature", "credential", "api-key", "apikey"}

// Call is a request a mock was given, and how it answered.
type Call struct {
	At     time.Time `json:"at"`
	Method string    `json:"method"`
	Path   string    `json:"path"`
	// Query is the query of the request, the value of a parameter carrying a credential Hidden.
	Query string `json:"query,omitempty"`
	// Headers are those of the request, by their name in lowercase; the value of one carrying a
	// credential is Hidden.
	Headers map[string]string `json:"headers,omitempty"`
	// Body is the body of the request, its first MaxBody bytes; the value of a field carrying a
	// credential, of a form or of JSON, is Hidden.
	Body string `json:"body,omitempty"`
	// Route is the route that answered (sms.yaml#2), empty when none matched.
	Route  string `json:"route,omitempty"`
	Status int    `json:"status"`
}

// Server answers the mocks of every environment of the Mac, under /m/<key>/<mock>/.
type Server struct {
	// Routes gives the worktree of the environment of a key and the folder of the routes of its
	// mock in it; ErrUnknownMock when the key names no environment or the environment no such
	// mock.
	Routes func(ctx context.Context, key, mock string) (worktree, folder string, err error)
	Now    func() time.Time

	mu    sync.Mutex
	calls map[string][]Call
}

// Key is the part of the URL of the mocks of an environment: a keyed hash, with a secret of the
// root, of its name and of when it was made. A program that does not read the root, a page of a
// browser among them, cannot guess it, and an environment made again under the same name has
// another one: nothing of the calls of the one before.
func Key(secret []byte, env string, created time.Time) (string, error) {
	if len(secret) == 0 {
		return "", ErrNoSecret
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = io.WriteString(mac, "colony-mock\x00"+env+"\x00"+created.UTC().Format(time.RFC3339Nano))
	return hex.EncodeToString(mac.Sum(nil)[:12]), nil
}

// URL is the URL of a mock of an environment, the base its code calls.
func URL(addr, key, mock string) string {
	return "http://" + addr + "/m/" + key + "/" + mock
}

// Calls gives the calls of a mock of an environment, oldest first.
func (s *Server) Calls(key, mock string) []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call{}, s.calls[key+"/"+mock]...)
}

// Retain forgets the calls of the keys keep refuses: those of environments gone.
func (s *Server) Retain(keep func(key string) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.calls {
		key, _, _ := strings.Cut(k, "/")
		if !keep(key) {
			delete(s.calls, k)
		}
	}
}

// Clear forgets the calls of a mock of an environment, or of all its mocks when mock is empty.
func (s *Server) Clear(key, mock string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.calls {
		if k == key+"/"+mock || (mock == "" && strings.HasPrefix(k, key+"/")) {
			delete(s.calls, k)
		}
	}
}

func (s *Server) note(key, mock string, c Call) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls == nil {
		s.calls = map[string][]Call{}
	}
	k := key + "/" + mock
	s.calls[k] = append(s.calls[k], c)
	if n := len(s.calls[k]); n > MaxCalls {
		s.calls[k] = s.calls[k][n-MaxCalls:]
	}
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 4)
	if len(parts) < 3 || parts[0] != "m" {
		http.NotFound(w, r)
		return
	}
	key, name, rest := parts[1], parts[2], "/"
	if len(parts) == 4 {
		rest += parts[3]
	}
	worktree, folder, err := s.Routes(r.Context(), key, name)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrUnknownMock) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	if rest == "/"+CallsPath {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, s.Calls(key, name))
		case http.MethodDelete:
			s.Clear(key, name)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, MaxBody))
	headers := headersOf(r.Header)
	call := Call{
		At: s.now(), Method: r.Method, Path: rest, Query: hideQuery(r.URL.RawQuery), Headers: hide(headers),
		Body: hideBody(r.Header.Get("Content-Type"), body),
	}
	routes, err := Load(worktree, folder)
	if err != nil {
		call.Status = http.StatusInternalServerError
		s.note(key, name, call)
		writeJSON(w, call.Status, map[string]string{"error": err.Error()})
		return
	}
	req := request{method: r.Method, path: rest, query: r.URL.Query(), headers: headers, fields: fieldsOf(r.Header.Get("Content-Type"), body)}
	for _, route := range routes {
		params, ok := route.match(req)
		if !ok {
			continue
		}
		call.Route = route.At
		call.Status = route.Respond.status()
		// Kept before it is answered: whoever got the answer finds the call.
		s.note(key, name, call)
		answer(w, route.Respond, values{path: params, query: req.query, body: req.fields})
		return
	}
	call.Status = http.StatusNotFound
	s.note(key, name, call)
	writeJSON(w, call.Status, map[string]string{
		"error": fmt.Sprintf("no route of the mock %s matches %s %s: add one to its routes", name, r.Method, rest),
	})
}

func headersOf(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	return out
}

// credential says whether a name of a header, of a parameter of the query or of a field of a body
// carries a credential, whatever its case; _ reads as - (api_key).
func credential(name string) bool {
	name = strings.ReplaceAll(strings.ToLower(name), "_", "-")
	return slices.ContainsFunc(credentialWords, func(word string) bool { return strings.Contains(name, word) })
}

// hide gives the headers with the value of each that carries a credential Hidden: a route still
// matches it, but a call never keeps it.
func hide(headers map[string]string) map[string]string {
	out := make(map[string]string, len(headers))
	for name, value := range headers {
		if credential(name) {
			value = Hidden
		}
		out[name] = value
	}
	return out
}

// hideQuery gives a query, or a form, with the value of each parameter that carries a credential
// Hidden, the others as they came.
func hideQuery(raw string) string {
	if raw == "" {
		return raw
	}
	parts := strings.Split(raw, "&")
	for i, part := range parts {
		key, _, valued := strings.Cut(part, "=")
		name, err := url.QueryUnescape(key)
		if err != nil {
			name = key
		}
		if valued && credential(name) {
			parts[i] = key + "=" + Hidden
		}
	}
	return strings.Join(parts, "&")
}

// hideBody gives a body with the value of each field that carries a credential Hidden: of a form,
// or of a JSON value at any depth. A body that is neither, or carries no credential, is kept as
// it came.
func hideBody(contentType string, body []byte) string {
	media, _, _ := mime.ParseMediaType(contentType)
	if media == "application/x-www-form-urlencoded" {
		return hideQuery(string(body))
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() || !hideFields(v) {
		return string(body)
	}
	data, err := json.Marshal(v)
	if err != nil {
		return string(body)
	}
	return string(data)
}

// hideFields replaces the value of each field of a JSON value that carries a credential with
// Hidden, and says whether it replaced one.
func hideFields(v any) bool {
	hid := false
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			if credential(k) {
				t[k] = Hidden
				hid = true
				continue
			}
			hid = hideFields(e) || hid
		}
	case []any:
		for _, e := range t {
			hid = hideFields(e) || hid
		}
	}
	return hid
}

// fieldsOf reads the fields of a body: those of a form, or of a JSON object, nested ones as a.b.
func fieldsOf(contentType string, body []byte) map[string]string {
	fields := map[string]string{}
	media, _, _ := mime.ParseMediaType(contentType)
	if media == "application/x-www-form-urlencoded" {
		form, err := url.ParseQuery(string(body))
		if err == nil {
			for k := range form {
				fields[k] = form.Get(k)
			}
		}
		return fields
	}
	var v any
	if json.Unmarshal(body, &v) == nil {
		flatten("", v, fields)
	}
	return fields
}

func flatten(prefix string, v any, into map[string]string) {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			flatten(join(prefix, k), e, into)
		}
	case []any:
		for i, e := range t {
			flatten(join(prefix, strconv.Itoa(i)), e, into)
		}
	case nil:
		into[prefix] = "null"
	case string:
		into[prefix] = t
	default:
		data, _ := json.Marshal(t)
		into[prefix] = string(data)
	}
}

func join(prefix, k string) string {
	if prefix == "" {
		return k
	}
	return prefix + "." + k
}

// values are what the strings of an answer may name.
type values struct {
	path  map[string]string
	query url.Values
	body  map[string]string
}

var placeholder = regexp.MustCompile(`\{\{\s*(path|query|body)\.([A-Za-z0-9_.\-]+)\s*\}\}`)

func (v values) fill(s string) string {
	return placeholder.ReplaceAllStringFunc(s, func(m string) string {
		parts := placeholder.FindStringSubmatch(m)
		switch parts[1] {
		case "path":
			return v.path[parts[2]]
		case "query":
			return v.query.Get(parts[2])
		default:
			return v.body[parts[2]]
		}
	})
}

func (v values) fillAll(x any) any {
	switch t := x.(type) {
	case string:
		return v.fill(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = v.fillAll(e)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = v.fillAll(e)
		}
		return out
	default:
		return x
	}
}

// status is the status of an answer: 200 unless it says another.
func (r Respond) status() int {
	if r.Status == 0 {
		return http.StatusOK
	}
	return r.Status
}

// answer writes the answer of a route.
func answer(w http.ResponseWriter, r Respond, v values) {
	for _, k := range slices.Sorted(maps.Keys(r.Headers)) {
		w.Header().Set(k, v.fill(r.Headers[k]))
	}
	if r.JSON != nil {
		writeJSON(w, r.status(), v.fillAll(r.JSON))
		return
	}
	w.WriteHeader(r.status())
	_, _ = io.WriteString(w, v.fill(r.Body))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
