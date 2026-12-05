package api

import (
	"net/http"
	"strings"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hubloo/colony/internal/mock"
	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

// listMockCalls answers the calls of the mocks of the environment of a folder, oldest first.
func (a *api) listMockCalls(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.ListMockCallsRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	e, names, err := a.mocksOf(req.GetFolder(), req.GetMock())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	calls, err := a.mocks.Calls(e, names)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.ListMockCallsResponse{Environment: e.Name, Calls: mockCallsOf(calls), Mocks: names})
}

// clearMockCalls forgets the calls of the mocks of the environment of a folder.
func (a *api) clearMockCalls(w http.ResponseWriter, r *http.Request) {
	var req colonyv1.ClearMockCallsRequest
	if !a.enc.decode(w, r, &req) {
		return
	}
	e, names, err := a.mocksOf(req.GetFolder(), req.GetMock())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.mocks.Clear(e, names); err != nil {
		a.fail(w, r, err)
		return
	}
	a.enc.message(w, r, http.StatusOK, &colonyv1.ClearMockCallsResponse{Environment: e.Name, Mocks: names})
}

// mocksOf finds the environment of a folder and the mocks a request names in its colony.yaml: the
// one named, or every one.
func (a *api) mocksOf(folder, name string) (mock.Environment, []string, error) {
	e, f, err := a.jobs.MockEnvironment(folder)
	if err != nil {
		return mock.Environment{}, nil, err //nolint:wrapcheck // names the environment
	}
	names, err := mock.Mocks(f, name)
	if err != nil {
		return mock.Environment{}, nil, err //nolint:wrapcheck // names the mocks there are
	}
	return e, names, nil
}

// mockCallsOf are calls of mocks, as the API gives them: the text of a call made valid UTF-8, a
// byte that is not replaced, as JSON and protobuf need.
func mockCallsOf(calls []mock.Called) []*colonyv1.MockCall {
	out := make([]*colonyv1.MockCall, 0, len(calls))
	for _, c := range calls {
		headers := make(map[string]string, len(c.Headers))
		for k, v := range c.Headers {
			headers[validUTF8(k)] = validUTF8(v)
		}
		out = append(out, &colonyv1.MockCall{
			Mock: c.Mock, At: timestamppb.New(c.At), Method: validUTF8(c.Method), Path: validUTF8(c.Path), Query: validUTF8(c.Query),
			Headers: headers, Body: validUTF8(c.Body), Route: c.Route, Status: int32(c.Status), //nolint:gosec // a status fits
		})
	}
	return out
}

func validUTF8(s string) string { return strings.ToValidUTF8(s, "�") }
