// Package client is the public Go client of the service of Colony. It reaches the service over the
// Unix socket under its root, starts the service when nothing answers there, and refuses a service
// whose API it does not know. The command line of Colony is a client of this package, as any other
// program.
package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
	"github.com/hubloo/colony/pkg/kit/config"
)

// APIVersion is the version of the API this client speaks.
const APIVersion = "v1"

// DefaultStartTimeout is how long a client waits for the service it starts to answer.
const DefaultStartTimeout = 30 * time.Second

var (
	// ErrNotRunning is returned when nothing answers on the socket and the client was not given
	// the program to start the service with.
	ErrNotRunning = errors.New("SERVICE_NOT_RUNNING")
	// ErrStartFailed is returned when the service the client started never answered: it exited,
	// or did not answer in time.
	ErrStartFailed = errors.New("SERVICE_START_FAILED")
	// ErrIncompatibleAPI is returned by a service that does not serve the API of this client.
	ErrIncompatibleAPI = errors.New("INCOMPATIBLE_API")
	// ErrServiceLost is returned when the service went away while it answered: it stopped or
	// crashed.
	ErrServiceLost = errors.New("SERVICE_LOST")
	// ErrDropped ends the events of a subscriber that fell behind: it missed the events after the
	// last it read, and subscribes again.
	ErrDropped = errors.New("SUBSCRIBER_DROPPED")
)

// Options configure a Client.
type Options struct {
	// Root is the root of Colony whose service the client reaches; empty for DefaultRoot.
	Root string
	// Program is the colony executable the client starts the service with, as `<Program> serve`,
	// when nothing answers on the socket: a path, or a name New looks up in PATH. Empty, the client
	// never starts the service: it fails with ErrNotRunning instead.
	Program string
	// Environ is the environment the service starts with, as KEY=value entries, COLONY_ROOT set
	// to Root over it; nil for the environment of this process.
	Environ []string
	// Fetch fetches a bare clone, an absolute path, from its origin, with the credentials of this
	// account. The service of a root several accounts share asks it of the client whose request needs
	// a fetch, having no credentials of its own; nil, such a request fails (NO_FETCHER). The clone
	// belongs to the account of the service, which git trusts only once told to (safe.directory).
	Fetch func(ctx context.Context, clone string) error
	// StartTimeout bounds the wait for the service the client starts; zero for
	// DefaultStartTimeout.
	StartTimeout time.Duration
}

// Client talks to the service of a root over its socket. It is safe for concurrent use.
type Client struct {
	paths        Paths
	program      string
	environ      []string
	startTimeout time.Duration
	fetch        func(ctx context.Context, clone string) error
	http         *http.Client
	// spawn starts the service and returns the channel its exit code comes on.
	spawn func() (<-chan int, error)

	mu sync.Mutex
	// checked tells that the service answering now serves the API of this client.
	checked bool
	// shared tells that several accounts share the root of the service last checked, which fetches
	// through its clients.
	shared bool
	// started is when the service whose events the client last read started, from its hello.
	started time.Time
}

// New returns a client of the service of the root of opts. It reaches nothing yet: the first
// request dials the socket.
func New(opts Options) (*Client, error) {
	root := opts.Root
	if root == "" {
		var err error
		if root, err = DefaultRoot(); err != nil {
			return nil, err
		}
	}
	if err := CheckRoot(root); err != nil {
		return nil, err
	}
	program, err := absolute(opts.Program)
	if err != nil {
		return nil, err
	}
	environ := opts.Environ
	if environ == nil {
		environ = config.Environ()
	}
	startTimeout := opts.StartTimeout
	if startTimeout <= 0 {
		startTimeout = DefaultStartTimeout
	}
	c := &Client{
		paths:        Paths{Root: root},
		program:      program,
		environ:      environ,
		startTimeout: startTimeout,
		fetch:        opts.Fetch,
	}
	socket := c.paths.Socket()
	c.http = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		DisableCompression: true,
	}}
	c.spawn = c.spawnService
	return c, nil
}

// absolute returns program as an absolute path: the service runs in its root, where a relative
// path would name something else. A bare name is looked up in PATH.
func absolute(program string) (string, error) {
	if program == "" {
		return "", nil
	}
	if !strings.ContainsRune(program, filepath.Separator) {
		found, err := exec.LookPath(program)
		if err != nil {
			return "", fmt.Errorf("find the program %q that starts the service: %w", program, err)
		}
		program = found
	}
	abs, err := filepath.Abs(program)
	if err != nil {
		return "", fmt.Errorf("find the program %q that starts the service: %w", program, err)
	}
	return abs, nil
}

