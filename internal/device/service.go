package device

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/pkg/kit/cli"
)

// ErrNoProcesses is returned when an app opens on its metro and the service runs no processes.
var ErrNoProcesses = errors.New("NO_PROCESSES")

// Folders of the worktree Colony writes in, which git ignores (.colony/).
const (
	// ShotsDir is where colony device shot writes.
	ShotsDir = ".colony/shots"
	// FailuresDir is where a run on a device that failed keeps what the device showed and logged,
	// by profile.
	FailuresDir = ".colony/e2e"
)

// Actions of colony device.
const (
	ActionList      = "ls"
	ActionLease     = "lease"
	ActionRelease   = "release"
	ActionOpen      = "open"
	ActionReinstall = "reinstall"
	ActionShot      = "shot"
	ActionLogs      = "logs"
	ActionLocation  = "location"
	ActionUI        = "ui"
	ActionTap       = "tap"
	ActionType      = "type"
	ActionSwipe     = "swipe"
	ActionPress     = "press"
)

// Environment is what the devices know of the environment of a request.
type Environment struct {
	Name string
	// Repo is its repository (owner/name), Worktree the folder of its worktree.
	Repo     string
	Worktree string
	Ports    map[string]int
	// Mocks is the port of the mocks of the Mac when its repository has some, 0 otherwise.
	Mocks int
	// Exclude is the info/exclude file of the clone of its repository, where git is told to ignore
	// what Colony writes in the worktrees (.colony/).
	Exclude string
}

// Request asks for an action on a device of the environment of a folder.
type Request struct {
	Dir    string `json:"dir"`
	Action string `json:"action"`
	// Name is the profile of the device in colony.yaml; empty for the default one, or every one.
	Name string   `json:"name"`
	Args []string `json:"args"`
	// Wait is how long a lease or a new install is followed before the request answers that it
	// goes on; the default of the service when zero.
	Wait time.Duration `json:"-"`
}

// Apps builds the app of an environment.
type Apps interface {
	// Build installs the environment as before any command, then builds the target of the app of a
	// platform (app-ios, app-android), or clones the one base/ built for its key, into the
	// worktree; out tells its progress.
	Build(ctx context.Context, env Environment, f *colonyfile.File, target string, out io.Writer) error
}

// Processes starts what an app reaches once it opens.
type Processes interface {
	// StartForApp starts the processes of the dependencies of an environment, then its metro, and
	// returns once each is ready.
	StartForApp(ctx context.Context, env Environment, f *colonyfile.File) error
}

// Leaser gives the run of a command the device of its profile.
type Leaser interface {
	// LeaseForRun gives a run a device of a profile, the app installed and opened: the variables
	// naming it (COLONY_DEVICE…), and what ends the run, told whether it failed, writing to out what
	// it keeps of a failure.
	LeaseForRun(ctx context.Context, env Environment, f *colonyfile.File, out io.Writer, profile string) (environ []string, end func(failed bool, out io.Writer), err error)
}

// Devices are the devices of the Mac as the environments use them.
type Devices interface {
	Leaser
	// Do runs an action of colony device for an environment and gives what it says; out tells its
	// progress.
	Do(ctx context.Context, env Environment, f *colonyfile.File, req Request, out io.Writer) (string, error)
	// Release gives back every device an environment holds, before it is removed.
	Release(ctx context.Context, envName string) error
	// Reconcile puts the devices in order with what runs, as the service starts.
	Reconcile(ctx context.Context) error
	// Watch gives back the devices unused for IdleLease, every interval, until ctx ends.
	Watch(ctx context.Context, every time.Duration)
	// Close stops the leases in progress, as the service stops, and waits for them until ctx ends.
	Close(ctx context.Context) error
}

// ServiceConfig is what the devices of the service need.
type ServiceConfig struct {
	Pool      *Pool
	Apps      Apps
	Processes Processes
	// Private is a folder of the root no command reaches: the screenshots are taken there, then
	// written in the worktree.
	Private string
	Log     zerolog.Logger
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// Follow is how long a request follows a lease before it answers that the lease goes on;
	// DefaultFollow when zero.
	Follow time.Duration
}

