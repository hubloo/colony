package device

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/hubloo/colony/internal/colonyfile"
)

// Bounds of the devices.
const (
	// IdleLease is how long a lease unused lasts before its device goes back to its pool.
	IdleLease = 15 * time.Minute
	// Attempts is how many devices a lease tries, each failing one removed and made again.
	Attempts = 3
	// DefaultWait bounds how long a lease waits for its place (in the queue, among the booted
	// devices, in its pool): as long as the queue lets any run wait.
	DefaultWait = 30 * time.Minute
)

// States of a device of the registry.
const (
	// StateFree is a device at rest, erased and shut down, which any lease of its pool takes.
	StateFree = "free"
	// StateCreating is a device its driver is making: its name is taken.
	StateCreating = "creating"
	// StatePreparing is a device a lease took, booting.
	StatePreparing = "preparing"
	// StateLeased is a device booted for the environment that holds it.
	StateLeased = "leased"
	// StateReleasing is a device going back to rest after its lease.
	StateReleasing = "releasing"
)

// Device is one of the pools: free, or leased to an environment.
type Device struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Pool     string `json:"pool"`
	State    string `json:"state"`
	// Env holds the device as As, the profile of its colony.yaml, under the lease Lease.
	Env   string `json:"env,omitempty"`
	As    string `json:"as,omitempty"`
	Lease string `json:"lease,omitempty"`
	// Kept is a lease the environment asked for itself (colony device lease), which lasts until it
	// gives it back or leaves it unused; a lease made for runs alone goes back once its last run
	// ends.
	Kept   bool      `json:"kept,omitempty"`
	Leased time.Time `json:"leased,omitzero"`
	Used   time.Time `json:"used,omitzero"`
}

// Registry keeps the devices of the Mac across the restarts of the service.
type Registry interface {
	// Load reads the devices; none when nothing was kept yet.
	Load(ctx context.Context) ([]Device, error)
	// Save writes the devices, whole and at once: a reader never sees half of them.
	Save(ctx context.Context, devices []Device) error
}

// Place is what a booted device holds in the queue of the Mac.
type Place struct {
	Env  string
	Repo string
	// Name is the place in the queue, one per name and environment.
	Name   string
	CPU    float64
	Memory colonyfile.Memory
}

// Queue gives the booted devices their place among the runs of the Mac.
type Queue interface {
	// Hold waits for the cores and memory of a booted device, and holds them until release is
	// called.
	Hold(ctx context.Context, place Place) (release func(), err error)
}

// PoolConfig is what a pool needs.
type PoolConfig struct {
	Registry Registry
	// Simulator drives the Apple devices, Emulator the Android ones; nil when the Mac has none.
	Simulator Simulator
	Emulator  Emulator
	Queue     Queue
	Settings  Settings
	// SettingsOf, when set, gives the settings at each lease, in place of Settings: the
	// configuration of the Mac and its measure change while the service runs.
	SettingsOf func() Settings
	// Now is the clock of the leases; time.Now when nil.
	Now func() time.Time
	// Wait bounds how long a lease waits for its place; DefaultWait when zero.
	Wait time.Duration
}

// hold is what a leased device holds in memory: its place in the queue, and among the booted
// devices.
type hold struct {
	release func()
	booted  bool
}

// use names the device an environment holds as a profile.
type use struct{ env, as string }

// claim is a lease being made: the requests for the same device wait for it, and a release of its
// environment cancels it.
type claim struct {
	done   chan struct{}
	cancel context.CancelCauseFunc
}

// errNoRoom is what take finds when the devices of a pool were all taken since room said it had
// one.
var errNoRoom = errors.New("no room in the pool")

// Pool keeps the devices of the Mac. Taking a device and giving one back are each one change of
// the registry under the lock of the pool: two requests never take the same device, nor give one
// back twice.
type Pool struct {
	registry Registry
	drivers  map[string]Driver
	queue    Queue
	settings func() Settings
	now      func() time.Time
	wait     time.Duration

	mu sync.Mutex
	// held is what each leased device holds, by id.
	held   map[string]hold
	booted int
	// changed is closed, and made again, when a place frees: a device of a pool, or a place among
	// the booted ones.
	changed chan struct{}
	// claims are the leases being made, by environment and profile: a second request for the same
	// waits for the first rather than taking a second device.
	claims map[use]*claim
	// inUse counts the runs and requests using each device, their wait for a place included.
	inUse map[use]int
	// refused are names a driver refused as taken by a device the registry does not know.
	refused map[string]bool
	// onWait, when set, is told each time a lease starts waiting for a place.
	onWait func()
}