// Close lets go of the connections the client keeps open between two requests, for a program that
// keeps running once done with the client. The client still works after it.
func (c *Client) Close() {
	c.http.CloseIdleConnections()
}

// Paths are the files of the service this client reaches.
func (c *Client) Paths() Paths {
	return c.paths
}

// APIError is an answer of the service that is not a success.
type APIError struct {
	// Status is the HTTP status of the answer.
	Status int
	// Code is the stable code of the error, such as NOT_FOUND.
	Code string
	// Message is the sentence of the service.
	Message string
	// ExitCode is the exit code of colony the service says the error stands for; 0 when it does
	// not say.
	ExitCode int
}

// Error reads as the code, then the sentence of the service: "NOT_FOUND: no route /v1/runs"; as
// the sentence alone when it starts with the code already.
func (e *APIError) Error() string {
	if strings.HasPrefix(e.Message, e.Code) {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// Is tells whether target is the error the code of e names: an error whose text is that code, as
// the errors of Colony are, so that errors.Is(err, ErrSomething) holds across the socket.
func (e *APIError) Is(target error) bool {
	return target != nil && target.Error() == e.Code
}

// unmarshal reads the JSON of a message, ignoring the fields a newer service added.
var unmarshal = protojson.UnmarshalOptions{DiscardUnknown: true}

// maxErrorBody bounds what is read of an answer that is not a success.
const maxErrorBody = 64 << 10

// request sends a request to path and returns the answer of a success, whose body the caller
// closes. When nothing answers and the client has a program, it starts the service, checks its
// API, and sends the request again: nothing was sent the first time.
func (c *Client) request(ctx context.Context, method, path string) (*http.Response, error) {
	return c.requestWith(ctx, method, path, nil)
}

// requestWith is request with the body of a message, in JSON; none when msg is nil.
func (c *Client) requestWith(ctx context.Context, method, path string, msg proto.Message) (*http.Response, error) {
	var body []byte
	if msg != nil {
		var err error
		if body, err = protojson.Marshal(msg); err != nil {
			return nil, fmt.Errorf("encode the request: %w", err)
		}
	}
	resp, err := c.send(ctx, method, path, body)
	if err != nil && absent(err) {
		if c.program == "" {
			return nil, fmt.Errorf("%w: nothing answers on %s", ErrNotRunning, c.paths.Socket())
		}
		if err := c.start(ctx); err != nil {
			return nil, err
		}
		// The service just started may be another colony than the one the client checked.
		if path != versionPath {
			if err := c.checkAPI(ctx); err != nil {
				return nil, err
			}
		}
		resp, err = c.send(ctx, method, path, body)
	}
	if err != nil {
		if ctx.Err() == nil && lost(err) {
			return nil, fmt.Errorf("%w: the service on %s went away: %w", ErrServiceLost, c.paths.Socket(), err)
		}
		return nil, fmt.Errorf("reach the service on %s: %w", c.paths.Socket(), err)
	}
	if resp.StatusCode != http.StatusOK {
		defer func() { _ = resp.Body.Close() }()
		return nil, readError(resp)
	}
	return resp, nil
}

func (c *Client) send(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	var reader io.Reader = http.NoBody
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://colony"+path, reader)
	if err != nil {
		return nil, fmt.Errorf("make the request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err //nolint:wrapcheck // it names the request; request says where it went
	}
	return resp, nil
}

// absent tells a socket nothing listens on, missing or refusing, from any other failure: nothing
// was sent.
func absent(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}

// lost tells a connection the service closed before it answered.
func lost(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

// readError reads the error an answer that is not a success carries.
func readError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var e colonyv1.Error
	if err := unmarshal.Unmarshal(body, &e); err != nil || e.GetCode() == "" {
		return &APIError{
			Status:  resp.StatusCode,
			Code:    "UNEXPECTED_ANSWER",
			Message: strings.TrimSpace(resp.Status + ": " + string(bytes.TrimSpace(body))),
		}
	}
	return &APIError{Status: resp.StatusCode, Code: e.GetCode(), Message: e.GetMessage(), ExitCode: int(e.GetExitCode())}
}

// readMessage reads the body of a success into msg.
func readMessage(resp *http.Response, msg proto.Message) error {
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("%w: read the answer: %w", ErrServiceLost, err)
	}
	if err := unmarshal.Unmarshal(body, msg); err != nil {
		return fmt.Errorf("read the answer: %w", err)
	}
	return nil
}
