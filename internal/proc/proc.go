// Package proc runs the processes of the environments (their servers and workers), as Colony alone
// may: started in the worktree of their environment with its variables, ready by their probe, held
// in the queue of the Mac while they run, started again when they exit unasked a few times at most,
// and stopped with their group and everything they started when asked, when their environment is
// idle, or before it is removed.
package proc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/confinement"
	"github.com/hubloo/colony/internal/queue"
	"github.com/hubloo/colony/internal/run"
)

// Errors of the processes.
var (
	ErrUnknownProcess = errors.New("UNKNOWN_PROCESS")
	ErrNeverStarts    = errors.New("PROCESS_NEVER_STARTS")
	ErrNotReady       = errors.New("PROCESS_NOT_READY")
	ErrCrashed        = errors.New("PROCESS_CRASHED")
	ErrStopped        = errors.New("PROCESS_STOPPED")
)

// Rules of the processes.
const (
	// ReadyWithin bounds the wait for the probe of a process.
	ReadyWithin = 2 * time.Minute
	// MaxRestarts is how many times a process exiting unasked is started again within RestartsSpan.
	MaxRestarts  = 3
	RestartsSpan = 5 * time.Minute
	// IdleAfter is how long the processes of an environment run with no command of Colony in it.
	IdleAfter = 30 * time.Minute
	// cpuWhileRunning is what a long-running process counts in the budget: it waits more than it
	// works.
	cpuWhileRunning = 0.5
	stopGrace       = 5 * time.Second
	// probeInterval is how often a probe is tried again, unless the Supervisor says otherwise.
	probeInterval = 500 * time.Millisecond
	// tailBytes bounds what the end of a log is read from.
	tailBytes = 256 << 10
)

// States of a process.
const (
	Starting = "starting"
	Ready    = "ready"
	Stopped  = "stopped"
	Crashed  = "crashed"
)

// Status is what colony ps says of a process.
type Status struct {
	Name     string    `json:"name"`
	State    string    `json:"state"`
	Port     int       `json:"port,omitempty"`
	Since    time.Time `json:"since"`
	Restarts int       `json:"restarts"`
	Reason   string    `json:"reason,omitempty"`
	Log      string    `json:"log"`
}

// Supervisor runs the processes of the environments of a Mac.
type Supervisor struct {
	// Runner prepares the line of a process as it prepares that of a command, runs the commands of
	// cleanup.on_stop, and tells whether an environment runs a command.
	Runner *run.Runner
	Queue  *queue.Queue
	// Confinement wraps every process, as it wraps every command.
	Confinement confinement.Confinement
	// Strays finds what a process left out of its group.
	Strays run.Strays
	// Environments finds the environments of the processes and their dependencies.
	Environments Environments
	// HTTP probes the readiness of a process on its port; nil is a client with a short timeout.
	HTTP *http.Client
	// Interval is how often a probe is tried again; half a second when zero.
	Interval time.Duration
	// ReadyWithin bounds the wait for a probe; the package's when zero.
	ReadyWithin time.Duration
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	Log zerolog.Logger

	mu    sync.Mutex
	procs map[string]*process
	// touched is when each environment last asked Colony something.
	touched map[string]time.Time
	// closed refuses every new process once the service stops.
	closed bool
	// releasing counts the releases going on of each environment, which refuse it new processes.
	releasing map[string]int
	// fresh holds, for each environment, the turn of the run whose processes run on a database of
	// its own (StartFresh), closed once it put them back.
	fresh map[string]chan struct{}
}

// process is a process of an environment, from its start to its end: one run after another while
// it is started again.
type process struct {
	mu     sync.Mutex
	status Status
	lease  *queue.Lease
	// current is the run going on, the last one once it ended.
	current *running
	// markers are the marks of every run of it: what any of them left is found again when the
	// process ends.
	markers []string
	crashes []time.Time
	// ending is the state the process ends in once its run exits, set when it is asked to stop or
	// declared crashed; empty while it is to be started again when it exits. cause says why.
	ending string
	cause  error
	// abandon gives up its start, while it prepares its line or waits for its place in the queue.
	abandon context.CancelFunc
	// changed is closed, and made again, each time the process gets ready, starts again or ends.
	changed chan struct{}
	// ended is closed once the process is stopped or crashed for good.
	ended chan struct{}
}