// NewPool is the pool of the devices of the Mac.
func NewPool(cfg PoolConfig) *Pool {
	drivers := map[string]Driver{}
	if cfg.Simulator != nil {
		drivers[colonyfile.IOS] = cfg.Simulator
	}
	if cfg.Emulator != nil {
		drivers[colonyfile.Android] = cfg.Emulator
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	wait := cfg.Wait
	if wait <= 0 {
		wait = DefaultWait
	}
	settings := cfg.SettingsOf
	if settings == nil {
		settings = func() Settings { return cfg.Settings }
	}
	return &Pool{
		registry: cfg.Registry, drivers: drivers, queue: cfg.Queue, settings: settings, now: now, wait: wait,
		held: map[string]hold{}, changed: make(chan struct{}), claims: map[use]*claim{},
		inUse: map[use]int{}, refused: map[string]bool{},
	}
}

// Driver is the driver of the devices of a platform, or ErrNoPlatform.
func (p *Pool) Driver(platform string) (Driver, error) {
	d, ok := p.drivers[platform]
	if !ok {
		return nil, fmt.Errorf("%w: this Mac runs no %s device: colony doctor --fix installs its tools, which the service finds once started again", ErrNoPlatform, platform)
	}
	return d, nil
}

// List gives the devices of the Mac.
func (p *Pool) List(ctx context.Context) ([]Device, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.registry.Load(ctx)
}

// Leased gives the device an environment holds as name, or ErrNotLeased.
func (p *Pool) Leased(ctx context.Context, envName, name string) (Device, error) {
	devices, err := p.List(ctx)
	if err != nil {
		return Device{}, err
	}
	if i := leasedTo(devices, envName, name); i >= 0 {
		return devices[i], nil
	}
	return Device{}, fmt.Errorf("%w: %s holds no %s; colony device lease %s", ErrNotLeased, envName, name, name)
}

// Holds says whether d is still leased as it was given: to the same environment, as the same
// profile, under the same lease. Anything done to a device after a slow step (the build of its
// app) checks it first: meanwhile the device may have gone back and been leased to another.
func (p *Pool) Holds(ctx context.Context, d Device) error {
	devices, err := p.List(ctx)
	if err != nil {
		return err
	}
	for _, x := range devices {
		if x.ID == d.ID && x.State == StateLeased && x.Env == d.Env && x.As == d.As && x.Lease == d.Lease {
			return nil
		}
	}
	return fmt.Errorf("%w: %s no longer holds %s as %s", ErrNotLeased, d.Env, d.Name, d.As)
}

// Keep marks the lease of d kept, when it is still that lease: the environment asked for it
// (colony device lease), and it lasts until given back or left unused.
func (p *Pool) Keep(ctx context.Context, d Device) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	devices, err := p.registry.Load(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(devices, func(x Device) bool { return x.ID == d.ID && x.Lease == d.Lease && x.State == StateLeased })
	if i < 0 {
		return fmt.Errorf("%w: %s is no longer leased as %s", ErrNotLeased, d.Name, d.As)
	}
	devices[i].Kept, devices[i].Used = true, p.now()
	return p.registry.Save(ctx, devices)
}

// Touch notes that an environment used the device it holds as name.
func (p *Pool) Touch(ctx context.Context, envName, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	devices, err := p.registry.Load(ctx)
	if err != nil {
		return err
	}
	if i := leasedTo(devices, envName, name); i >= 0 {
		devices[i].Used = p.now()
		return p.registry.Save(ctx, devices)
	}
	return nil
}

func leasedTo(devices []Device, envName, name string) int {
	return slices.IndexFunc(devices, func(d Device) bool {
		return d.State == StateLeased && d.Env == envName && d.As == name
	})
}

// Lease gives an environment a device of a profile, as name (its profile in colony.yaml): erased
// and booted, after waiting for a device of its pool, a full pool waiting for one to come back, then
// for its memory in the queue and a place among the booted devices. One it holds already is given
// again, and one being leased to it is waited for: an environment holds one device per profile.
// made says whether this call made the lease. keep marks the lease kept (colony device lease),
// whoever made it. A device failing to boot is removed and another tried, Attempts at most.
func (p *Pool) Lease(ctx context.Context, envName, repo, name string, profile Profile, keep bool) (d Device, made bool, err error) {
	drv, err := p.Driver(profile.Platform)
	if err != nil {
		return Device{}, false, err
	}
	key := use{envName, name}
	for {
		p.mu.Lock()
		devices, err := p.registry.Load(ctx)
		if err != nil {
			p.mu.Unlock()
			return Device{}, false, err
		}
		if i := leasedTo(devices, envName, name); i >= 0 {
			devices[i].Used = p.now()
			devices[i].Kept = devices[i].Kept || keep
			err := p.registry.Save(ctx, devices)
			p.mu.Unlock()
			return devices[i], false, err
		}
		c, busy := p.claims[key]
		if !busy {
			leasing, cancel := context.WithCancelCause(ctx)
			c = &claim{done: make(chan struct{}), cancel: cancel}
			p.claims[key] = c
			p.mu.Unlock()
			d, err := p.lease(leasing, drv, envName, repo, name, profile, keep)
			cancel(nil)
			p.mu.Lock()
			delete(p.claims, key)
			close(c.done)
			p.mu.Unlock()
			return d, err == nil, err
		}
		if p.onWait != nil {
			p.onWait()
		}
		p.mu.Unlock()
		select {
		case <-c.done:
		case <-ctx.Done():
			return Device{}, false, fmt.Errorf("lease %s: %w", name, ctx.Err())
		}
	}
}

// lease makes a lease. Each turn waits for room in the pool holding nothing, then for its places;
// a turn that finds its pool taken meanwhile gives its places back and waits again. A device that
// fails to make or to boot costs an attempt; one whose boot is cancelled goes back to rest.
func (p *Pool) lease(ctx context.Context, drv Driver, envName, repo, name string, profile Profile, keep bool) (Device, error) {
	waiting, cancel := context.WithTimeout(ctx, p.wait)
	defer cancel()
	var last error
	for attempt := 0; attempt < Attempts; {
		if err := p.room(ctx, waiting, profile.Pool(), name); err != nil {
			return Device{}, p.gaveUp(ctx, name, err)
		}
		release, err := p.queue.Hold(waiting, Place{Env: envName, Repo: repo, Name: "device:" + name, CPU: 1, Memory: drv.Memory(profile)})
		if err != nil {
			return Device{}, p.gaveUp(ctx, name, err)
		}
		if err := p.bootPlace(waiting); err != nil {
			release()
			return Device{}, p.gaveUp(ctx, name, err)
		}
		h := hold{release: release, booted: true}
		d, err := p.take(ctx, drv, envName, name, profile, keep)
		if errors.Is(err, errNoRoom) {
			p.giveBack(h)
			continue
		}
		if err != nil {
			p.giveBack(h)
			if ctx.Err() != nil {
				return Device{}, p.gaveUp(ctx, name, err)
			}
			last = err
			attempt++
			continue
		}
		if err := drv.Ready(ctx, d.ID, profile); err != nil {
			p.giveBack(h)
			if ctx.Err() != nil {
				// Cancelled, not broken: the device goes back to rest, in its pool.
				_ = p.rest(ctx, d)
				return Device{}, p.gaveUp(ctx, name, err)
			}
			last = fmt.Errorf("%w: %s did not boot: %w", ErrBroken, d.Name, err)
			p.remove(ctx, drv, d)
			attempt++
			continue
		}
		leased, err := p.ready(ctx, d, h)
		if err != nil {
			p.giveBack(h)
			_ = p.rest(ctx, d)
			return Device{}, err
		}
		return leased, nil
	}
	return Device{}, last
}

// gaveUp says why a lease stopped: given up after the wait of the queue, or ended by its caller or
// by a release of its environment.
func (p *Pool) gaveUp(ctx context.Context, name string, err error) error {
	if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: device %s waited %s for its place: %w", ErrWaitedTooLong, name, p.wait, err)
	}
	if cause := context.Cause(ctx); cause != nil && !errors.Is(err, cause) {
		return fmt.Errorf("device %s: %w: %w", name, cause, err)
	}
	return fmt.Errorf("device %s: %w", name, err)
}

