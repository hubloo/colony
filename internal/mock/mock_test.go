package mock_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/mock"
)

// secret stands for the secret of the root the keys of the environments are made with.
var secret = []byte("the secret of the root")

// made is when the environments of the tests were made.
var made = time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)

// keyOf is the key of the mocks of an environment of the tests, made at made, under a root of
// that secret.
func keyOf(t *testing.T, secret []byte, env string) string {
	t.Helper()
	key, err := mock.Key(secret, env, made)
	require.NoError(t, err)
	return key
}

const messages = `
- name: a number that does not exist
  when: { method: POST, path: '/v1/accounts/{account}/messages', body: { To: '+15550000000' } }
  respond: { status: 400, json: { code: 21211 } }
- name: send an SMS
  when: { method: POST, path: '/v1/accounts/{account}/messages', body: { To: '*' } }
  respond:
    status: 201
    headers: { X-Account: '{{path.account}}' }
    json: { sid: 'SM_{{body.To}}', page: '{{query.page}}', nested: ['{{body.To}}', 3] }
- when: { method: GET, path: /v1/files/**, headers: { Authorization: '*' } }
  respond: { body: 'file {{path.rest}}' }
- when: { method: POST, path: /v1/push, body: { message.title: hello, tokens.0: abc } }
  respond: { status: 202 }
`

func worktree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	return dir
}

func serve(t *testing.T, dir string) (*httptest.Server, string) {
	t.Helper()
	key := keyOf(t, secret, "task-1")
	srv := &mock.Server{
		Routes: func(_ context.Context, k, name string) (string, string, error) {
			if k != key || name != "sms" {
				return "", "", mock.ErrUnknownMock
			}
			return dir, "mocks/sms", nil
		},
		Now: func() time.Time { return time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC) },
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts, mock.URL(strings.TrimPrefix(ts.URL, "http://"), key, "sms")
}

func do(t *testing.T, method, target, contentType, body string, headers ...string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	require.NoError(t, err)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, string(data)
}

func TestAMockAnswersFromItsRoutesAndKeepsItsCalls(t *testing.T) {
	t.Parallel()
	_, base := serve(t, worktree(t, map[string]string{"mocks/sms/messages.yaml": messages}))

	form := url.Values{"To": {"+15555550123"}}.Encode()
	status, header, body := do(t, http.MethodPost, base+"/v1/accounts/AC1/messages?page=2", "application/x-www-form-urlencoded", form)
	assert.Equal(t, http.StatusCreated, status, body)
	assert.Equal(t, "AC1", header.Get("X-Account"))
	assert.JSONEq(t, `{"sid":"SM_+15555550123","page":"2","nested":["+15555550123",3]}`, body)

	status, _, _ = do(t, http.MethodPost, base+"/v1/accounts/AC1/messages", "application/json", `{"To":"+15550000000"}`)
	assert.Equal(t, http.StatusBadRequest, status, "the first route matching answers")

	status, _, body = do(t, http.MethodGet, base+"/v1/files/a/b.pdf", "", "", "Authorization", "Bearer x")
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "file a/b.pdf", body)
	status, _, _ = do(t, http.MethodGet, base+"/v1/files/a", "", "")
	assert.Equal(t, http.StatusNotFound, status, "a header asked for is missing")

	status, _, _ = do(t, http.MethodPost, base+"/v1/push", "application/json", `{"message":{"title":"hello"},"tokens":["abc"]}`)
	assert.Equal(t, http.StatusAccepted, status, "nested fields of a JSON body")

	status, _, body = do(t, http.MethodGet, base+"/v1/balance", "", "")
	assert.Equal(t, http.StatusNotFound, status)
	assert.Contains(t, body, "no route of the mock sms matches GET /v1/balance")

	status, _, body = do(t, http.MethodGet, base+"/"+mock.CallsPath, "", "")
	require.Equal(t, http.StatusOK, status)
	var calls []mock.Call
	require.NoError(t, json.Unmarshal([]byte(body), &calls))
	require.Len(t, calls, 6)
	assert.Equal(t, "/v1/accounts/AC1/messages", calls[0].Path)
	assert.Equal(t, "page=2", calls[0].Query)
	assert.Equal(t, form, calls[0].Body)
	assert.Equal(t, "messages.yaml#2", calls[0].Route)
	assert.Equal(t, "messages.yaml#1", calls[1].Route)
	assert.Equal(t, mock.Hidden, calls[2].Headers["authorization"], "a route matches a credential, a call never keeps it")
	assert.Empty(t, calls[5].Route)
	assert.Equal(t, http.StatusNotFound, calls[5].Status)

	status, _, _ = do(t, http.MethodDelete, base+"/"+mock.CallsPath, "", "")
	assert.Equal(t, http.StatusNoContent, status)
	_, _, body = do(t, http.MethodGet, base+"/"+mock.CallsPath, "", "")
	assert.JSONEq(t, `[]`, body)
	status, _, _ = do(t, http.MethodPut, base+"/"+mock.CallsPath, "", "")
	assert.Equal(t, http.StatusMethodNotAllowed, status)
}