// notify wakes up whoever waits for the process to change; p.mu is held.
func (p *process) notify() {
	close(p.changed)
	p.changed = make(chan struct{})
}

// running is a run of a process: its line, the log it writes to, where that log was when it
// started, and until when its probe waits.
type running struct {
	line     *run.Process
	log      *os.File
	from     int64
	deadline time.Time
	marker   string
	once     sync.Once
	stopOnce sync.Once
}

// end kills what the run left, in its group and out of it by its mark, reads its output to its end
// and closes its log.
func (r *running) end() {
	r.once.Do(func() {
		r.line.End()
		_ = r.log.Close()
	})
}

// stop asks the group of the run to stop (SIGTERM) and gives it its grace, every process of the
// group, which may still be saving its work once the program of the line exited; it kills what is
// left once the grace passed, then ends the run. Another stop waits for the first.
func (r *running) stop() {
	r.stopOnce.Do(func() {
		r.line.Stop(stopGrace)
		r.end()
	})
}

// exited says whether the program of the run exited.
func (r *running) exited() bool {
	select {
	case <-r.line.Exited():
		return true
	default:
		return false
	}
}

// marking gives a run its mark and keeps it.
type marking struct {
	run.Strays

	marker string
}

func (m *marking) Marker() string {
	m.marker = m.Strays.Marker()
	return m.marker
}

func key(env, name string) string { return env + "\x00" + name }

func (s *Supervisor) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// Start starts a process of an environment and waits until it is ready, or fails saying why; a
// process already starting or ready is left as it is, and waited for.
func (s *Supervisor) Start(ctx context.Context, env run.Environment, f *colonyfile.File, name string) error {
	return s.StartAs(ctx, env, f, name, name)
}

// StartAs starts the process name of f as Start does, known in the environment as as: a process of
// a dependency runs as <repo>/<name>, apart from those of the environment's own. The start goes on
// when ctx ends, which ends the wait alone; one asked while the process stops waits for it to
// stop, then starts it again.
func (s *Supervisor) StartAs(ctx context.Context, env run.Environment, f *colonyfile.File, name, as string) error {
	p, err := s.start(ctx, env, f, name, as)
	if err != nil {
		return err
	}
	return p.wait(ctx, as)
}

// start starts the process name of f, known as as, unless it is starting or ready already, and
// returns it without waiting for it to be ready; one asked while the process stops waits for it to
// stop, until ctx ends, then starts it again.
func (s *Supervisor) start(ctx context.Context, env run.Environment, f *colonyfile.File, name, as string) (*process, error) {
	declared, ok := f.AllProcesses()[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s; this repository has %s", ErrUnknownProcess, name, strings.Join(names(f), ", "))
	}
	if declared.Start == "never" {
		return nil, fmt.Errorf("%w: %s is start: never in %s", ErrNeverStarts, name, colonyfile.FileName)
	}
	s.Touch(env.Name)
	for {
		p, created, err := s.process(env.Name, as)
		if err != nil {
			return nil, err
		}
		if created {
			go s.begin(context.WithoutCancel(ctx), p, env, f, as, declared)
		} else if p.stopping() {
			select {
			case <-p.ended:
				continue
			case <-ctx.Done():
				return nil, fmt.Errorf("start %s: %w", as, ctx.Err())
			}
		}
		return p, nil
	}
}

// process is the process as of an environment: the one going on, or a new one, created.
func (s *Supervisor) process(env, as string) (p *process, created bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
		return nil, false, fmt.Errorf("%w: the service stops", ErrStopped)
	case s.releasing[env] > 0:
		return nil, false, fmt.Errorf("%w: %s goes", ErrStopped, env)
	}
	if s.procs == nil {
		s.procs = map[string]*process{}
	}
	if p, ok := s.procs[key(env, as)]; ok && !p.done() {
		return p, false, nil
	}
	p = &process{
		status:  Status{Name: as, State: Starting, Since: s.now()},
		changed: make(chan struct{}), ended: make(chan struct{}),
	}
	s.procs[key(env, as)] = p
	return p, true, nil
}

