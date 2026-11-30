// Package worker is the app service: `ownpaneld app-service`, run by
// ownpanel-apps.service as the system user ownpanel-apps. It takes requests
// from the panel on a Unix socket (server.go), keeps what should run
// (state.go, on its own disk, so apps come back after a restart without the
// panel), runs every version of an app in a container of its own
// (podman_linux.go, runtime.go), starts crashed ones again with a growing
// pause, and stops every app while the packet filter that keeps apps in
// their place is missing.
//
// The app disk is a file system of its own, set up by root
// (deploy/ownpanel-apps-setup) and given to this user, with a project quota
// per area:
//
//	images/    project 2      the container images (and Podman's containers)
//	state/     project 3      what should run; a version's variables while its container is made
//	apps/A/    project 1000+n everything of app A the service writes: its logs
//	data/A/    project 2000+n the data of app A (#147, data.go), the app's own
//
// A directory gets its project when the service creates it; everything
// below inherits it, and nothing inside a container can change it. The
// numbers must match the quotas the setup script sets.
package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// Project numbers on the app disk (see the package comment).
const (
	projectImages  = 2
	projectState   = 3
	projectAppBase = 1000
	// MaxApps bounds the configuration; the setup script sets quotas and
	// install.sh hands out subordinate ids for at most as many.
	MaxApps = 200
)

// Areas of the app disk.
const (
	dirImages = "images"
	dirState  = "state"
	dirApps   = "apps"
)

// Disk is the app disk (sandbox.QuotaDisk; tests use a fake).
type Disk interface {
	Check(dir string) error
	SetProject(dir string, id uint32) error
	Project(dir string) (uint32, error)
	Usage(dir string) (sandbox.Usage, error)
}

// Guard tells whether the network limits for apps are in place.
type Guard interface {
	Protected() error
}

// Config is how the service is set up.
type Config struct {
	// Work is the app disk's mount point.
	Work string
	// Resolvers is the file the setup script writes the name servers of
	// apps to (one address per line).
	Resolvers string
	// MaxApps is how many apps may exist; AppBytes the quota of one app's
	// folder and ImagesBytes that of the images, as the setup script set
	// them.
	MaxApps     int
	AppBytes    int64
	ImagesBytes int64
	// AppImagesBytes is how much of the images area the images of one
	// app's versions may take (0: half of it, so one app can hold an image
	// of up to half the area, e.g. a large ready-made one).
	AppImagesBytes int64
	// DataBytes is the room for the data of all apps together: their
	// limits never add up to more (root checks that too).
	DataBytes int64
	// DataMount is the app disk mounted once more by root with
	// nosuid,nodev,noexec; the apps' data folders are mounted into
	// containers from there. "" uses Work (tests).
	DataMount string
	// FirstPort and LastPort are the ports on the server's loopback apps
	// are published on; the packet filter lets only the web server reach
	// them.
	FirstPort, LastPort int
	// FirstPublic and LastPublic are the public ports databases may be
	// exposed on (#240, public.go); both 0: none.
	FirstPublic, LastPublic int

	Runtime Runtime
	Disk    Disk
	Guard   Guard
	Logger  *slog.Logger
	// Now is time.Now unless a test sets it.
	Now func() time.Time
	// Every is how often the service compares what runs with what should
	// (default 2 s) and checks that the packet filter is in place.
	Every time.Duration
	// StartWait is how long a request waits for its version to start or
	// stop (default 90 s).
	StartWait time.Duration
	// HealthAddr is where the health check of a version on host port
	// reaches it (default 127.0.0.1:port; tests change it).
	HealthAddr func(port int) string
}

