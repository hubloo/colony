package mock

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/vars"
)

// ErrNotServed is returned when the service does not answer the mocks: it could not listen at
// their address, which another program holds.
var ErrNotServed = errors.New("MOCKS_NOT_SERVED")

// idleTimeout closes a connection of a mock that waits that long between two requests.
const idleTimeout = 2 * time.Minute

// Called is a call made to a mock of an environment: the mock, and the call.
type Called struct {
	Mock string
	Call
}

// Listener answers the mocks of the environments of the Mac on the loopback for the life of the
// service, at the address of its configuration. An address another program holds leaves the
// mocks not served, and the rest of the service working: Served says why, and so do the commands
// of an environment declaring a mock, and every answer about their calls.
type Listener struct {
	server *Server
	secret []byte
	asked  string
	log    zerolog.Logger
	http   *http.Server

	mu        sync.Mutex
	addr      string
	notServed error
}

// NewListener returns the listener of the mocks of the environments list gives, their keys made
// with secret, to answer at addr (host:port, port 0 for any free) once started.
func NewListener(addr string, secret []byte, list func(ctx context.Context) ([]Environment, error), log zerolog.Logger) (*Listener, error) {
	routes, err := Resolve(secret, list)
	if err != nil {
		return nil, err
	}
	server := &Server{Routes: routes}
	return &Listener{
		server: server, secret: secret, asked: addr, log: log,
		http: &http.Server{Handler: server, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: idleTimeout},
	}, nil
}

// Start listens at the address of the mocks and serves them. An address it cannot listen at is no
// error: the mocks are not served, which the log and Served say, and the service works without
// them.
func (l *Listener) Start(ctx context.Context) error {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", l.asked)
	if err != nil {
		l.notServing("could not listen at", err)
		return nil
	}
	l.mu.Lock()
	l.addr = ln.Addr().String()
	l.mu.Unlock()
	l.log.Info().Str("address", l.Addr()).Msg("serving the mocks")
	go func() {
		if err := l.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			l.notServing("stopped serving the mocks at", err)
		}
	}()
	return nil
}

// notServing records why the mocks are not served, and says so in the log with the error itself:
// an address another program holds, or one the Mac cannot listen at.
func (l *Listener) notServing(what string, err error) {
	l.mu.Lock()
	l.notServed = fmt.Errorf("%w: the service %s %s (%w); give it another address (COLONY_MOCKS_ADDR) and start it again",
		ErrNotServed, what, l.asked, err)
	l.mu.Unlock()
	l.log.Warn().Err(err).Str("address", l.asked).
		Msg("the mocks are not served: the service " + what + " their address; give it another one (COLONY_MOCKS_ADDR) and start it again")
}

// Stop stops answering the mocks, the requests under way first.
func (l *Listener) Stop(ctx context.Context) error {
	if err := l.http.Shutdown(ctx); err != nil {
		return fmt.Errorf("stop serving the mocks: %w", err)
	}
	return nil
}

// Addr is the address the mocks are answered at, as bound; the one asked until then, or when they
// are not served.
func (l *Listener) Addr() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.addr == "" {
		return l.asked
	}
	return l.addr
}

// Served is nil when the mocks are served, else why they are not (ErrNotServed).
func (l *Listener) Served() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.notServed
}

// Values gives ${services.<mock>.url} of the mocks of f for the environment name made at created.
// The mocks not served, a file naming one is refused (ErrNotServed): its commands would call
// whatever holds their address.
func (l *Listener) Values(name string, created time.Time, f *colonyfile.File) (vars.Values, error) {
	if err := l.Served(); err != nil {
		return nil, err
	}
	key, err := Key(l.secret, name, created)
	if err != nil {
		return nil, err
	}
	return Values(l.Addr(), key, f), nil
}

// Calls gives the calls of mocks of an environment, every one together, oldest first.
func (l *Listener) Calls(e Environment, mocks []string) ([]Called, error) {
	if err := l.Served(); err != nil {
		return nil, err
	}
	key, err := e.Key(l.secret)
	if err != nil {
		return nil, err
	}
	var all []Called
	for _, mock := range mocks {
		for _, c := range l.server.Calls(key, mock) {
			all = append(all, Called{Mock: mock, Call: c})
		}
	}
	slices.SortStableFunc(all, func(a, b Called) int { return a.At.Compare(b.At) })
	return all, nil
}

// Clear forgets the calls of mocks of an environment.
func (l *Listener) Clear(e Environment, mocks []string) error {
	if err := l.Served(); err != nil {
		return err
	}
	key, err := e.Key(l.secret)
	if err != nil {
		return err
	}
	for _, mock := range mocks {
		l.server.Clear(key, mock)
	}
	return nil
}

// Forget forgets the calls of every mock of an environment that went, by its name and when it was
// made.
func (l *Listener) Forget(name string, created time.Time) {
	if key, err := Key(l.secret, name, created); err == nil {
		l.server.Clear(key, "")
	}
}