type service struct {
	pool      *Pool
	apps      Apps
	processes Processes
	private   string
	log       zerolog.Logger
	now       func() time.Time
	follow    time.Duration

	// life is the life of the service: the leases outlive the requests that ask them.
	life context.Context //nolint:containedctx // the life of the service, which every lease runs within
	stop context.CancelFunc

	mu sync.Mutex
	// preps are the leases in progress, ended those no request was given the end of yet, by
	// environment and profile.
	preps map[use]*prep
	ended map[use]*prep
	// builds are the apps being built, by environment and target.
	builds map[use]*build
	// actions are the requests acting on a device.
	actions map[*action]struct{}
	// onJoin, when set, is told each time a request joins a lease in progress.
	onJoin func()
}

// NewService is the devices of the service, whose leases run until Close.
func NewService(cfg ServiceConfig) Devices {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	follow := cfg.Follow
	if follow <= 0 {
		follow = DefaultFollow
	}
	life, stop := context.WithCancel(context.Background())
	return &service{
		pool: cfg.Pool, apps: cfg.Apps, processes: cfg.Processes, private: cfg.Private, log: cfg.Log, now: now, follow: follow,
		life: life, stop: stop, preps: map[use]*prep{}, ended: map[use]*prep{}, builds: map[use]*build{}, actions: map[*action]struct{}{},
	}
}

// ExitCode is the exit code of colony device for an error of the devices.
func ExitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrUnknownProfile), errors.Is(err, ErrNotLeased), errors.Is(err, ErrNoDevices),
		errors.Is(err, ErrNoElement), errors.Is(err, ErrAmbiguous), errors.Is(err, ErrInvalidRequest),
		errors.Is(err, ErrInvalidValue):
		return cli.ExitRefused
	case errors.Is(err, ErrWaitedTooLong), errors.Is(err, ErrGoesOn):
		return cli.ExitGaveUp
	case errors.Is(err, ErrNoPlatform), errors.Is(err, ErrNoControl), errors.Is(err, ErrBroken),
		errors.Is(err, ErrNoProcesses):
		return cli.ExitMachine
	default:
		return cli.ExitFailed
	}
}

func (s *service) Do(ctx context.Context, env Environment, f *colonyfile.File, req Request, out io.Writer) (string, error) {
	switch req.Action {
	case ActionList:
		return s.list(ctx, env)
	case ActionRelease:
		names, err := s.release(ctx, env.Name, req.Name)
		if len(names) == 0 && err == nil {
			return "nothing to release\n", nil
		}
		return "released " + strings.Join(names, ", ") + "\n", err
	}
	name, err := ProfileName(f, req.Name)
	if err != nil {
		return "", err
	}
	profile := ProfileOf(f.Devices[name])
	ctx, end := s.act(ctx, env.Name, name)
	defer end()
	if req.Action == ActionLease || req.Action == ActionReinstall {
		return s.lease(ctx, env, f, name, profile, req, out)
	}
	// The device is in use through the whole request, before it is even looked for: a run ending
	// meanwhile never gives it back under it.
	done := s.pool.Use(env.Name, name)
	defer done()
	d, err := s.pool.Leased(ctx, env.Name, name)
	if err != nil {
		return "", err
	}
	drv, err := s.pool.Driver(d.Platform)
	if err != nil {
		return "", err
	}
	app := appIDOf(f, d.Platform)
	switch req.Action {
	case ActionOpen:
		if err := s.open(ctx, env, f, d, drv, app); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s opened on %s\n", app, d.As), nil
	case ActionShot:
		return s.shot(ctx, env, d, drv)
	case ActionLogs:
		lines := 100
		if len(req.Args) > 0 {
			if n, err := strconv.Atoi(req.Args[0]); err == nil && n > 0 {
				lines = n
			}
		}
		return drv.Logs(ctx, d.ID, app, lines)
	case ActionLocation:
		return location(ctx, drv, d, req.Args)
	case ActionUI, ActionTap, ActionType, ActionSwipe, ActionPress:
		return control(ctx, drv, d, req)
	}
	return "", fmt.Errorf("%w: colony device %s", ErrInvalidRequest, req.Action)
}

func location(ctx context.Context, drv Driver, d Device, args []string) (string, error) {
	if len(args) != 2 {
		return "", fmt.Errorf("%w: colony device location %s <latitude> <longitude>", ErrInvalidRequest, d.As)
	}
	lat, errLat := strconv.ParseFloat(args[0], 64)
	lon, errLon := strconv.ParseFloat(args[1], 64)
	if errLat != nil || errLon != nil || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return "", fmt.Errorf("%w: a latitude and a longitude in degrees", ErrInvalidRequest)
	}
	if err := drv.Location(ctx, d.ID, lat, lon); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s is at %g, %g\n", d.As, lat, lon), nil
}

