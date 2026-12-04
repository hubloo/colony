package services_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/services"
)

// mailpit answers the API of Mailpit with mails of two environments, and records what it deletes.
type mailpit struct {
	deleted []string
	status  int
	broken  bool
	// none holds no mail.
	none bool
}

func (m *mailpit) client(t *testing.T) *http.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m.broken {
			_, _ = io.WriteString(w, "not json")
			return
		}
		if r.Method == http.MethodDelete {
			var body struct{ IDs []string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			m.deleted = append(m.deleted, body.IDs...)
			if m.status != 0 {
				w.WriteHeader(m.status)
			}
			return
		}
		if m.none {
			_, _ = io.WriteString(w, `{"messages":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"messages":[{"ID":"a","Username":"task_1"},{"ID":"b","Username":"task_2"},{"ID":"c","Username":"task_1"}]}`)
	}))
	t.Cleanup(srv.Close)
	return &http.Client{Transport: redirect{target: srv.URL}}
}

// redirect sends every request to target, whatever host it names.
type redirect struct{ target string }

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	u := *req.URL
	target, _ := http.NewRequestWithContext(req.Context(), req.Method, r.target+u.Path+"?"+u.RawQuery, req.Body)
	target.Header = req.Header
	return http.DefaultTransport.RoundTrip(target)
}

// emptied records the buckets an Emptier was asked to empty.
type emptied struct{ calls []string }

func (e *emptied) empty(_ context.Context, endpoint, bucket, key, secret string) error {
	e.calls = append(e.calls, endpoint+" "+bucket+" "+key+" "+secret)
	return nil
}

// releasing are the services of a test whose Garage holds the key of the bucket of task_1, whose
// Mailpit is mp.
func releasing(t *testing.T, c *fakeContainers, f *colonyfile.File, mp *mailpit) (services.Services, *emptied) {
	t.Helper()
	o, _ := options(t, c, f)
	e := &emptied{}
	o.Empty = e.empty
	o.HTTP = mp.client(t)
	return services.New(o), e
}

func keyed() *fakeContainers {
	outputs := garageReady()
	outputs["garage key info"] = "Key ID: GK1\nSecret key: s\n"
	return &fakeContainers{outputs: outputs}
}

func TestReleaseGivesBackWhatWasProvisioned(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	o, _ := options(t, keyed(), file())
	share, err := services.New(o).Share(ctx, "shop", env1, file())
	require.NoError(t, err)

	// What gives it back is counted apart from what made it.
	c := keyed()
	mp := &mailpit{}
	e := &emptied{}
	o.Containers, o.HTTP, o.Empty = c, mp.client(t), e.empty
	s := services.New(o)
	require.NoError(t, s.Release(ctx, "shop", share.Parts))
	assert.Equal(t, 1, c.called(`DROP DATABASE IF EXISTS "`+db1+`" WITH (FORCE)`))
	assert.Equal(t, 1, c.called("redis-cli -n 7 FLUSHDB"))
	assert.Equal(t, 1, c.called("lavinmqctl delete_vhost task_1"))
	files, err := s.Address("shop", "files", 3900)
	require.NoError(t, err)
	assert.Equal(t, []string{"http://" + files + " " + bucket1 + " GK1 s"}, e.calls)
	assert.Equal(t, 1, c.called("garage bucket delete --yes "+bucket1))
	assert.Equal(t, 1, c.called("garage key delete --yes "+bucket1))
	assert.Equal(t, 1, c.called("rm -rf /data/jetstream/"+account1))
	assert.Equal(t, []string{"a", "c"}, mp.deleted, "the mails of its login alone")
	require.NoError(t, s.Release(ctx, "shop", share.Parts), "given back again: a release that failed part way is tried again whole")

	// Given back, a part is made again when asked.
	_, err = s.Share(ctx, "shop", env1, file())
	require.NoError(t, err)
	assert.Equal(t, 1, c.called("lavinmqctl add_vhost task_1"))
}

func TestReleaseFollowsTheRecordNeverTheFile(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := keyed()
	o, r := options(t, c, file())
	s := services.New(o)
	_, err := s.Share(ctx, "shop", env1, file())
	require.NoError(t, err)

	// Release reads no colony.yaml: what an environment holds is given back from its record, even
	// once its file no longer names the service.
	only := []services.Part{}
	for _, p := range r.held() {
		if p.Type == "amqp" || p.Type == "postgres" {
			only = append(only, p)
		}
	}
	require.NoError(t, s.Release(ctx, "shop", only))
	assert.Equal(t, 2, c.called("lavinmqctl delete_vhost task_1"), "its vhost, which the file no longer names")
	assert.Equal(t, 2, c.called(`DROP DATABASE IF EXISTS "`+db1+`"`), "once before it was made, once given back")
	assert.Equal(t, 1, c.called("FLUSHDB"), "nothing it does not hold: its Redis database emptied once, before it was made")

	// A part of a service the workspace no longer runs went with its container.
	c2 := keyed()
	main := &colonyfile.File{Services: map[string]colonyfile.Service{"cache": file().Services["cache"]}}
	gone := newServices(t, c2, main)
	require.NoError(t, gone.Release(ctx, "shop", []services.Part{{Service: "db", Type: "postgres", Name: db1}, {Service: "cache", Type: "postgres", Name: db1}}))
	assert.Zero(t, c2.called("DROP DATABASE"), "neither a service gone nor one of another type")
}

func TestReleaseOfNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := &fakeContainers{}
	require.NoError(t, newServices(t, c, file()).Release(ctx, "shop", nil))
	assert.Empty(t, c.calls, "nothing held, nothing brought up")

	// A bucket never made, a mailbox without mails, an account never made.
	c = fresh()
	mp := &mailpit{}
	s, e := releasing(t, c, file(), mp)
	require.NoError(t, s.Release(ctx, "shop", []services.Part{
		{Service: "files", Type: "s3", Name: services.Bucket("task_9")},
		{Service: "mail", Type: "smtp", Name: "task_9"},
		{Service: "bus", Type: "nats", Name: services.Account("task_9")},
	}))
	assert.Zero(t, c.called("bucket delete"))
	assert.Empty(t, e.calls)
	assert.Empty(t, mp.deleted)
	assert.Zero(t, c.called("kill -s HUP"))
}

func TestReleaseRefusesWhatNamesNoPart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, p := range []services.Part{
		{Service: "db", Type: "postgres", Name: `t_x" ; drop`},
		{Service: "cache", Type: "redis", Name: "0"},
		{Service: "cache", Type: "redis", Name: "x"},
		{Service: "queue", Type: "amqp", Name: "-x"},
		{Service: "files", Type: "s3", Name: "Colony_X"},
		{Service: "bus", Type: "nats", Name: "../x"},
	} {
		c := keyed()
		err := newServices(t, c, file()).Release(ctx, "shop", []services.Part{p})
		require.Error(t, err, p.Name)
		for _, command := range []string{"DROP DATABASE", "FLUSHDB", "delete_vhost", "key info", "kill -s HUP", "jetstream"} {
			assert.Zero(t, c.called(command), "never reaches its container: %s", p.Name)
		}
	}
}

func TestReleaseFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, failing := range []string{"DROP DATABASE", "FLUSHDB", "delete_vhost", "bucket delete", "key delete", "up shop", "kill -s HUP", "rm -rf"} {
		c := keyed()
		o, _ := options(t, c, file())
		o.Empty = (&emptied{}).empty
		o.HTTP = (&mailpit{}).client(t)
		share, err := services.New(o).Share(ctx, "shop", env1, file())
		require.NoError(t, err)
		c.fail(failing)
		// The service of Colony started again since: it brings the workspace up again.
		require.Error(t, services.New(o).Release(ctx, "shop", share.Parts), failing)
	}

	c := keyed()
	o, _ := options(t, c, file())
	o.HTTP = (&mailpit{}).client(t)
	o.Empty = func(context.Context, string, string, string, string) error { return errors.New("s3 down") }
	s := services.New(o)
	bucket := []services.Part{{Service: "files", Type: "s3", Name: bucket1}}
	require.ErrorContains(t, s.Release(ctx, "shop", bucket), "s3 down")

	c = keyed()
	c.set("garage key info", "garbage")
	s, _ = releasing(t, c, file(), &mailpit{})
	require.ErrorIs(t, s.Release(ctx, "shop", bucket), services.ErrGarage)

	mail := []services.Part{{Service: "mail", Type: "smtp", Name: "task_1"}}
	for _, mp := range []*mailpit{{broken: true}, {status: http.StatusInternalServerError}} {
		s, _ = releasing(t, &fakeContainers{}, file(), mp)
		require.Error(t, s.Release(ctx, "shop", mail))
	}
	o, _ = options(t, &fakeContainers{}, file())
	o.HTTP = &http.Client{Transport: redirect{target: "http://127.0.0.1:1"}}
	require.Error(t, services.New(o).Release(ctx, "shop", mail))
}

func TestEmptyBucketReachesNothingWithoutGarage(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := services.EmptyBucket(ctx, "http://127.0.0.1:1", "colony-task-1", "GK1", "s")
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "empty colony-task-1") || strings.Contains(err.Error(), "context canceled"))
}

func TestAFreshRunHoldsItsOwnDatabase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	only := &colonyfile.File{
		Services: map[string]colonyfile.Service{"db": file().Services["db"]},
		Database: &colonyfile.Database{Service: "db"},
	}
	c := &fakeContainers{}
	o, r := options(t, c, only)
	s := services.New(o)
	run := env1
	run.Fresh = "test:e2e"
	share, err := s.Share(ctx, "core", run, only)
	require.NoError(t, err)
	assert.Equal(t, services.DatabaseOf(run), share.Values["services.db.database"])
	assert.Equal(t, []services.Part{{Service: "db", Type: "postgres", Name: services.DatabaseOf(run)}}, r.held(),
		"kept on the record of its environment: a run cut short leaves nothing behind")
	require.NoError(t, s.Release(ctx, "core", r.held()))
	assert.Equal(t, 2, c.called(`DROP DATABASE IF EXISTS "`+services.DatabaseOf(run)+`" WITH (FORCE)`), "a leftover before, its own after")
}

func TestTheDatabaseOfAnEnvironment(t *testing.T) {
	t.Parallel()
	assert.Equal(t, db1, services.DatabaseOf(env1))
	run := env1
	run.Fresh = "test:e2e"
	assert.Regexp(t, `^t_task_1_fresh_test_e2e_[0-9a-f]{10}$`, services.DatabaseOf(run))
}