// Validate checks the configuration.
func (c Config) Validate() error {
	switch {
	case !filepath.IsAbs(c.Work) || filepath.Clean(c.Work) != c.Work || strings.ContainsAny(c.Work, ":,\n"):
		return errors.New("the work directory must be a plain absolute path")
	case c.MaxApps < 1 || c.MaxApps > MaxApps:
		return fmt.Errorf("the number of apps must be between 1 and %d", MaxApps)
	case c.AppBytes < 16<<20:
		return errors.New("the disk space of an app must be at least 16 MB")
	case c.ImagesBytes < 256<<20:
		return errors.New("the disk space for images must be at least 256 MB")
	case c.DataMount != "" && (!filepath.IsAbs(c.DataMount) || filepath.Clean(c.DataMount) != c.DataMount || strings.ContainsAny(c.DataMount, ":,\n")):
		return errors.New("the mount of the apps' data must be a plain absolute path")
	case c.DataBytes < 0:
		return errors.New("the room for the data of apps cannot be negative")
	case c.FirstPort < 1024 || c.LastPort > 65535 || c.LastPort < c.FirstPort:
		return errors.New("the port range must be within 1024-65535")
	case c.Runtime == nil || c.Disk == nil || c.Guard == nil:
		return errors.New("runtime, disk and guard are needed")
	}
	return c.validatePublic()
}

type key struct{ app, version string }

// version is one version of an app: what should be (persisted) and what is.
type version struct {
	app, version string
	spec         apps.Spec // limits resolved
	desired      string
	hostPort     int

	state    string
	since    time.Time
	started  time.Time
	retryAt  time.Time
	restarts int
	crashes  []time.Time // within CrashLoopWindow
	backoff  time.Duration
	exitCode int
	oom      bool
	message  string
	replace  bool // the container runs with an older spec
	health   health
	// gone: removed. It stays (stopped, invisible) until its container is
	// gone, and with it its id range and port stay taken.
	gone bool
}

// Worker keeps the apps.
type Worker struct {
	// lastPort is the port handed out last (freePortLocked).
	lastPort int
	cfg      Config
	log      *slog.Logger

	mu    sync.Mutex
	slots map[string]int // app → slot (its project and id range)
	data  map[string]*appData
	// quotasWritten is the limits file as written last (data.go).
	quotasWritten []byte
	// allowWritten is the allow file of public ports as written last
	// (public.go).
	allowWritten []byte
	versions     map[key]*version
	clearing     map[string]bool // apps whose folder is being removed
	ready        bool
	down         *Unavailable
	info         RuntimeInfo
	defaults     apps.Limits
	maxima       apps.Limits
	resolv       []netip.Addr
	changed      chan struct{} // closed and replaced when a version changes
	loaded       bool
	preparing    atomic.Bool
	prepared     atomic.Bool
	wake         chan struct{}
	busy         sync.Mutex // one pass of reconcile at a time
	// logs reads the apps' output (logs.go); usage is what running
	// versions use (status.go).
	logs     *logHub
	logsOnce sync.Once
	usage    usageState
	images   imageKeeper // the images versions keep (images.go)
}

// New returns a service; Run makes it ready.
func New(cfg Config) (*Worker, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Every == 0 {
		cfg.Every = 2 * time.Second
	}
	if cfg.StartWait == 0 {
		cfg.StartWait = 90 * time.Second
	}
	if cfg.AppImagesBytes <= 0 || cfg.AppImagesBytes > cfg.ImagesBytes {
		cfg.AppImagesBytes = cfg.ImagesBytes / 2
	}
	if cfg.HealthAddr == nil {
		cfg.HealthAddr = defaultHealthAddr
	}
	return &Worker{
		cfg:      cfg,
		log:      cfg.Logger,
		slots:    map[string]int{},
		data:     map[string]*appData{},
		versions: map[key]*version{},
		clearing: map[string]bool{},
		down:     unavailable(apps.UnavailablePreparing, "the app service is starting"),
		defaults: apps.DefaultLimits,
		maxima:   apps.MaxLimits,
		changed:  make(chan struct{}),
		wake:     make(chan struct{}, 1),
	}, nil
}

func (w *Worker) path(parts ...string) string {
	return filepath.Join(append([]string{w.cfg.Work}, parts...)...)
}

func (w *Worker) appDir(app string) string { return w.path(dirApps, app) }
func (w *Worker) envPath(app, ver string) string {
	return w.path(dirState, "env", app+"_"+ver+".env")
}

// Run prepares the service, then keeps what runs in line with what should
// until ctx ends; then it stops every app.
func (w *Worker) Run(ctx context.Context) {
	go w.prepareLoop(ctx)
	go w.logLoop(ctx)
	go w.usageLoop(ctx)
	tick := time.NewTicker(w.cfg.Every)
	defer tick.Stop()
	minute := time.NewTicker(time.Minute)
	defer minute.Stop()
	for {
		select {
		case <-ctx.Done():
			w.shutdown()
			return
		case <-w.wake:
		case <-tick.C:
		case <-minute.C:
			w.updateResolvers(ctx)
		}
		w.Reconcile(ctx)
	}
}