// uiLines bounds what colony device ui prints: a screen holds far fewer elements.
const uiLines = 400

// point reads a point of the screen written x,y.
var point = regexp.MustCompile(`^\s*(\d+(?:\.\d+)?)\s*,\s*(\d+(?:\.\d+)?)\s*$`)

// control drives the screen of a device as a person would: it reads what is shown, taps an
// element by its label or id (or a point), types, swipes, presses home or back. System alerts are
// on the screen too: a permission is answered by a tap, never by changing the app.
func control(ctx context.Context, scr Screen, d Device, req Request) (string, error) {
	arg := strings.Join(req.Args, " ")
	switch req.Action {
	case ActionUI:
		elements, err := scr.Elements(ctx, d.ID)
		if err != nil {
			return "", err
		}
		if len(elements) == 0 {
			return "nothing on the screen tells what it is yet (still loading?): colony device shot shows it\n", nil
		}
		var b strings.Builder
		for i, e := range elements {
			if i == uiLines {
				fmt.Fprintf(&b, "… %d more\n", len(elements)-uiLines)
				break
			}
			b.WriteString(e.String() + "\n")
		}
		return b.String(), nil
	case ActionTap:
		if m := point.FindStringSubmatch(arg); m != nil {
			x, _ := strconv.ParseFloat(m[1], 64)
			y, _ := strconv.ParseFloat(m[2], 64)
			if err := scr.TapAt(ctx, d.ID, x, y); err != nil {
				return "", err
			}
			return fmt.Sprintf("tapped %s at %g,%g\n", d.As, x, y), nil
		}
		elements, err := scr.Elements(ctx, d.ID)
		if err != nil {
			return "", err
		}
		e, err := Find(elements, arg)
		if err != nil {
			return "", err
		}
		x, y := e.Center()
		if err := scr.TapAt(ctx, d.ID, x, y); err != nil {
			return "", err
		}
		return "tapped " + e.String() + "\n", nil
	case ActionType:
		if arg == "" {
			return "", fmt.Errorf("%w: colony device type <text>", ErrInvalidRequest)
		}
		if err := scr.Type(ctx, d.ID, arg); err != nil {
			return "", err
		}
		return fmt.Sprintf("typed %d characters on %s\n", len([]rune(arg)), d.As), nil
	case ActionSwipe:
		if !slices.Contains([]string{SwipeUp, SwipeDown, SwipeLeft, SwipeRight}, arg) {
			return "", fmt.Errorf("%w: colony device swipe up|down|left|right (where the finger goes: up shows what is below)", ErrInvalidRequest)
		}
		if err := scr.Swipe(ctx, d.ID, arg); err != nil {
			return "", err
		}
		return "swiped " + arg + " on " + d.As + "\n", nil
	default:
		if arg != ButtonHome && arg != ButtonBack {
			return "", fmt.Errorf("%w: colony device press home|back", ErrInvalidRequest)
		}
		if err := scr.Press(ctx, d.ID, arg); err != nil {
			return "", err
		}
		return "pressed " + arg + " on " + d.As + "\n", nil
	}
}

// ProfileName is the profile a request names, or the default one: the only one, else the one
// marked default, iOS first.
func ProfileName(f *colonyfile.File, name string) (string, error) {
	if len(f.Devices) == 0 {
		return "", fmt.Errorf("%w: colony.yaml declares no devices", ErrUnknownProfile)
	}
	names := sortedKeys(f.Devices)
	if name != "" {
		if _, ok := f.Devices[name]; !ok {
			return "", fmt.Errorf("%w: %s; this repository has %s", ErrUnknownProfile, name, strings.Join(names, ", "))
		}
		return name, nil
	}
	if len(names) == 1 {
		return names[0], nil
	}
	for _, platform := range []string{colonyfile.IOS, colonyfile.Android} {
		for _, n := range names {
			if d := f.Devices[n]; d.Default && d.Platform == platform {
				return n, nil
			}
		}
	}
	return "", fmt.Errorf("%w: name one of %s", ErrUnknownProfile, strings.Join(names, ", "))
}

func appIDOf(f *colonyfile.File, platform string) string {
	if f.App == nil {
		return ""
	}
	if platform == colonyfile.IOS {
		return f.App.ID.IOS
	}
	return f.App.ID.Android
}