func TestAMockOfAnotherEnvironmentIsNotReached(t *testing.T) {
	t.Parallel()
	ts, base := serve(t, worktree(t, map[string]string{"mocks/sms/messages.yaml": messages}))
	for _, target := range []string{
		mock.URL(strings.TrimPrefix(ts.URL, "http://"), keyOf(t, secret, "task-2"), "sms") + "/v1/x",
		mock.URL(strings.TrimPrefix(ts.URL, "http://"), keyOf(t, []byte("another root"), "task-1"), "sms") + "/v1/x",
		strings.Replace(base, "/sms", "/push", 1) + "/v1/x",
		ts.URL + "/elsewhere",
	} {
		status, _, _ := do(t, http.MethodGet, target, "", "")
		assert.Equal(t, http.StatusNotFound, status, target)
	}
	assert.NotEqual(t, keyOf(t, secret, "a"), keyOf(t, secret, "b"))
	assert.NotEqual(t, keyOf(t, secret, "a"), keyOf(t, []byte("another root"), "a"))
	assert.Len(t, keyOf(t, secret, "a"), 24)
}

func TestTheCallsOfAMockAreBounded(t *testing.T) {
	t.Parallel()
	srv := &mock.Server{Routes: func(context.Context, string, string) (string, string, error) {
		return "", "", mock.ErrUnknownMock
	}}
	assert.Empty(t, srv.Calls("k", "sms"))
	dir := worktree(t, map[string]string{"mocks/sms/a.yaml": "- when: { path: /x }\n"})
	srv.Routes = func(context.Context, string, string) (string, string, error) { return dir, "mocks/sms", nil }
	for range mock.MaxCalls + 5 {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/m/k/sms/x", nil))
		require.Equal(t, http.StatusOK, rec.Code)
	}
	assert.Len(t, srv.Calls("k", "sms"), mock.MaxCalls)
	srv.Clear("k", "")
	assert.Empty(t, srv.Calls("k", "sms"))
}

func TestRoutesThatCannotBeRead(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"not yaml":         "- when: [",
		"unknown field":    "- when: { path: /x, verb: GET }\n",
		"relative path":    "- when: { path: x }\n",
		"** in the middle": "- when: { path: /a/**/b }\n",
		"bad status":       "- when: { path: /x }\n  respond: { status: 42 }\n",
		"json and body":    "- when: { path: /x }\n  respond: { json: {}, body: x }\n",
	} {
		dir := worktree(t, map[string]string{"mocks/sms/a.yaml": content})
		_, err := mock.Load(dir, "mocks/sms")
		require.ErrorIs(t, err, mock.ErrInvalidRoutes, name)
	}
	_, err := mock.Load(t.TempDir(), "mocks/none")
	require.ErrorIs(t, err, mock.ErrInvalidRoutes)

	// An answer to a route file that cannot be read says so.
	_, base := serve(t, worktree(t, map[string]string{"mocks/sms/a.yaml": "- when: ["}))
	status, _, body := do(t, http.MethodGet, base+"/x", "", "")
	assert.Equal(t, http.StatusInternalServerError, status)
	assert.Contains(t, body, "a.yaml")
}