// wait waits until the process is ready, or ended saying why, or ctx ends.
func (p *process) wait(ctx context.Context, name string) error {
	for {
		p.mu.Lock()
		state, ending, cause, changed := p.status.State, p.ending, p.cause, p.changed
		p.mu.Unlock()
		switch {
		case state == Ready && ending == "":
			return nil
		case state == Stopped || state == Crashed:
			return cause
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return fmt.Errorf("start %s: %w", name, ctx.Err())
		}
	}
}

func names(f *colonyfile.File) []string {
	all := []string{}
	for name := range f.AllProcesses() {
		all = append(all, name)
	}
	slices.Sort(all)
	return all
}

func (p *process) done() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status.State == Stopped || p.status.State == Crashed
}

// stopping says whether the process is to end once its run exits.
func (p *process) stopping() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ending != ""
}

// finish ends the process in state, saying why, and gives its place back.
func (p *process) finish(state string, cause error, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status.State, p.status.Reason, p.status.Since = state, cause.Error(), at
	p.cause = cause
	if p.lease != nil {
		p.lease.Release()
		p.lease = nil
	}
	p.notify()
	close(p.ended)
}

// begin launches a new process, and ends it, saying why, when it cannot be started.
func (s *Supervisor) begin(ctx context.Context, p *process, env run.Environment, f *colonyfile.File, name string, declared colonyfile.Process) {
	err := s.launch(ctx, p, env, f, name, declared)
	if err == nil {
		return
	}
	s.killMarked(p)
	state, cause := Crashed, err
	p.mu.Lock()
	if p.ending != "" {
		// Stopped while it started: what it ends in is what it was asked.
		state, cause = p.ending, p.cause
	}
	p.mu.Unlock()
	p.finish(state, cause, s.now())
}