// lease leases a device of a profile for the environment to keep (lease), or installs its app
// again (reinstall), the app built (or reused) for its key: it joins the lease in progress for that
// device, whoever asked it, and follows it for the wait of the request at most; the lease goes on
// in the service past it. A device whose app failed goes back once nothing uses it, unless the
// environment kept it before.
func (s *service) lease(ctx context.Context, env Environment, f *colonyfile.File, name string, p Profile, req Request, out io.Writer) (string, error) {
	wait := req.Wait
	if wait <= 0 {
		wait = s.follow
	}
	used := s.pool.Use(env.Name, name)
	pr, err := s.prepare(ctx, env, f, name, p, req.Action, req.Action == ActionLease, out, wait)
	used()
	if err != nil {
		return "", err
	}
	if pr.err != nil {
		if pr.device.ID != "" {
			_, _ = s.pool.ReturnUnused(context.WithoutCancel(ctx), pr.device)
		}
		return "", pr.err
	}
	if req.Action == ActionReinstall {
		return name + ": app installed again\n", nil
	}
	return fmt.Sprintf("%s: %s leased in %s, the app installed; colony device open %s\n",
		name, pr.device.Name, pr.ended.Sub(pr.started).Round(time.Second), name), nil
}

// installApp builds the app of the platform of a device (or clones the one base/ built for its
// key), then installs it and grants it the permissions of its profile, once it checked the device
// is still the one its lease gave: the build may outlast a release.
func (s *service) installApp(ctx context.Context, pr *prep, env Environment, f *colonyfile.File, d Device, p Profile, out io.Writer) error {
	target := "app-" + d.Platform
	t, ok := f.Target(target)
	if !ok {
		return nil
	}
	s.setState(pr, "building "+target)
	if err := s.buildApp(ctx, env, f, target, out); err != nil {
		return fmt.Errorf("build %s: %w", target, err)
	}
	if err := s.pool.Holds(ctx, d); err != nil {
		return err
	}
	drv, err := s.pool.Driver(d.Platform)
	if err != nil {
		return err
	}
	s.setState(pr, "installing "+target)
	if err := drv.Install(ctx, d.ID, filepath.Join(env.Worktree, t.Output)); err != nil {
		return fmt.Errorf("install %s: %w", target, err)
	}
	return drv.Grant(ctx, d.ID, appIDOf(f, d.Platform), p.Permissions)
}

// open launches the app, its development client (Expo) on the metro of the environment, started
// first with what the app reaches.
func (s *service) open(ctx context.Context, env Environment, f *colonyfile.File, d Device, drv Driver, app string) error {
	server := ""
	if f.Metro != nil || len(f.Depends) > 0 {
		if s.processes == nil {
			return fmt.Errorf("%w: the app opens on its metro, which this service does not run", ErrNoProcesses)
		}
		if err := s.processes.StartForApp(ctx, env, f); err != nil {
			return err
		}
	}
	if f.Metro != nil && f.Metro.Framework == "expo" {
		server = "http://127.0.0.1:" + strconv.Itoa(env.Ports[colonyfile.MetroProcess])
	}
	if em, ok := drv.(Emulator); ok {
		// The app reaches the ports of the environment (its APIs, its server of JavaScript) and
		// its mocks at the loopback of the device, as on the Mac.
		if err := em.Forward(ctx, d.ID, devicePorts(env)); err != nil {
			return err
		}
		if server != "" && f.App != nil && f.App.Scheme != "" {
			// The development client of Expo opens the server it is given by its deep link.
			server = f.App.Scheme + "://expo-development-client/?url=" + url.QueryEscape(server)
		}
	}
	return drv.Open(ctx, d.ID, app, server)
}

// devicePorts are the ports of the Mac an app on a device reaches: those of the environment, and
// the port of the mocks when its repository has some.
func devicePorts(env Environment) []int {
	ports := make([]int, 0, len(env.Ports)+1)
	for _, port := range env.Ports {
		ports = append(ports, port)
	}
	if env.Mocks > 0 {
		ports = append(ports, env.Mocks)
	}
	slices.Sort(ports)
	return ports
}