// waitLocked waits, the lock of the pool released meanwhile, until a place frees or ctx ends.
func (p *Pool) waitLocked(ctx context.Context) error {
	changed := p.changed
	if p.onWait != nil {
		p.onWait()
	}
	p.mu.Unlock()
	defer p.mu.Lock()
	select {
	case <-changed:
		return nil
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // the cause, which the caller wraps
	}
}

// signalLocked wakes the leases waiting for a place.
func (p *Pool) signalLocked() {
	close(p.changed)
	p.changed = make(chan struct{})
}

// bootPlace waits for a place among the devices booted at once.
func (p *Pool) bootPlace(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for maxBooted := p.settings().MaxBooted; maxBooted > 0 && p.booted >= maxBooted; maxBooted = p.settings().MaxBooted {
		if err := p.waitLocked(ctx); err != nil {
			return fmt.Errorf("a place among the %d booted devices: %w", maxBooted, err)
		}
	}
	p.booted++
	return nil
}

// giveBack gives back what a lease held, once.
func (p *Pool) giveBack(h hold) {
	if h.release != nil {
		h.release()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if h.booted {
		p.booted--
	}
	p.signalLocked()
}

// room waits until a pool has a free device, or room for one more for a lease of profile.
func (p *Pool) room(ctx, waiting context.Context, pool, profile string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for {
		devices, err := p.registry.Load(ctx)
		if err != nil {
			return err
		}
		count, free := 0, false
		for _, d := range devices {
			if d.Pool == pool {
				count++
				free = free || d.State == StateFree
			}
		}
		if free || count < p.settings().Size(profile) {
			return nil
		}
		if err := p.waitLocked(waiting); err != nil {
			return fmt.Errorf("the %d devices of %s are leased: %w", count, pool, err)
		}
	}
}

// take marks a free device of the pool of a profile taken, or makes one when the pool has room;
// errNoRoom when it has neither.
func (p *Pool) take(ctx context.Context, drv Driver, envName, name string, profile Profile, keep bool) (Device, error) {
	pool := profile.Pool()
	p.mu.Lock()
	devices, err := p.registry.Load(ctx)
	if err != nil {
		p.mu.Unlock()
		return Device{}, err
	}
	now := p.now()
	lease := Device{State: StatePreparing, Env: envName, As: name, Lease: rand.Text(), Kept: keep, Leased: now, Used: now}
	count := 0
	for i, d := range devices {
		if d.Pool != pool {
			continue
		}
		count++
		if d.State == StateFree {
			lease.ID, lease.Name, lease.Platform, lease.Pool = d.ID, d.Name, d.Platform, d.Pool
			devices[i] = lease
			err := p.registry.Save(ctx, devices)
			p.mu.Unlock()
			return lease, err
		}
	}
	if count >= p.settings().Size(name) {
		p.mu.Unlock()
		return Device{}, errNoRoom
	}
	lease.Name, lease.Platform, lease.Pool, lease.State = p.newNameLocked(devices, pool), profile.Platform, pool, StateCreating
	err = p.registry.Save(ctx, append(devices, lease))
	p.mu.Unlock()
	if err != nil {
		return Device{}, err
	}
	return p.create(ctx, drv, lease, profile)
}

// newNameLocked is the name of a new device of a pool: its first number no device of the registry
// has, nor a device a driver said exists.
func (p *Pool) newNameLocked(devices []Device, pool string) string {
	base := "colony-" + pool + "-"
	for n := 1; ; n++ {
		name := base + strconv.Itoa(n)
		if !p.refused[name] && !slices.ContainsFunc(devices, func(d Device) bool { return d.Name == name }) {
			return name
		}
	}
}

// create has the driver make the device whose name take reserved.
func (p *Pool) create(ctx context.Context, drv Driver, d Device, profile Profile) (Device, error) {
	id, err := drv.Create(ctx, profile, d.Name)
	p.mu.Lock()
	defer p.mu.Unlock()
	devices, lerr := p.registry.Load(ctx)
	if lerr != nil {
		return Device{}, lerr
	}
	i := slices.IndexFunc(devices, func(x Device) bool { return x.Name == d.Name && x.State == StateCreating })
	if err != nil {
		if errors.Is(err, ErrNameTaken) {
			p.refused[d.Name] = true
		}
		if i >= 0 {
			devices = slices.Delete(devices, i, i+1)
		}
		p.signalLocked()
		if serr := p.registry.Save(ctx, devices); serr != nil {
			return Device{}, serr
		}
		return Device{}, fmt.Errorf("make %s: %w", d.Name, err)
	}
	d.ID, d.State = id, StatePreparing
	if i >= 0 {
		devices[i] = d
	} else {
		devices = append(devices, d)
	}
	return d, p.registry.Save(ctx, devices)
}

// ready marks a device booted for its lease leased, holding h.
func (p *Pool) ready(ctx context.Context, d Device, h hold) (Device, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	devices, err := p.registry.Load(ctx)
	if err != nil {
		return Device{}, err
	}
	i := slices.IndexFunc(devices, func(x Device) bool {
		return x.ID == d.ID && x.Lease == d.Lease && x.State == StatePreparing
	})
	if i < 0 {
		return Device{}, fmt.Errorf("%w: %s left its lease while it booted", ErrBroken, d.Name)
	}
	devices[i].State = StateLeased
	if err := p.registry.Save(ctx, devices); err != nil {
		return Device{}, err
	}
	p.held[d.ID] = h
	return devices[i], nil
}

// remove deletes a device that failed, then takes it out of the registry: its name is free once the
// device is gone. Without its driver, it is only taken out.
func (p *Pool) remove(ctx context.Context, drv Driver, d Device) {
	var deleted error
	if drv != nil {
		deleted = drv.Delete(context.WithoutCancel(ctx), d.ID)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if deleted != nil {
		p.refused[d.Name] = true
	}
	if devices, err := p.registry.Load(ctx); err == nil {
		_ = p.registry.Save(ctx, slices.DeleteFunc(devices, func(x Device) bool { return x.ID == d.ID }))
	}
	p.signalLocked()
}

// Release gives back the device an environment holds as name, every one it holds when name is
// empty: erased and shut down, back in its pool. A lease still being made for it is cancelled and
// waited for, its device put back to rest. It gives the names released.
func (p *Pool) Release(ctx context.Context, envName, name string) ([]string, error) {
	matches := func(k use) bool { return k.env == envName && (name == "" || k.as == name) }
	p.mu.Lock()
	var making []*claim
	var names []string
	for k, c := range p.claims {
		if matches(k) {
			c.cancel(ErrReleased)
			making = append(making, c)
			names = append(names, k.as)
		}
	}
	p.mu.Unlock()
	for _, c := range making {
		select {
		case <-c.done:
		case <-ctx.Done():
			return nil, fmt.Errorf("release the devices of %s: %w", envName, ctx.Err())
		}
	}
	going, err := p.detach(ctx, func(d Device) bool { return matches(use{d.Env, d.As}) })
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, d := range going {
		if err := p.rest(ctx, d); err != nil {
			errs = append(errs, err)
		}
		names = append(names, d.As)
	}
	slices.Sort(names)
	return slices.Compact(names), errors.Join(errs...)
}

// Return gives back the device of a lease, by its id, when it is still that lease.
func (p *Pool) Return(ctx context.Context, d Device) error {
	going, err := p.detach(ctx, func(x Device) bool { return x.ID == d.ID && x.Lease == d.Lease })
	if err != nil {
		return err
	}
	if len(going) == 0 {
		return fmt.Errorf("%w: %s is no longer leased as %s", ErrNotLeased, d.Name, d.As)
	}
	return p.rest(ctx, going[0])
}

// ReturnUnused gives back the device of a lease made for runs alone once nothing holds it: no run
// nor request uses it, and its environment did not keep it. It says whether it gave it back.
func (p *Pool) ReturnUnused(ctx context.Context, d Device) (bool, error) {
	going, err := p.detach(ctx, func(x Device) bool {
		return x.ID == d.ID && x.Lease == d.Lease && !x.Kept && p.inUse[use{x.Env, x.As}] == 0
	})
	if err != nil || len(going) == 0 {
		return false, err
	}
	return true, p.rest(ctx, going[0])
}

// detach marks the leased devices that match as going back to rest, in one change of the
// registry: whoever detached a device alone rests it and gives back what it held. match runs under
// the lock of the pool.
func (p *Pool) detach(ctx context.Context, match func(Device) bool) ([]Device, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	devices, err := p.registry.Load(ctx)
	if err != nil {
		return nil, err
	}
	var going []Device
	for i, d := range devices {
		if d.State == StateLeased && match(d) {
			devices[i].State = StateReleasing
			going = append(going, devices[i])
		}
	}
	if len(going) == 0 {
		return nil, nil
	}
	return going, p.registry.Save(ctx, devices)
}

// rest erases and shuts down a device going back, then frees it in its pool; one that cannot rest
// is deleted and taken out of the registry. What its lease held is given back either way.
func (p *Pool) rest(ctx context.Context, d Device) error {
	ctx = context.WithoutCancel(ctx)
	drv, err := p.Driver(d.Platform)
	if err == nil {
		err = drv.Rest(ctx, d.ID)
	}
	if err != nil {
		p.remove(ctx, drv, d)
	} else {
		err = p.free(ctx, d)
	}
	p.mu.Lock()
	h, held := p.held[d.ID]
	delete(p.held, d.ID)
	p.mu.Unlock()
	if held {
		p.giveBack(h)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", d.Name, err)
	}
	return nil
}

// free marks a device at rest free in its pool.
func (p *Pool) free(ctx context.Context, d Device) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	devices, err := p.registry.Load(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(devices, func(x Device) bool { return x.ID == d.ID })
	if i < 0 {
		return nil
	}
	devices[i] = Device{ID: d.ID, Name: d.Name, Platform: d.Platform, Pool: d.Pool, State: StateFree}
	p.signalLocked()
	return p.registry.Save(ctx, devices)
}

// Use notes that a run uses the device an environment holds as name, from now until done is
// called: a run waiting its turn for long (an e2e behind the queue), or the build of the app of a
// lease, never finds its device given back as unused.
func (p *Pool) Use(envName, name string) (done func()) {
	key := use{envName, name}
	p.mu.Lock()
	p.inUse[key]++
	p.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			p.inUse[key]--
			if p.inUse[key] <= 0 {
				delete(p.inUse, key)
			}
			p.mu.Unlock()
			_ = p.Touch(context.Background(), envName, name)
		})
	}
}

