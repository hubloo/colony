package device_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/device"
	"github.com/hubloo/colony/internal/device/files"
)

const gb = colonyfile.Memory(1 << 30)

// fakeDriver is a driver of fake devices noting what it is asked: an emulator, which serves as a
// simulator too.
type fakeDriver struct {
	mu      sync.Mutex
	calls   []string
	made    int
	failing map[string]bool
	// taken are names a device the registry does not know has.
	taken map[string]bool
	// screen is what Elements gives.
	screen []device.Element
	// ready, when set, is waited for by Ready: a boot the test holds.
	ready chan struct{}
	// booting is closed by Ready as it starts waiting for ready.
	booting chan struct{}
}

var _ device.Emulator = (*fakeDriver)(nil)

func (d *fakeDriver) note(parts ...string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	call := strings.Join(parts, " ")
	d.calls = append(d.calls, call)
	for failing := range d.failing {
		if strings.HasPrefix(call, failing) {
			return errors.New("failed: " + call)
		}
	}
	return nil
}

func (d *fakeDriver) fail(calls ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failing = map[string]bool{}
	for _, c := range calls {
		d.failing[c] = true
	}
}

// count is how many calls start with prefix.
func (d *fakeDriver) count(prefix string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (d *fakeDriver) has(prefix string) bool { return d.count(prefix) > 0 }

func (d *fakeDriver) Create(_ context.Context, _ device.Profile, name string) (string, error) {
	d.mu.Lock()
	taken := d.taken[name]
	d.made++
	id := fmt.Sprintf("UDID-%d", d.made)
	d.mu.Unlock()
	if taken {
		_ = d.note("create", name, "taken")
		return "", fmt.Errorf("%w: %s", device.ErrNameTaken, name)
	}
	if err := d.note("create", name, id); err != nil {
		return "", err
	}
	return id, nil
}

func (d *fakeDriver) Ready(ctx context.Context, id string, p device.Profile) error {
	if d.ready != nil {
		if d.booting != nil {
			close(d.booting)
		}
		select {
		case <-d.ready:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return d.note("ready", id, strings.Join(p.Keep, ","))
}

func (d *fakeDriver) Rest(_ context.Context, id string) error   { return d.note("rest", id) }
func (d *fakeDriver) Delete(_ context.Context, id string) error { return d.note("delete", id) }
func (d *fakeDriver) Forget(_ context.Context, name string) error {
	return d.note("forget", name)
}

func (d *fakeDriver) Serial(_ context.Context, id string) (string, error) {
	return "serial-of-" + id, nil
}

func (d *fakeDriver) Install(_ context.Context, id, app string) error {
	data, err := os.ReadFile(filepath.Join(app, "App")) //nolint:gosec // the app the test built
	if err != nil {
		return err
	}
	return d.note("install", id, strings.TrimSpace(string(data)))
}

func (d *fakeDriver) Grant(_ context.Context, id, app string, perms []string) error {
	return d.note("grant", id, app, strings.Join(perms, ","))
}

func (d *fakeDriver) Open(_ context.Context, id, app, server string) error {
	return d.note("open", id, app, server)
}

func (d *fakeDriver) Screenshot(_ context.Context, id, path string) error {
	if err := d.note("shot", id); err != nil {
		return err
	}
	return os.WriteFile(path, []byte("png"), 0o600)
}

func (d *fakeDriver) Logs(_ context.Context, id, app string, lines int) (string, error) {
	return strings.Repeat(app+" log\n", lines), d.note("logs", id)
}

func (d *fakeDriver) Location(_ context.Context, id string, _, _ float64) error {
	return d.note("location", id)
}

func (d *fakeDriver) Memory(device.Profile) colonyfile.Memory { return gb }

func (d *fakeDriver) Forward(_ context.Context, id string, ports []int) error {
	names := make([]string, 0, len(ports))
	for _, p := range ports {
		names = append(names, strconv.Itoa(p))
	}
	return d.note("forward", id, strings.Join(names, ","))
}

func (d *fakeDriver) Elements(context.Context, string) ([]device.Element, error) {
	return d.screen, nil
}

func (d *fakeDriver) TapAt(_ context.Context, id string, x, y float64) error {
	return d.note("tap", id, strconv.FormatFloat(x, 'f', 0, 64)+","+strconv.FormatFloat(y, 'f', 0, 64))
}

func (d *fakeDriver) Type(_ context.Context, id, text string) error { return d.note("type", id, text) }

func (d *fakeDriver) Swipe(_ context.Context, id, direction string) error {
	return d.note("swipe", id, direction)
}

func (d *fakeDriver) Press(_ context.Context, id, button string) error {
	return d.note("press", id, button)
}

// simulator is a fakeDriver seen as a simulator only: it forwards no port.
type simulator struct{ device.Driver }

// fakeQueue holds places within a budget of devices, the others waiting for one to come back.
type fakeQueue struct {
	mu      sync.Mutex
	budget  int
	held    int
	changed chan struct{}
	err     error
	// onHold, when set, runs as a place is held, the lock of the queue released.
	onHold func(device.Place)
}

func newQueue(budget int) *fakeQueue {
	return &fakeQueue{budget: budget, changed: make(chan struct{})}
}

func (q *fakeQueue) Hold(ctx context.Context, place device.Place) (func(), error) {
	release, err := q.hold(ctx)
	q.mu.Lock()
	onHold := q.onHold
	q.mu.Unlock()
	if err == nil && onHold != nil {
		onHold(place)
	}
	return release, err
}

func (q *fakeQueue) hold(ctx context.Context) (func(), error) {
	q.mu.Lock()
	for q.err == nil && q.held >= q.budget {
		changed := q.changed
		q.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		q.mu.Lock()
	}
	defer q.mu.Unlock()
	if q.err != nil {
		return nil, q.err
	}
	q.held++
	var once sync.Once
	return func() {
		once.Do(func() {
			q.mu.Lock()
			defer q.mu.Unlock()
			q.held--
			close(q.changed)
			q.changed = make(chan struct{})
		})
	}, nil
}

func (q *fakeQueue) holding() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.held
}

var iphone = device.Profile{Platform: "ios", Model: "iPhone 17", Runtime: "iOS 26.1", Keep: []string{"web", "store"}}

const iphonePool = "ios-iphone-17-ios-26-1-store-web"

// clock is a time the test moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type rig struct {
	pool     *device.Pool
	drv      *fakeDriver
	queue    *fakeQueue
	clock    *clock
	registry device.Registry
}

// newRig is a pool of fake simulators and emulators, sized by settings, in a queue holding ten
// devices.
func newRig(t *testing.T, settings device.Settings) rig {
	t.Helper()
	drv := &fakeDriver{}
	c := &clock{now: time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)}
	q := newQueue(10)
	registry := files.New(filepath.Join(t.TempDir(), "devices.json"))
	pool := device.NewPool(device.PoolConfig{
		Registry: registry, Simulator: simulator{drv}, Emulator: drv, Queue: q, Settings: settings, Now: c.Now,
	})
	return rig{pool: pool, drv: drv, queue: q, clock: c, registry: registry}
}

func (r rig) list(t *testing.T) []device.Device {
	t.Helper()
	all, err := r.pool.List(t.Context())
	require.NoError(t, err)
	return all
}

func names(devices []device.Device) []string {
	out := make([]string, 0, len(devices))
	for _, d := range devices {
		out = append(out, d.Name)
	}
	slices.Sort(out)
	return out
}

// within fails the test when done is not closed within a bound no busy machine reaches.
func within(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not happen", what)
	}
}