// shot takes a screenshot into .colony/shots of the worktree and gives its path.
func (s *service) shot(ctx context.Context, env Environment, d Device, drv Driver) (string, error) {
	data, err := s.screenshot(ctx, d, drv)
	if err != nil {
		return "", err
	}
	path, err := s.writeInWorktree(env, ShotsDir, d.As+"-"+s.now().Format("150405")+"-"+rand.Text()[:6]+".png", data)
	if err != nil {
		return "", err
	}
	return path + "\n", nil
}

// screenshot takes a screenshot into the private folder of the service, never one of the worktree:
// the tools of the devices write as the service.
func (s *service) screenshot(ctx context.Context, d Device, drv Driver) ([]byte, error) {
	if err := os.MkdirAll(s.private, 0o700); err != nil {
		return nil, fmt.Errorf("shots: %w", err)
	}
	tmp, err := os.MkdirTemp(s.private, "shot-")
	if err != nil {
		return nil, fmt.Errorf("shots: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	taken := filepath.Join(tmp, "shot.png")
	if err := drv.Screenshot(ctx, d.ID, taken); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(taken) //nolint:gosec // the private folder of the service
	if err != nil {
		return nil, fmt.Errorf("shots: %w", err)
	}
	return data, nil
}

// writeInWorktree writes a new file in a folder of .colony/ of the worktree (which git ignores),
// through the worktree as a root, which no link leads out of; it gives its path.
func (s *service) writeInWorktree(env Environment, dir, name string, data []byte) (string, error) {
	if err := ignoreColony(env.Exclude); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(env.Worktree)
	if err != nil {
		return "", fmt.Errorf("%s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("%s: %w", dir, err)
	}
	rel := filepath.Join(dir, name)
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("%s: %w", dir, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("%s: %w", dir, err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("%s: %w", dir, err)
	}
	return filepath.Join(env.Worktree, rel), nil
}

// ignoreColony has git ignore the folder Colony writes in the worktrees of a repository (.colony/),
// in the info/exclude file of its clone: the file with the line added is written beside it, then
// put in its place, every other line kept.
func ignoreColony(exclude string) error {
	if exclude == "" {
		return nil
	}
	data, err := os.ReadFile(exclude) //nolint:gosec // the clone Colony keeps
	mode := os.FileMode(0o644)
	switch {
	case err == nil:
		if info, err := os.Stat(exclude); err == nil {
			mode = info.Mode().Perm()
		}
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("exclude: %w", err)
	}
	if slices.Contains(strings.Split(string(data), "\n"), "/.colony/") {
		return nil
	}
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		data = append(data, '\n')
	}
	data = append(data, "/.colony/\n"...)
	if err := os.MkdirAll(filepath.Dir(exclude), 0o750); err != nil {
		return fmt.Errorf("exclude: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(exclude), ".exclude-*")
	if err != nil {
		return fmt.Errorf("exclude: %w", err)
	}
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), mode)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), exclude)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("exclude: %w", err)
	}
	return nil
}

func (s *service) list(ctx context.Context, env Environment) (string, error) {
	all, err := s.pool.List(ctx)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, d := range all {
		switch {
		case d.Env == env.Name && d.State == StateLeased:
			fmt.Fprintf(&b, "%s: %s (%s, pool %s), leased %s ago\n", d.As, d.Name, d.ID, d.Pool, s.now().Sub(d.Leased).Round(time.Second))
		case d.State == StateFree:
			fmt.Fprintf(&b, "free: %s (pool %s)\n", d.Name, d.Pool)
		case d.Env == env.Name:
			fmt.Fprintf(&b, "%s: %s (pool %s), %s\n", d.As, d.Name, d.Pool, d.State)
		default:
			fmt.Fprintf(&b, "leased by another environment: %s (pool %s)\n", d.Name, d.Pool)
		}
	}
	if b.Len() == 0 {
		return "no device on this Mac yet: colony device lease makes one\n", nil
	}
	return b.String(), nil
}