// ReturnIdle gives back the devices unused for idle, and gives which (env/profile); never one a run
// uses.
func (p *Pool) ReturnIdle(ctx context.Context, idle time.Duration) []string {
	now := p.now()
	going, err := p.detach(ctx, func(d Device) bool {
		return now.Sub(d.Used) > idle && p.inUse[use{d.Env, d.As}] == 0
	})
	if err != nil {
		return nil
	}
	back := make([]string, 0, len(going))
	for _, d := range going {
		_ = p.rest(ctx, d)
		back = append(back, d.Env+"/"+d.As)
	}
	return back
}

// Reconcile puts the registry in order with what runs once the service starts: what the service
// before held in memory (the places in the queue, among the booted devices) went with it, so every
// device it had not put at rest is put at rest and freed, and what a device being made left is
// removed, made or half made. It gives the names of the devices it put at rest.
func (p *Pool) Reconcile(ctx context.Context) ([]string, error) {
	p.mu.Lock()
	devices, err := p.registry.Load(ctx)
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	var going, making []Device
	kept := devices[:0]
	for _, d := range devices {
		switch d.State {
		case StateFree:
			kept = append(kept, d)
		case StateCreating:
			making = append(making, d)
		default:
			d.State = StateReleasing
			kept = append(kept, d)
			going = append(going, d)
		}
	}
	p.held = map[string]hold{}
	p.booted = 0
	err = p.registry.Save(ctx, kept)
	p.signalLocked()
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, d := range making {
		if err := p.forget(ctx, d); err != nil {
			errs = append(errs, err)
		}
	}
	names := make([]string, 0, len(going))
	for _, d := range going {
		if err := p.rest(ctx, d); err != nil {
			errs = append(errs, err)
		}
		names = append(names, d.Name)
	}
	return names, errors.Join(errs...)
}

// forget removes what a device being made left; a name whose leftovers stay is never given again.
func (p *Pool) forget(ctx context.Context, d Device) error {
	drv, err := p.Driver(d.Platform)
	if err == nil {
		err = drv.Forget(context.WithoutCancel(ctx), d.Name)
	}
	if err != nil {
		p.mu.Lock()
		p.refused[d.Name] = true
		p.mu.Unlock()
		return fmt.Errorf("%s: %w", d.Name, err)
	}
	return nil
}