// The service reads the routes of every worktree: nothing outside the worktree is read, nor quoted.
func TestRoutesNeverReachOutsideTheWorktree(t *testing.T) {
	t.Parallel()
	secret := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(secret, []byte("- when: [ the-secret-token"), 0o600))

	dir := worktree(t, map[string]string{"mocks/sms/a.yaml": "- when: { path: /x }\n"})
	require.NoError(t, os.Symlink(secret, filepath.Join(dir, "mocks", "sms", "b.yaml")))
	_, err := mock.Load(dir, "mocks/sms")
	require.ErrorIs(t, err, mock.ErrInvalidRoutes, "a link is refused, never skipped")
	assert.Equal(t, "INVALID_MOCK_ROUTES: b.yaml: a link, not a file of its own", err.Error())

	dir = worktree(t, map[string]string{"mocks/sms/a.yaml": "- when: { path: /x }\n"})
	require.NoError(t, os.Link(filepath.Join(dir, "mocks", "sms", "a.yaml"), filepath.Join(dir, "mocks", "sms", "c.yaml")))
	_, err = mock.Load(dir, "mocks/sms")
	require.ErrorContains(t, err, "not a file of its own", "a hard link may name a file outside the worktree")

	dir = worktree(t, map[string]string{"x": ""})
	require.NoError(t, os.Symlink(filepath.Dir(secret), filepath.Join(dir, "mocks")))
	_, err = mock.Load(dir, "mocks")
	require.ErrorContains(t, err, "outside the worktree")
	_, err = mock.Load(dir, "../..")
	require.ErrorContains(t, err, "outside the worktree")

	dir = worktree(t, map[string]string{"mocks/sms/a.yaml": "- when: [ the-secret-token"})
	_, err = mock.Load(dir, "mocks/sms")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "the-secret-token", "never quoted")
	assert.Contains(t, err.Error(), "line 1")
}

func TestTheCallsOfEnvironmentsGoneAreForgotten(t *testing.T) {
	t.Parallel()
	dir := worktree(t, map[string]string{"mocks/sms/a.yaml": "- when: { path: /x }\n"})
	srv := &mock.Server{Routes: func(context.Context, string, string) (string, string, error) { return dir, "mocks/sms", nil }}
	for _, key := range []string{"kept", "gone"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/m/"+key+"/sms/x", nil))
	}
	srv.Retain(func(key string) bool { return key == "kept" })
	assert.Len(t, srv.Calls("kept", "sms"), 1)
	assert.Empty(t, srv.Calls("gone", "sms"))
}

func TestACallNeverKeepsACredential(t *testing.T) {
	t.Parallel()
	_, base := serve(t, worktree(t, map[string]string{
		"mocks/sms/a.yaml": "- when: { path: /x, headers: { X-Api-Key: test-key } }\n  respond: { status: 204 }\n",
	}))
	credentials := []string{
		"Authorization", "Proxy-Authorization", "Cookie", "X-Api-Key", "Api-Key", "X-Auth-Token",
		"X-Client-Secret", "X-Hub-Signature-256", "X-Session-Id",
	}
	var headers []string
	for _, name := range credentials {
		headers = append(headers, name, "the-credential")
	}
	headers = append(headers, "X-Api-Key", "test-key", "X-Idempotency-Key", "order-7", "User-Agent", "a-test")

	status, _, _ := do(t, http.MethodGet, base+"/x", "", "", headers...)
	require.Equal(t, http.StatusNoContent, status, "a route matches the value of a credential")
	_, _, body := do(t, http.MethodGet, base+"/"+mock.CallsPath, "", "")

	assert.NotContains(t, body, "the-credential")
	assert.NotContains(t, body, "test-key")
	var calls []mock.Call
	require.NoError(t, json.Unmarshal([]byte(body), &calls))
	require.Len(t, calls, 1)
	for _, name := range credentials {
		assert.Equal(t, mock.Hidden, calls[0].Headers[strings.ToLower(name)], name)
	}
	assert.Equal(t, "order-7", calls[0].Headers["x-idempotency-key"], "the name of a header is kept, and the others whole")
	assert.Equal(t, "a-test", calls[0].Headers["user-agent"])
}