// LeaseForRun gives a run the device the environment holds of a profile, or one leased for runs
// alone, the app installed (built again only when its key changed) and opened on the metro of the
// environment. A device leased for runs alone goes back once the last run using it ends, unless the
// environment kept it meanwhile (colony device lease). COLONY_DEVICE is the name the tools of its
// platform give it (the adb serial of an emulator). A failure keeps a screenshot and the last logs
// of the app in .colony/e2e/<profile>.
func (s *service) LeaseForRun(ctx context.Context, env Environment, f *colonyfile.File, out io.Writer, profile string) ([]string, func(bool, io.Writer), error) {
	p := ProfileOf(f.Devices[profile])
	ctx, acted := s.act(ctx, env.Name, profile)
	defer acted()
	// In use from now to the end of the run, its wait for a place included.
	done := s.pool.Use(env.Name, profile)
	pr, err := s.prepare(ctx, env, f, profile, p, actionRun, false, out, 0)
	if err == nil {
		err = pr.err
	}
	if err != nil {
		done()
		if pr != nil && pr.device.ID != "" {
			_, _ = s.pool.ReturnUnused(context.WithoutCancel(ctx), pr.device)
		}
		return nil, nil, err
	}
	d := pr.device
	release := func() {
		done()
		_, _ = s.pool.ReturnUnused(context.WithoutCancel(ctx), d)
	}
	drv, err := s.pool.Driver(d.Platform)
	if err != nil {
		release()
		return nil, nil, err
	}
	app := appIDOf(f, d.Platform)
	if err := s.open(ctx, env, f, d, drv, app); err != nil {
		release()
		return nil, nil, err
	}
	serial, err := drv.Serial(ctx, d.ID)
	if err != nil {
		release()
		return nil, nil, err
	}
	end := func(failed bool, out io.Writer) {
		if failed {
			s.keepFailure(context.WithoutCancel(ctx), env, d, drv, app, profile, out)
		}
		release()
	}
	return []string{"COLONY_DEVICE=" + serial, "COLONY_DEVICE_PROFILE=" + profile, "COLONY_DEVICE_PLATFORM=" + d.Platform}, end, nil
}

// keepFailure writes what the device showed and logged when a run failed, and says where.
func (s *service) keepFailure(ctx context.Context, env Environment, d Device, drv Driver, app, profile string, out io.Writer) {
	dir := filepath.Join(FailuresDir, profile)
	stamp := s.now().Format("150405") + "-" + rand.Text()[:6]
	var kept []string
	if data, err := s.screenshot(ctx, d, drv); err == nil {
		if path, err := s.writeInWorktree(env, dir, stamp+".png", data); err == nil {
			kept = append(kept, path)
		}
	}
	if logs, err := drv.Logs(ctx, d.ID, app, 200); err == nil {
		if path, err := s.writeInWorktree(env, dir, stamp+".log", []byte(logs)); err == nil {
			kept = append(kept, path)
		}
	}
	if out != nil && len(kept) > 0 {
		_, _ = fmt.Fprintf(out, "[colony: the device when it failed: %s]\n", strings.Join(kept, ", "))
	}
}

func (s *service) Release(ctx context.Context, envName string) error {
	_, err := s.release(ctx, envName, "")
	return err
}

func (s *service) Reconcile(ctx context.Context) error {
	rested, err := s.pool.Reconcile(ctx)
	for _, name := range rested {
		s.log.Info().Str("device", name).Msg("put at rest: leased before the service started")
	}
	if err != nil {
		return fmt.Errorf("reconcile the devices: %w", err)
	}
	return nil
}

func (s *service) Watch(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, back := range s.pool.ReturnIdle(ctx, IdleLease) {
				s.log.Info().Str("device", back).Dur("idle", IdleLease).Msg("given back, unused")
			}
		}
	}
}

// OnDevice runs a command on one device: of the profile on names (colony … --on <profile>), else
// the first the command names; never on all its profiles at once. run runs the command with the
// variables naming the device, and tells whether it failed.
func OnDevice(ctx context.Context, l Leaser, env Environment, f *colonyfile.File, out io.Writer, name string, c colonyfile.Command, on string, run func(environ []string) (failed bool, err error)) error {
	if l == nil {
		return fmt.Errorf("%w: %s runs on a device", ErrNoDevices, name)
	}
	if len(c.Devices) == 0 {
		return fmt.Errorf("%w: %s runs on no device", ErrInvalidRequest, name)
	}
	profile := c.Devices[0]
	if on != "" {
		if !slices.Contains(c.Devices, on) {
			return fmt.Errorf("%w: %s runs on %s, not %s", ErrInvalidRequest, name, strings.Join(c.Devices, ", "), on)
		}
		profile = on
	}
	environ, end, err := l.LeaseForRun(ctx, env, f, out, profile)
	if err != nil {
		return fmt.Errorf("%s on %s: %w", name, profile, err)
	}
	failed, err := run(environ)
	// A run stopped (replaced, its environment going) did not fail on the device.
	end((err != nil || failed) && ctx.Err() == nil, out)
	return err
}