// prepareLoop runs prepare (the first time) or recover (after the limits
// went away while the service ran) until apps are available again. It
// waits between tries; an administrator's fix is noticed within minutes.
// Only one runs at a time.
func (w *Worker) prepareLoop(ctx context.Context) {
	if !w.preparing.CompareAndSwap(false, true) {
		return
	}
	defer w.preparing.Store(false)
	for {
		var err error
		if w.prepared.Load() {
			err = w.recover()
		} else if err = w.prepare(ctx); err == nil {
			w.prepared.Store(true)
		}
		if err == nil {
			w.poke()
			return
		}
		var u *Unavailable
		if !errors.As(err, &u) {
			u = unavailable(apps.UnavailableRuntime, "%v", err)
		}
		w.setDown(u)
		w.log.Warn("apps are unavailable", "reason", u.Reason, "detail", u.Detail)
		// Soon again when the filter or the runtime was missing (the
		// runtime re-executes itself during an update, or is restarted);
		// a problem an administrator must fix is looked at less often.
		wait := 10 * time.Minute
		if u.Reason == apps.UnavailableNetwork || u.Reason == apps.UnavailableRuntime {
			wait = 15 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (w *Worker) setDown(u *Unavailable) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.down = u
	w.ready = u == nil
	w.notifyLocked()
}

// prepare checks the runtime, the disk and the network limits, reads what
// should run, adopts the containers that are what should run (they kept
// running while the service was restarted or replaced) and removes every
// other container.
func (w *Worker) prepare(ctx context.Context) error {
	info, err := w.cfg.Runtime.Check(ctx, w.cfg.MaxApps)
	if err != nil {
		return err
	}
	w.mu.Lock()
	w.info = info
	w.defaults, w.maxima = machineLimits(info)
	w.mu.Unlock()
	if err := w.prepareDisk(ctx); err != nil {
		return err
	}
	if p := w.protected(); p != nil {
		return p
	}
	addrs, err := w.resolvers()
	if err != nil {
		return unavailable(apps.UnavailableNetwork, "%v", err)
	}
	if err := w.load(); err != nil {
		return unavailable(apps.UnavailableDisk, "reading what should run: %v", err)
	}
	// A restore of an app's data that the service did not finish (it
	// stopped meanwhile) is put in order before any version starts.
	if err := w.repairData(ctx); err != nil {
		return unavailable(apps.UnavailableDisk, "%v", err)
	}
	// Root sets the data limits from this file (also after an update that
	// brought them).
	w.mu.Lock()
	err = w.writeDataQuotasLocked()
	if err == nil {
		err = w.writePublicAllowLocked()
	}
	w.mu.Unlock()
	if err != nil {
		return unavailable(apps.UnavailableDisk, "writing the limits of the apps' data: %v", err)
	}
	cs, err := w.cfg.Runtime.Containers(ctx)
	if err != nil {
		return unavailable(apps.UnavailableRuntime, "%v", err)
	}
	var adopted []string
	ports := map[int]bool{}
	for _, c := range cs {
		if w.adopt(ctx, c, ports) {
			adopted = append(adopted, c.Name)
			continue
		}
		if err := w.cfg.Runtime.Stop(ctx, c.Name); err != nil {
			return unavailable(apps.UnavailableRuntime, "removing a container that is not wanted: %v", err)
		}
	}
	// Processes of versions whose container is gone (a stop that did not
	// finish before the service stopped) end before any id range or port
	// is given out again.
	if err := w.cfg.Runtime.Sweep(ctx, adopted); err != nil {
		return unavailable(apps.UnavailableRuntime, "ending processes of apps that should not run: %v", err)
	}
	if len(adopted) > 0 {
		w.log.Info("apps kept running", "versions", len(adopted))
	}
	// Apps whose last version was removed while their container could not
	// be stopped (the service stopped meanwhile): now that it is gone, their
	// folder and slot go.
	w.mu.Lock()
	var empty []string
	for app := range w.slots {
		if w.countVersionsLocked(app) == 0 {
			empty = append(empty, app)
		}
	}
	w.mu.Unlock()
	for _, app := range empty {
		if err := w.cfg.Runtime.RemoveTree(ctx, w.appDir(app)); err != nil {
			return unavailable(apps.UnavailableDisk, "removing the folder of a removed app: %v", err)
		}
		w.mu.Lock()
		// An app with data keeps its slot (its data's project and ids).
		if w.data[app] == nil {
			delete(w.slots, app)
		}
		err := w.saveLocked()
		w.mu.Unlock()
		if err != nil {
			return unavailable(apps.UnavailableDisk, "%v", err)
		}
	}
	// Volumes of containers (there should be none: image volumes are
	// memory) would count against the images area.
	if err := w.cfg.Runtime.PruneVolumes(ctx); err != nil {
		w.log.Warn("removing volumes no container uses", "err", err)
	}
	// Variables of a start that did not finish.
	if err := w.emptyDir(w.path(dirState, "env")); err != nil {
		return unavailable(apps.UnavailableDisk, "%v", err)
	}
	w.mu.Lock()
	w.resolv = addrs
	w.mu.Unlock()
	w.setDown(nil)
	w.log.Info("apps are available", "runtime", info.Name, "max_apps", w.cfg.MaxApps)
	return nil
}

// wantedHash is the spec hash of the container a version should have.
func (w *Worker) wantedHashLocked(v *version) string {
	return specHash(v.spec, v.hostPort, 1+int64(w.slots[v.app])*IDsPerApp)
}

// startLocked is what the runtime makes for a version (without its file of
// variables).
func (w *Worker) startLocked(v *version) Start {
	slot := w.slots[v.app]
	return Start{
		Name: containerName(v.app, v.version), App: v.app, Version: v.version,
		Image: v.spec.Image, Port: v.spec.Port, HostPort: v.hostPort,
		IDBase: 1 + int64(slot)*IDsPerApp, Limits: v.spec.Limits, Resolvers: append([]netip.Addr(nil), w.resolv...),
		LogPath: w.rawLogPath(v.app, v.version), EnvFile: w.envPath(v.app, v.version),
		DataDir: w.dataMountFiles(v.app),
		Engine:  v.spec.Engine,
		User:    v.spec.User,
		Sockets: w.socketsLocked(v),
		Public:  w.publicStartLocked(v),
		Spec:    w.wantedHashLocked(v),
	}
}

// adopt takes over a running container that is exactly what should run:
// the version is known and should run, its container was made from the
// same image, ports, id range, limits, variables and options of the
// runtime, the runtime verified what it sees of it, and no other adopted
// container has its port.
func (w *Worker) adopt(ctx context.Context, c Container, ports map[int]bool) bool {
	w.mu.Lock()
	v := w.versions[key{c.App, c.Version}]
	if v == nil || v.gone || !c.Running || c.Name != containerName(v.app, v.version) || v.desired != apps.DesiredRunning || ports[v.hostPort] {
		w.mu.Unlock()
		return false
	}
	s := w.startLocked(v)
	w.mu.Unlock()
	if !w.cfg.Runtime.Matches(c, s) {
		return false
	}
	if err := w.cfg.Runtime.Verify(ctx, c, s); err != nil {
		w.log.Warn("a running container is not what it should be; it is made again", "container", c.Name, "err", err)
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ports[v.hostPort] = true
	v.started = c.StartedAt
	if v.started.IsZero() {
		v.started = w.cfg.Now()
	}
	w.setState(v, apps.StateRunning, "")
	w.resetHealthLocked(v, v.started)
	return true
}

// recover makes apps available again once the limits are back; Reconcile
// then starts the paused ones.
func (w *Worker) recover() error {
	if p := w.protected(); p != nil {
		return p
	}
	addrs, err := w.resolvers()
	if err != nil {
		return unavailable(apps.UnavailableNetwork, "%v", err)
	}
	w.mu.Lock()
	w.resolv = addrs
	w.mu.Unlock()
	w.setDown(nil)
	w.log.Info("apps are available again")
	return nil
}

// machineLimits lowers the default and maximum limits to the machine: an
// app never gets more than half of the memory or more processors than
// there are.
func machineLimits(info RuntimeInfo) (def, max apps.Limits) {
	def, max = apps.DefaultLimits, apps.MaxLimits
	if info.MemoryBytes > 0 {
		max.MemoryBytes = min(max.MemoryBytes, info.MemoryBytes/2)
		max.MemoryBytes = maxInt64(max.MemoryBytes, 128<<20)
		def.MemoryBytes = min(def.MemoryBytes, max.MemoryBytes)
	}
	if info.CPUs > 0 {
		max.CPUMillis = min(max.CPUMillis, info.CPUs*1000)
		def.CPUMillis = min(def.CPUMillis, max.CPUMillis)
	}
	return def, max
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// prepareDisk checks the app disk and creates its areas with their
// projects. A folder with the wrong project is removed and made again; the
// images area is never removed (it holds the images).
func (w *Worker) prepareDisk(ctx context.Context) error {
	if err := w.cfg.Disk.Check(w.cfg.Work); err != nil {
		return unavailable(apps.UnavailableDisk, "%v", err)
	}
	for _, a := range []struct {
		dir     string
		project uint32
	}{{w.path(dirImages), projectImages}, {w.path(dirState), projectState}} {
		if err := w.ensureProjectDir(ctx, a.dir, a.project); err != nil {
			return unavailable(apps.UnavailableDisk, "%v", err)
		}
	}
	for _, dir := range []string{w.path(dirApps), w.path(dirState, "env")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return unavailable(apps.UnavailableDisk, "%v", err)
		}
	}
	if w.cfg.DataMount != "" {
		if err := checkDataMountPoint(w.cfg.Work, w.cfg.DataMount); err != nil {
			return unavailable(apps.UnavailableDisk, "the apps' data: %v", err)
		}
	}
	// The quota of the images must be the one the configuration names:
	// else the setup script did not set it, and an app could fill the disk.
	u, err := w.cfg.Disk.Usage(w.path(dirImages))
	if err != nil {
		return unavailable(apps.UnavailableDisk, "%v", err)
	}
	if !sandbox.Near(u.TotalBytes, w.cfg.ImagesBytes) {
		return unavailable(apps.UnavailableDisk, "the disk space for images is %d bytes instead of %d: the quotas of the app disk are not set (restart ownpanel-apps-setup)", u.TotalBytes, w.cfg.ImagesBytes)
	}
	return nil
}

// ensureProjectDir makes dir with the project, or checks the one there.
func (w *Worker) ensureProjectDir(ctx context.Context, dir string, project uint32) error {
	info, err := os.Lstat(dir)
	if err == nil && info.IsDir() {
		if p, err := w.cfg.Disk.Project(dir); err == nil && p == project {
			return nil
		}
	}
	if err == nil {
		if err := w.cfg.Runtime.RemoveTree(ctx, dir); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	return w.cfg.Disk.SetProject(dir, project)
}

func (w *Worker) emptyDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// protected checks the network limits and the app disk.
func (w *Worker) protected() *Unavailable {
	if err := w.cfg.Guard.Protected(); err != nil {
		return unavailable(apps.UnavailableNetwork, "%v", err)
	}
	if err := w.cfg.Disk.Check(w.cfg.Work); err != nil {
		return unavailable(apps.UnavailableDisk, "%v", err)
	}
	return nil
}

// resolvers reads the name servers of apps. Loopback, unspecified and
// link-local addresses are left out: those are this server's or its
// network's own. When none is left, public ones are used, which the packet
// filter lets through like any public address.
func (w *Worker) resolvers() ([]netip.Addr, error) {
	f, err := os.Open(w.cfg.Resolvers)
	if err != nil {
		return nil, fmt.Errorf("the name servers for apps are not known (%v): is ownpanel-apps-setup running?", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4<<10))
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, line := range strings.Split(string(data), "\n") {
		a, err := netip.ParseAddr(strings.TrimSpace(line))
		if err != nil || a.Zone() != "" || a.IsLoopback() || a.IsUnspecified() || a.IsLinkLocalUnicast() || a.IsMulticast() {
			continue
		}
		out = append(out, a.Unmap())
		if len(out) == 3 {
			break
		}
	}
	if len(out) == 0 {
		out = []netip.Addr{netip.MustParseAddr("9.9.9.9"), netip.MustParseAddr("1.1.1.1")}
	}
	return out, nil
}

// updateResolvers hands changed name servers to the running apps (new ones
// get them when they start).
func (w *Worker) updateResolvers(ctx context.Context) {
	addrs, err := w.resolvers()
	if err != nil {
		return
	}
	w.mu.Lock()
	same := slices.Equal(addrs, w.resolv)
	w.resolv = addrs
	var running []string
	for _, v := range w.versions {
		if v.state == apps.StateRunning {
			running = append(running, containerName(v.app, v.version))
		}
	}
	w.mu.Unlock()
	if same {
		return
	}
	w.log.Info("the name servers of apps changed", "apps", len(running))
	for _, name := range running {
		if err := w.cfg.Runtime.SetResolvers(ctx, name, addrs); err != nil {
			w.log.Warn("handing new name servers to an app", "container", name, "err", err)
		}
	}
}

func (w *Worker) poke() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// notifyLocked wakes everyone waiting for a version to change.
func (w *Worker) notifyLocked() {
	close(w.changed)
	w.changed = make(chan struct{})
}

// Reconcile compares what runs with what should and acts: it starts what
// should run and does not (after its pause, if it crashed), notes what
// ended by itself, stops what should not run, and removes containers of
// versions nobody knows. Without the packet filter it stops everything.
func (w *Worker) Reconcile(ctx context.Context) {
	w.busy.Lock()
	defer w.busy.Unlock()
	w.mu.Lock()
	ready := w.ready
	w.mu.Unlock()
	if !ready {
		return
	}
	if w.unprotected(ctx) {
		return
	}
	cs, err := w.cfg.Runtime.Containers(ctx)
	if err != nil {
		w.log.Warn("listing the apps' containers", "err", err)
		return
	}
	have := map[string]Container{}
	for _, c := range cs {
		have[c.Name] = c
	}

	w.mu.Lock()
	var todo []*version
	for _, v := range w.versions {
		todo = append(todo, v)
	}
	slices.SortFunc(todo, func(a, b *version) int {
		return strings.Compare(a.app+"/"+a.version, b.app+"/"+b.version)
	})
	known := map[string]bool{}
	for _, v := range todo {
		known[containerName(v.app, v.version)] = true
	}
	w.mu.Unlock()

	for name := range have {
		if !known[name] {
			w.stop(ctx, name)
		}
	}

	for _, v := range todo {
		// Every runtime call takes a while; the filter may be gone by now.
		if ctx.Err() != nil || w.unprotected(ctx) {
			return
		}
		w.reconcileOne(ctx, v, have)
	}
	w.healthChecks()
}

func (w *Worker) reconcileOne(ctx context.Context, v *version, have map[string]Container) {
	name := containerName(v.app, v.version)
	c, exists := have[name]
	now := w.cfg.Now()

	w.mu.Lock()
	if w.versions[key{v.app, v.version}] != v {
		w.mu.Unlock()
		return // removed meanwhile; the next pass removes its container
	}
	desired, replace, gone := v.desired, v.replace, v.gone
	held := w.heldLocked(v.app)
	// A container made from something else (an older spec, or not by this
	// service) is replaced.
	if exists && !w.cfg.Runtime.Matches(c, w.startLocked(v)) {
		replace = true
	}
	w.mu.Unlock()

	switch {
	case held && !gone:
		// Its data is being swapped (RestoreData stops it and starts it
		// again afterwards).
		if exists {
			w.stop(ctx, name)
		}
	case gone:
		// Forgotten (its port and id range free again) only once its
		// container and every process of it are gone; a stop that fails is
		// tried again on the next pass.
		if err := w.cfg.Runtime.Stop(ctx, name); err != nil {
			w.log.Warn("stopping a removed app", "container", name, "err", err)
			return
		}
		w.mu.Lock()
		delete(w.versions, key{v.app, v.version})
		w.notifyLocked()
		w.mu.Unlock()

	case desired == apps.DesiredStopped || replace:
		if exists {
			w.stop(ctx, name)
		}
		w.mu.Lock()
		v.replace = false
		if v.desired == apps.DesiredStopped {
			w.setState(v, apps.StateStopped, "")
		} else {
			w.setState(v, apps.StateStarting, "")
			v.retryAt = time.Time{}
			w.poke()
		}
		w.mu.Unlock()

	case exists && c.Running:
		w.mu.Lock()
		if v.state != apps.StateRunning {
			w.setState(v, apps.StateRunning, "")
		}
		// A version that ran long enough without a crash starts over.
		if !v.started.IsZero() && now.Sub(v.started) >= apps.RestartReset {
			v.backoff = 0
			v.crashes = nil
		}
		w.mu.Unlock()

	case exists:
		// It ended without being asked to.
		end, err := w.cfg.Runtime.Ended(ctx, name)
		if err != nil {
			end = Ended{ExitCode: -1}
		}
		w.stop(ctx, name)
		w.mu.Lock()
		msg := fmt.Sprintf("it ended with exit code %d", end.ExitCode)
		if end.OutOfMemory {
			msg = fmt.Sprintf("it used more than its %d MB of memory and was stopped", v.spec.Limits.MemoryBytes>>20)
		}
		v.exitCode, v.oom = end.ExitCode, end.OutOfMemory
		w.crashed(v, now, msg)
		w.mu.Unlock()
		w.log.Warn("an app ended by itself", "app", v.app, "version", v.version, "exit_code", end.ExitCode, "out_of_memory", end.OutOfMemory)

	default:
		w.mu.Lock()
		wait := !v.retryAt.IsZero() && now.Before(v.retryAt)
		w.mu.Unlock()
		if wait {
			return
		}
		// A database starts only once no other version of it has a
		// container left: two servers must never share its files.
		if v.spec.Engine != "" && otherContainerOf(have, v.app, v.version) {
			return
		}
		w.start(ctx, v)
	}
}

// unprotected checks the packet filter and the disk; when they are gone it
// marks apps unavailable, stops every app and starts looking for them
// again, and the pass must end.
func (w *Worker) unprotected(ctx context.Context) bool {
	p := w.protected()
	if p == nil {
		return false
	}
	w.log.Error("apps are unavailable: the limits for apps are gone; stopping every app", "reason", p.Reason, "detail", p.Detail)
	w.setDown(p)
	w.pauseAll(ctx, p)
	go w.prepareLoop(context.WithoutCancel(ctx))
	return true
}

// crashed records a crash (or a failed start) and when to try again.
func (w *Worker) crashed(v *version, now time.Time, msg string) {
	v.crashes = append(v.crashes, now)
	v.crashes = slices.DeleteFunc(v.crashes, func(t time.Time) bool { return now.Sub(t) > apps.CrashLoopWindow })
	if v.backoff == 0 {
		v.backoff = apps.RestartFirst
	} else {
		v.backoff = min(2*v.backoff, apps.RestartMax)
	}
	state := apps.StateRestarting
	if len(v.crashes) >= apps.CrashLoopCount {
		state = apps.StateCrashLoop
		v.backoff = max(v.backoff, time.Minute)
		msg += fmt.Sprintf("; it ended %d times within %d minutes", len(v.crashes), int(apps.CrashLoopWindow/time.Minute))
	}
	v.retryAt = now.Add(v.backoff)
	w.setState(v, state, msg)
}

// setState moves a version to state. msg, when not empty, becomes its
// message; the last problem stays visible after it runs again, until the
// version is stopped or run anew (resetLocked).
func (w *Worker) setState(v *version, state, msg string) {
	if v.state != state {
		v.since = w.cfg.Now()
	}
	if state != apps.StateRunning {
		clearHealthLocked(v)
	}
	v.state = state
	if msg != "" || state == apps.StateStopped {
		v.message = msg
	}
	w.notifyLocked()
}

// start makes and starts the container of a version.
func (w *Worker) start(ctx context.Context, v *version) {
	w.mu.Lock()
	slot, ok := w.slots[v.app]
	spec := v.spec
	s := w.startLocked(v)
	retry := v.state == apps.StateRestarting || v.state == apps.StateCrashLoop || v.state == apps.StateFailed
	if v.state != apps.StateStarting {
		w.setState(v, apps.StateStarting, "")
	}
	w.mu.Unlock()
	if !ok {
		return
	}

	var limit int64
	w.mu.Lock()
	d := w.data[v.app]
	if d != nil {
		limit = d.limit
	}
	w.mu.Unlock()
	err := w.ensureAppDir(ctx, v.app, slot)
	if err == nil && d == nil {
		// A version saved before apps had data (or whose data was lost
		// with the state): it gets its data now.
		w.mu.Lock()
		if _, err = w.claimDataLocked(v.app, v.spec.DataKey, v.spec.DataSince); err == nil {
			limit = w.data[v.app].limit
			err = w.saveLocked()
		}
		w.mu.Unlock()
	}
	if err == nil {
		err = w.ensureDataDir(ctx, v.app, slot, limit)
	}
	if err == nil {
		err = w.ensureSockets(ctx, v)
	}
	if err == nil {
		err = w.ensureTLS(ctx, v)
	}
	if err == nil {
		err = writeEnvFile(s.EnvFile, spec)
	}
	// Right before the start: no app starts without the filter.
	if err == nil && w.protected() != nil {
		err = unavailable(apps.UnavailableNetwork, "not started: the packet filter for apps is not in place")
	}
	if err == nil {
		err = w.cfg.Runtime.Start(ctx, s)
	}
	os.Remove(s.EnvFile)
	now := w.cfg.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.log.Warn("an app could not be started", "app", v.app, "version", v.version, "err", err)
		w.crashed(v, now, startMessage(err))
		if v.state == apps.StateRestarting {
			w.setState(v, apps.StateFailed, v.message)
		}
		return
	}
	if retry {
		v.restarts++
	}
	v.started = now
	w.setState(v, apps.StateRunning, "")
	w.resetHealthLocked(v, now)
	w.log.Info("app started", "app", v.app, "version", v.version, "port", v.hostPort)
}

// startMessage is a failed start for people. The runtime's first line of
// output is kept: it names what failed (never a variable's value, which is
// in a file).
func startMessage(err error) string {
	var u *Unavailable
	if errors.As(err, &u) {
		return u.Detail
	}
	return "it could not be started: " + err.Error()
}

// ensureAppDir makes the folder of an app with its project, and checks
// that its quota is in place.
func (w *Worker) ensureAppDir(ctx context.Context, app string, slot int) error {
	dir := w.appDir(app)
	if err := w.ensureProjectDir(ctx, dir, uint32(projectAppBase+slot)); err != nil {
		return err
	}
	u, err := w.cfg.Disk.Usage(dir)
	if err != nil {
		return err
	}
	if !sandbox.Near(u.TotalBytes, w.cfg.AppBytes) {
		return unavailable(apps.UnavailableDisk, "the disk space of the app is %d bytes instead of %d: the quotas of the app disk are not set (restart ownpanel-apps-setup)", u.TotalBytes, w.cfg.AppBytes)
	}
	return os.MkdirAll(filepath.Join(dir, "logs"), 0o700)
}

// stop stops a container; failures are logged and tried again on the next
// pass (the container is still listed then).
func (w *Worker) stop(ctx context.Context, name string) {
	if err := w.cfg.Runtime.Stop(ctx, name); err != nil {
		w.log.Warn("stopping an app", "container", name, "err", err)
	}
}

// pauseAll stops every app because the limits are gone. The versions are
// marked paused first, so nobody sees one as running while it is stopped.
func (w *Worker) pauseAll(ctx context.Context, why *Unavailable) {
	w.mu.Lock()
	for _, v := range w.versions {
		if v.desired == apps.DesiredRunning {
			v.retryAt = time.Time{}
			w.setState(v, apps.StatePaused, "stopped: "+why.Detail)
		}
	}
	w.mu.Unlock()
	cs, err := w.cfg.Runtime.Containers(ctx)
	if err != nil {
		w.log.Error("listing the apps' containers to stop them", "err", err)
	}
	var wg sync.WaitGroup
	for _, c := range cs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.stop(ctx, c.Name)
		}()
	}
	wg.Wait()
}

// shutdown lets the pass that runs finish. It stops no app: they keep
// running below the runtime unit while the service is stopped, restarted
// or replaced, and the next run adopts them. Stopping every app is
// stopping ownpanel-apps-runtime.service.
func (w *Worker) shutdown() {
	w.busy.Lock()
	defer w.busy.Unlock()
}