// launch prepares the line of the process, takes its place in the queue and starts it, then
// watches it. A stop asked meanwhile gives up its start.
func (s *Supervisor) launch(ctx context.Context, p *process, env run.Environment, f *colonyfile.File, name string, declared colonyfile.Process) (err error) {
	starting, abandon := context.WithCancel(ctx)
	defer abandon()
	p.mu.Lock()
	p.abandon = abandon
	stopped := p.ending != ""
	p.mu.Unlock()
	if stopped {
		return ErrStopped
	}
	// Its log is named after it: a process of a dependency, <repo>/<name>, logs as <repo>-<name>.
	prepared, err := s.Runner.Prepare(starting, env, f, strings.ReplaceAll(name, "/", "-"), colonyfile.Command{Run: declared.Run, CPU: declared.CPU, Memory: declared.Memory})
	if err != nil {
		return err //nolint:wrapcheck // names the process already
	}
	defer func() {
		if err != nil {
			prepared.Release()
		}
	}()
	lease, err := s.Queue.Acquire(starting, queue.Run{
		Env: env.Name, Repo: prepared.Repo, Name: "process:" + name,
		CPU: min(declared.CPU, cpuWhileRunning), Memory: declared.Memory, Concurrency: declared.Concurrency,
		Priority: queue.Normal, Lasting: true,
	})
	port := env.Ports[declared.Port]
	p.mu.Lock()
	p.abandon = nil
	if err == nil {
		p.lease = lease
		p.status.Port, p.status.Log = port, prepared.Log
	}
	stopped = p.ending != ""
	p.mu.Unlock()
	if stopped {
		return ErrStopped
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	argv, err := s.Confinement.Wrap(ctx, confinement.Scope{Env: env.Name, Repo: env.Repo, Worktree: prepared.Dir, Trusted: env.Trusted},
		[]string{"/bin/bash", "-c", prepared.Line})
	if err != nil {
		return fmt.Errorf("confine %s: %w", name, err)
	}
	r, err := s.spawn(p, argv, prepared)
	if err != nil {
		return err
	}
	go s.probe(p, r, declared, port)
	go s.watch(p, r, argv, prepared, declared, port)
	return nil
}

// spawn starts a run of a process in its own group, marked, its output appended to its log. A run
// starting while the process is asked to stop is stopped at once.
func (s *Supervisor) spawn(p *process, argv []string, prepared run.Prepared) (*running, error) {
	log, err := os.OpenFile(prepared.Log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // the log of the process
	if err != nil {
		return nil, fmt.Errorf("log: %w", err)
	}
	// Measured before it starts: what it writes at once (its line saying it is ready) is its own.
	var from int64
	if info, err := log.Stat(); err == nil {
		from = info.Size()
	}
	deadline := s.now().Add(s.readyWithin())
	mark := &marking{Strays: s.Strays}
	line, err := run.Start(argv, prepared.Dir, prepared.Environ, log, mark)
	if err != nil {
		_ = log.Close()
		return nil, err //nolint:wrapcheck // says what failed to start
	}
	r := &running{line: line, log: log, from: from, deadline: deadline, marker: mark.marker}
	p.mu.Lock()
	p.current = r
	p.markers = append(p.markers, mark.marker)
	ending := p.ending
	p.mu.Unlock()
	if ending != "" {
		r.stop()
	}
	return r, nil
}

// probe marks the process ready once the probe of its run answers, while that run goes on, or
// declares it crashed once its time to be ready passed, and stops it.
func (s *Supervisor) probe(p *process, r *running, declared colonyfile.Process, port int) {
	interval := s.Interval
	if interval <= 0 {
		interval = probeInterval
	}
	p.mu.Lock()
	logPath := p.status.Log
	p.mu.Unlock()
	for {
		p.mu.Lock()
		live := p.current == r && p.ending == "" && p.status.State == Starting
		p.mu.Unlock()
		if !live {
			return
		}
		if s.answers(declared, port, logPath, r.from) {
			p.mu.Lock()
			// A run that exited is ready no longer: the process starts again with a run of its own.
			if p.current == r && p.ending == "" && p.status.State == Starting && !r.exited() {
				p.status.State, p.status.Since = Ready, s.now()
				p.notify()
			}
			p.mu.Unlock()
			return
		}
		if !s.now().Before(r.deadline) {
			break
		}
		timer := time.NewTimer(interval)
		select {
		case <-r.line.Exited():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	p.mu.Lock()
	if p.current != r || p.ending != "" {
		p.mu.Unlock()
		return
	}
	p.ending = Crashed
	p.cause = fmt.Errorf("%w: not ready within %s; the end of its log:\n%s", ErrNotReady, s.readyWithin(), tail(logPath, 20))
	p.mu.Unlock()
	r.stop()
}

func (s *Supervisor) readyWithin() time.Duration {
	if s.ReadyWithin > 0 {
		return s.ReadyWithin
	}
	return ReadyWithin
}

// answers says whether the probe of a process answers: its HTTP path on its port, or its line in
// what its run wrote to its log (from on); a process without a probe is ready once started.
func (s *Supervisor) answers(declared colonyfile.Process, port int, logPath string, from int64) bool {
	switch {
	case declared.Ready == "":
		return true
	case strings.HasPrefix(declared.Ready, "/"):
		client := s.HTTP
		if client == nil {
			client = &http.Client{Timeout: 2 * time.Second}
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+declared.Ready, nil)
		if err != nil {
			return false
		}
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode >= 200 && resp.StatusCode < 400
	default:
		line := strings.TrimSuffix(strings.TrimPrefix(declared.Ready, `log "`), `"`)
		return logged(logPath, from, line)
	}
}

// logged says whether line is in what the log at path holds from the offset from on.
func logged(path string, from int64, line string) bool {
	f, err := os.Open(path) //nolint:gosec // the log of a process
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return false
	}
	data, err := io.ReadAll(f)
	return err == nil && strings.Contains(string(data), line)
}

// watch follows the runs of a process. Once a run ends, what it started goes with it, its group and
// what it marked; then the process is started again when it exited unasked, MaxRestarts times in
// RestartsSpan at most, or it ends: stopped as asked, or crashed, saying why, with what every run
// of it marked, and what was made for its line goes.
func (s *Supervisor) watch(p *process, r *running, argv []string, prepared run.Prepared, declared colonyfile.Process, port int) {
	defer prepared.Release()
	for {
		<-r.line.Exited()
		p.mu.Lock()
		stopping := p.ending != ""
		p.mu.Unlock()
		if stopping {
			// Asked to stop: its group has the grace of the stop, its program gone or not.
			r.stop()
		} else {
			r.end()
			s.dropQuiet(p, r.marker)
		}
		now := s.now()
		p.mu.Lock()
		if p.ending == "" {
			p.crashes = slices.DeleteFunc(p.crashes, func(t time.Time) bool { return now.Sub(t) > RestartsSpan })
			p.crashes = append(p.crashes, now)
			if len(p.crashes) > MaxRestarts {
				p.ending = Crashed
				p.cause = fmt.Errorf("%w: exited %d times in %s, the last %s, left stopped; the end of its log:\n%s",
					ErrCrashed, len(p.crashes), RestartsSpan, exit(r.line), tail(prepared.Log, 20))
			}
		}
		ending, cause := p.ending, p.cause
		if ending == "" {
			p.status.Restarts++
			p.status.State, p.status.Since = Starting, now
			p.notify()
		}
		p.mu.Unlock()
		if ending != "" {
			s.killMarked(p)
			p.finish(ending, cause, now)
			return
		}
		next, err := s.spawn(p, argv, prepared)
		if err != nil {
			s.killMarked(p)
			p.finish(Crashed, fmt.Errorf("start again: %w", err), s.now())
			return
		}
		r = next
		go s.probe(p, r, declared, port)
	}
}

// exit says how the program of a run ended.
func exit(line *run.Process) string {
	code, err := line.ExitCode()
	switch {
	case err != nil:
		return err.Error()
	case code < 0:
		return "killed by a signal"
	default:
		return "with exit code " + strconv.Itoa(code)
	}
}

// dropQuiet forgets the mark of a run that ended when nothing carries it any longer: a mark is only
// inherited, so none can carry it again.
func (s *Supervisor) dropQuiet(p *process, marker string) {
	if s.Strays.Kill(marker) > 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.markers = slices.DeleteFunc(p.markers, func(m string) bool { return m == marker })
}

// killMarked kills what every run of a process marked.
func (s *Supervisor) killMarked(p *process) {
	p.mu.Lock()
	markers := slices.Clone(p.markers)
	p.mu.Unlock()
	for _, marker := range markers {
		s.Strays.Kill(marker)
	}
}

// stopWait bounds the wait of a stop for a process to be noted stopped, past its grace.
const stopWait = 3 * stopGrace

// Stop stops a process of an environment, or all of them when name is empty, and returns the names
// of those it stopped, once they are: one still waiting for its place in the queue gives up its
// wait and never starts, one another stop already stops is waited for, and one that crashed
// meanwhile is not named.
func (s *Supervisor) Stop(env, name string) []string {
	return s.halt(s.ask(s.of(env, name)))
}

// ask asks the processes still starting or ready to stop, and returns them.
func (s *Supervisor) ask(procs []*process) []*process {
	var live []*process
	for _, p := range procs {
		p.mu.Lock()
		if p.status.State == Starting || p.status.State == Ready {
			if p.ending == "" {
				p.ending, p.cause = Stopped, fmt.Errorf("%w: %s was stopped", ErrStopped, p.status.Name)
				if p.abandon != nil {
					p.abandon()
				}
			}
			live = append(live, p)
		}
		p.mu.Unlock()
	}
	return live
}

// halt stops the processes asked to stop, and returns the names of those noted stopped once they
// are.
func (s *Supervisor) halt(procs []*process) []string {
	var (
		mu      sync.Mutex
		stopped []string
		wg      sync.WaitGroup
	)
	for _, p := range procs {
		p.mu.Lock()
		current := p.current
		p.mu.Unlock()
		wg.Go(func() {
			if current != nil {
				current.stop()
			}
			// Until it is noted stopped, a start would take it for the one running.
			select {
			case <-p.ended:
			case <-time.After(stopWait):
			}
			p.mu.Lock()
			state, name := p.status.State, p.status.Name
			p.mu.Unlock()
			if state == Stopped {
				mu.Lock()
				stopped = append(stopped, name)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	slices.Sort(stopped)
	return stopped
}

// StopAll stops every process of every environment, as the service stops, and returns them as
// <env>/<process>; no process starts after it.
func (s *Supervisor) StopAll() []string {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	var (
		mu      sync.Mutex
		stopped []string
		wg      sync.WaitGroup
	)
	for _, env := range s.environments() {
		wg.Go(func() {
			for _, name := range s.Stop(env, "") {
				mu.Lock()
				stopped = append(stopped, env+"/"+name)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	slices.Sort(stopped)
	return stopped
}

// Release stops every process of an environment that goes, those of its dependencies with them,
// and returns once they are stopped. No process of it starts until end is called, once the
// environment is removed or kept: end forgets its processes and what it asked.
func (s *Supervisor) Release(env string) (end func()) {
	s.mu.Lock()
	if s.releasing == nil {
		s.releasing = map[string]int{}
	}
	s.releasing[env]++
	s.mu.Unlock()
	s.Stop(env, "")
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.releasing[env]--; s.releasing[env] == 0 {
				delete(s.releasing, env)
			}
			for k, p := range s.procs {
				if e, _, _ := strings.Cut(k, "\x00"); e == env && p.done() {
					delete(s.procs, k)
				}
			}
			delete(s.touched, env)
		})
	}
}

// environments are the environments a process was started in, by name.
func (s *Supervisor) environments() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var envs []string
	for k := range s.procs {
		env, _, _ := strings.Cut(k, "\x00")
		if !slices.Contains(envs, env) {
			envs = append(envs, env)
		}
	}
	slices.Sort(envs)
	return envs
}

func (s *Supervisor) of(env, name string) []*process {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ofLocked(env, name)
}

// ofLocked is of, s.mu held.
func (s *Supervisor) ofLocked(env, name string) []*process {
	var found []*process
	for k, p := range s.procs {
		e, n, _ := strings.Cut(k, "\x00")
		if e == env && (name == "" || n == name) {
			found = append(found, p)
		}
	}
	return found
}

// Ps lists the processes an environment started, by name.
func (s *Supervisor) Ps(env string) []Status {
	all := []Status{}
	for _, p := range s.of(env, "") {
		p.mu.Lock()
		all = append(all, p.status)
		p.mu.Unlock()
	}
	slices.SortFunc(all, func(a, b Status) int { return strings.Compare(a.Name, b.Name) })
	return all
}

// running says whether an environment has a process starting or ready.
func (s *Supervisor) running(env string) bool {
	for _, st := range s.Ps(env) {
		if st.State == Starting || st.State == Ready {
			return true
		}
	}
	return false
}

// Tail returns the last lines of the log of a process of an environment.
func (s *Supervisor) Tail(env, name string, lines int) (string, error) {
	found := s.of(env, name)
	if name == "" || len(found) == 0 {
		return "", fmt.Errorf("%w: %s was not started in this environment", ErrUnknownProcess, name)
	}
	found[0].mu.Lock()
	path := found[0].status.Log
	found[0].mu.Unlock()
	return tail(path, lines), nil
}

// tail is the last lines of a log, read from its end.
func tail(path string, lines int) string {
	f, err := os.Open(path) //nolint:gosec // the log of a process
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	from := max(0, info.Size()-tailBytes)
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return ""
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	all := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if from > 0 && len(all) > 1 {
		// The first line read is cut.
		all = all[1:]
	}
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n")
}