func TestACallNeverKeepsACredentialOfItsQueryOrItsBody(t *testing.T) {
	t.Parallel()
	_, base := serve(t, worktree(t, map[string]string{
		"mocks/sms/a.yaml": "- when: { path: /x, query: { access_token: q-cred }, body: { user.password: b-cred } }\n  respond: { status: 204 }\n" +
			"- when: { path: /form, body: { client_secret: f-cred } }\n  respond: { status: 204 }\n",
	}))

	status, _, _ := do(t, http.MethodPost, base+"/x?access_token=q-cred&page=2&Api%5FKey=q-cred&flag", "application/json",
		`{"to":"+15551234567","user":{"password":"b-cred","name":"Ada"},"items":[{"Refresh_Token":"b-cred"}],"n":12345678901234567890}`)
	require.Equal(t, http.StatusNoContent, status, "a route matches the value of a credential")
	status, _, _ = do(t, http.MethodPost, base+"/form", "application/x-www-form-urlencoded", "To=%2B1555&client_secret=f-cred")
	require.Equal(t, http.StatusNoContent, status)
	status, _, _ = do(t, http.MethodPost, base+"/plain", "text/plain", `password=kept as it came`)
	require.Equal(t, http.StatusNotFound, status)
	_, _, body := do(t, http.MethodGet, base+"/"+mock.CallsPath, "", "")

	for _, credential := range []string{"q-cred", "b-cred", "f-cred"} {
		assert.NotContains(t, body, credential)
	}
	var calls []mock.Call
	require.NoError(t, json.Unmarshal([]byte(body), &calls))
	require.Len(t, calls, 3)
	assert.Equal(t, "access_token=(hidden)&page=2&Api%5FKey=(hidden)&flag", calls[0].Query, "the others as they came")
	assert.JSONEq(t, `{"to":"+15551234567","user":{"password":"(hidden)","name":"Ada"},"items":[{"Refresh_Token":"(hidden)"}],"n":12345678901234567890}`,
		calls[0].Body, "at any depth")
	assert.Contains(t, calls[0].Body, `"n":12345678901234567890`, "the numbers whole")
	assert.Equal(t, "To=%2B1555&client_secret=(hidden)", calls[1].Body)
	assert.Equal(t, "password=kept as it came", calls[2].Body, "neither a form nor JSON")
}

// recording records how many calls its mock kept as its answer is written.
type recording struct {
	*httptest.ResponseRecorder
	kept func() int
	seen int
}

func (r *recording) WriteHeader(status int) {
	r.seen = r.kept()
	r.ResponseRecorder.WriteHeader(status)
}

func TestACallIsKeptBeforeItIsAnswered(t *testing.T) {
	t.Parallel()
	dir := worktree(t, map[string]string{"mocks/sms/a.yaml": "- when: { path: /x }\n  respond: { status: 201, json: { ok: true } }\n"})
	srv := &mock.Server{Routes: func(context.Context, string, string) (string, string, error) { return dir, "mocks/sms", nil }}
	w := &recording{ResponseRecorder: httptest.NewRecorder(), kept: func() int { return len(srv.Calls("k", "sms")) }}

	srv.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/m/k/sms/x", nil))

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, 1, w.seen, "whoever got the answer finds the call")
}

func TestAKeyIsMadeWithTheSecretOfTheRoot(t *testing.T) {
	t.Parallel()
	_, err := mock.Key(nil, "task-1", made)
	require.ErrorIs(t, err, mock.ErrNoSecret)
	_, err = mock.Key([]byte{}, "task-1", made)
	require.ErrorIs(t, err, mock.ErrNoSecret)

	again, err := mock.Key(secret, "task-1", made.Add(time.Nanosecond))
	require.NoError(t, err)
	assert.NotEqual(t, keyOf(t, secret, "task-1"), again, "an environment made again has another key")
	local, err := mock.Key(secret, "task-1", made.In(time.FixedZone("elsewhere", 3600)))
	require.NoError(t, err)
	assert.Equal(t, keyOf(t, secret, "task-1"), local, "the same time in another zone")
}
