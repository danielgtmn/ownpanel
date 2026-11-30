package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/apps/appdata"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

const testImage = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

// fakeRuntime keeps containers in memory.
type fakeRuntime struct {
	mu         sync.Mutex
	containers map[string]*fakeContainer
	images     map[string]bool
	sizes      map[string]int64
	// loadedFrom lists what LoadImage was given; loadErr, when set, is
	// its error (after it read the folder).
	loadedFrom []string
	loadErr    error
	starts     []Start
	envSeen    map[string]string // env file content at start, by container
	failStart  error
	// onStart runs after every start (outside the lock); guard is the
	// service's packet filter.
	onStart   func()
	guard     *fakeGuard
	stops     []string
	resolvers map[string][]netip.Addr
	removed   []string
	// removedImages lists the images RemoveImage removed.
	removedImages []string
	// badVerify: containers Verify refuses.
	badVerify map[string]bool
	// sweeps are the keep lists Sweep was called with.
	sweeps [][]string
	// prepared and swaps are the data folders given to apps and swapped.
	prepared, swaps, repaired []string
	// dropped are the folders DropData ran on; with dropGate set, DropData
	// waits for it to close first.
	dropped  []string
	dropGate chan struct{}
	// Databases (db_test.go): the owners socket folders were given to, the
	// commands run (container op), the exit of Ready, the dump Dump writes
	// and what Restore read.
	socketOwners map[string]int64
	tlsOwners    map[string]int64
	execs        []string
	readyExit    int
	dump         []byte
	dumpSize     int64 // when > 0: Dump writes this many zeros instead of dump
	dumpExit     int
	restored     []byte
	// passwordInput is the input of the last ExecPassword.
	passwordInput string
}

type fakeContainer struct {
	start   Start
	running bool
	ended   Ended
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{containers: map[string]*fakeContainer{}, images: map[string]bool{testImage: true}, envSeen: map[string]string{}, resolvers: map[string][]netip.Addr{}}
}

func (f *fakeRuntime) Check(context.Context, int) (RuntimeInfo, error) {
	return RuntimeInfo{Name: "fake 1.0", CPUs: 2, MemoryBytes: 4 << 30}, nil
}

func (f *fakeRuntime) Containers(context.Context) ([]Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Container
	for name, c := range f.containers {
		out = append(out, Container{Name: name, ID: "id-" + name, App: c.start.App, Version: c.start.Version, Spec: c.start.Spec, Running: c.running})
	}
	return out, nil
}

func (f *fakeRuntime) Start(_ context.Context, s Start) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failStart != nil {
		return f.failStart
	}
	if _, ok := f.containers[s.Name]; ok {
		return errors.New("the container exists already")
	}
	data, err := os.ReadFile(s.EnvFile)
	if err != nil {
		return err
	}
	if st, _ := os.Stat(s.EnvFile); st.Mode().Perm() != 0o600 {
		return errors.New("the variables are readable by others")
	}
	f.envSeen[s.Name] = string(data)
	f.containers[s.Name] = &fakeContainer{start: s, running: true}
	f.starts = append(f.starts, s)
	if f.onStart != nil {
		f.mu.Unlock()
		f.onStart()
		f.mu.Lock()
	}
	return nil
}

func (f *fakeRuntime) Ended(_ context.Context, name string) (Ended, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[name]
	if !ok {
		return Ended{}, errors.New("no such container")
	}
	return c.ended, nil
}

func (f *fakeRuntime) Stop(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, name)
	delete(f.containers, name)
	return nil
}

func (f *fakeRuntime) Images(context.Context) ([]apps.Image, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []apps.Image
	for id := range f.images {
		out = append(out, apps.Image{ID: id, Bytes: f.sizes[id] + 1})
	}
	return out, nil
}

func (f *fakeRuntime) HasImage(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.images[id], nil
}

func (f *fakeRuntime) PruneVolumes(context.Context) error { return nil }

func (f *fakeRuntime) Sweep(_ context.Context, keep []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweeps = append(f.sweeps, keep)
	return nil
}

func (f *fakeRuntime) Matches(c Container, s Start) bool { return c.Spec != "" && c.Spec == s.Spec }

func (f *fakeRuntime) Verify(_ context.Context, c Container, s Start) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.badVerify[c.Name] {
		return errors.New("not what it should be")
	}
	return nil
}

func (f *fakeRuntime) RemoveImage(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.containers {
		if c.start.Image == id {
			return errors.New("the image is in use")
		}
	}
	delete(f.images, id)
	f.removedImages = append(f.removedImages, id)
	return nil
}

func (f *fakeRuntime) SetResolvers(_ context.Context, name string, addrs []netip.Addr) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolvers[name] = addrs
	return nil
}

func (f *fakeRuntime) RemoveTree(_ context.Context, dir string) error {
	f.mu.Lock()
	f.removed = append(f.removed, dir)
	f.mu.Unlock()
	return os.RemoveAll(dir)
}

func (f *fakeRuntime) PrepareData(_ context.Context, dir string, idBase int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prepared = append(f.prepared, dir)
	return nil
}

func (f *fakeRuntime) PackData(_ context.Context, files, app string, _ int64, o appdata.PackOptions, w io.Writer) error {
	return appdata.Pack(w, files, app, 0, o)
}

func (f *fakeRuntime) UnpackData(_ context.Context, dir, app string, _ int64, r io.Reader) error {
	if err := os.RemoveAll(filepath.Join(dir, "restore")); err != nil {
		return err
	}
	_, err := appdata.Unpack(r, filepath.Join(dir, "restore"), app, 0, false)
	return err
}

func (f *fakeRuntime) SwapData(_ context.Context, dir string) error {
	f.mu.Lock()
	f.swaps = append(f.swaps, dir)
	running := 0
	for _, c := range f.containers {
		if c.running && c.start.DataDir == filepath.Join(dir, "files") {
			running++
		}
	}
	f.mu.Unlock()
	if running > 0 {
		return errors.New("swapped while a version runs")
	}
	return appdata.Swap(dir)
}

func (f *fakeRuntime) DropData(_ context.Context, dir string) error {
	f.mu.Lock()
	gate := f.dropGate
	f.mu.Unlock()
	if gate != nil {
		<-gate
	}
	err := appdata.Drop(dir)
	f.mu.Lock()
	f.dropped = append(f.dropped, dir)
	f.mu.Unlock()
	return err
}

func (f *fakeRuntime) RepairData(_ context.Context, dir string, _ int64) error {
	f.mu.Lock()
	f.repaired = append(f.repaired, dir)
	f.mu.Unlock()
	return nil
}

// crash ends a running container by itself.
func (f *fakeRuntime) crash(name string, e Ended) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.containers[name]; ok {
		c.running, c.ended = false, e
	}
}

func (f *fakeRuntime) running(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[name]
	return ok && c.running
}

func (f *fakeRuntime) startCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.starts)
}

// fakeDisk: every folder has the quota the configuration names.
type fakeDisk struct {
	mu       sync.Mutex
	projects map[string]uint32
	cfg      *Config
	// noQuota: root does not set the data limits.
	noQuota bool
}

// dirBytes is the size of the files below dir.
func dirBytes(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

func (d *fakeDisk) Check(string) error { return nil }
func (d *fakeDisk) SetProject(dir string, id uint32) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.projects[dir] = id
	return nil
}
func (d *fakeDisk) Project(dir string) (uint32, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.projects[dir], nil
}
func (d *fakeDisk) Usage(dir string) (sandbox.Usage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case strings.HasSuffix(dir, "/"+dirImages):
		return sandbox.Usage{TotalBytes: d.cfg.ImagesBytes, FreeBytes: d.cfg.ImagesBytes}, nil
	case strings.Contains(dir, "/"+dirApps+"/"):
		return sandbox.Usage{TotalBytes: d.cfg.AppBytes, FreeBytes: d.cfg.AppBytes}, nil
	case strings.Contains(dir, "/"+dirData+"/"):
		// As root sets it: the limit of the slot of the folder's project
		// in the limits file (unless root is "not running").
		if d.noQuota {
			return sandbox.Usage{TotalBytes: 100 << 30, FreeBytes: 99 << 30}, nil
		}
		slot := int(d.projects[dir]) - projectDataBase
		data, _ := os.ReadFile(filepath.Join(d.cfg.Work, dirState, dataQuotasFile))
		for _, line := range strings.Split(string(data), "\n") {
			var s int
			var limit int64
			if n, _ := fmt.Sscan(line, &s, &limit); n == 2 && s == slot {
				used := dirBytes(filepath.Join(dir, "files"))
				return sandbox.Usage{TotalBytes: limit, FreeBytes: limit - used, Files: 1000, FreeFiles: 990}, nil
			}
		}
		return sandbox.Usage{TotalBytes: 100 << 30, FreeBytes: 99 << 30}, nil
	}
	return sandbox.Usage{TotalBytes: 8 << 30, FreeBytes: 7 << 30}, nil
}

// healthAddrs points the health checks of a host port at a test server.
var (
	healthMu    sync.Mutex
	healthAddrs = map[int]string{}
)

var (
	disksMu sync.Mutex
	disks   = map[string]*fakeDisk{}
)

type fakeGuard struct {
	mu  sync.Mutex
	err error
}

func (g *fakeGuard) Protected() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.err
}

func (g *fakeGuard) set(err error) {
	g.mu.Lock()
	g.err = err
	g.mu.Unlock()
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type env struct {
	w     *Worker
	rt    *fakeRuntime
	guard *fakeGuard
	clock *clock
	work  string
	cfg   Config
	stop  context.CancelFunc
	done  chan struct{}
}

// publicRange is the public range of the next service a test starts
// (public_test.go); zero: none.
var publicRange [2]int

func testConfig(t *testing.T, work string) Config {
	t.Helper()
	resolv := filepath.Join(t.TempDir(), "resolvers")
	if err := os.WriteFile(resolv, []byte("192.0.2.53\n127.0.0.53\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return Config{
		Work: work, Resolvers: resolv, MaxApps: 3, AppBytes: 64 << 20, ImagesBytes: 1 << 30, DataBytes: 2 << 30,
		FirstPort: 20000, LastPort: 20004,
		FirstPublic: publicRange[0], LastPublic: publicRange[1],
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Every: 5 * time.Millisecond, StartWait: 5 * time.Second,
		HealthAddr: func(port int) string {
			healthMu.Lock()
			defer healthMu.Unlock()
			if a, ok := healthAddrs[port]; ok {
				return a
			}
			return "127.0.0.1:1" // nothing listens there
		},
	}
}

// start runs a service on work with rt (new ones when nil).
func start(t *testing.T, work string, rt *fakeRuntime) *env {
	t.Helper()
	e := startNoWait(t, work, rt)
	waitFor(t, "the service to be ready", func() bool { return e.w.Status().Available })
	return e
}

// startNoWait is start without waiting until the service is ready.
func startNoWait(t *testing.T, work string, rt *fakeRuntime) *env {
	t.Helper()
	if rt == nil {
		rt = newFakeRuntime()
	}
	cfg := testConfig(t, work)
	cl := &clock{now: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	g := &fakeGuard{}
	rt.mu.Lock()
	rt.guard = g
	rt.mu.Unlock()
	cfg.Runtime, cfg.Guard, cfg.Now = rt, g, cl.Now
	// The projects of a disk stay with it, as on a real one.
	disksMu.Lock()
	d := disks[work]
	if d == nil {
		d = &fakeDisk{projects: map[string]uint32{}}
		disks[work] = d
	}
	disksMu.Unlock()
	cfg.Disk = d
	w, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.cfg = &w.cfg
	d.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	e := &env{w: w, rt: rt, guard: g, clock: cl, work: work, cfg: cfg, stop: cancel, done: make(chan struct{})}
	go func() {
		w.Run(ctx)
		close(e.done)
	}()
	t.Cleanup(e.close)
	return e
}

func (e *env) close() {
	e.stop()
	<-e.done
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func spec() apps.Spec {
	return apps.Spec{Image: testImage, Port: 3000, Env: map[string]string{"MODE": "production"}, Secrets: map[string]string{"API_KEY": "s3cr3t-value"}}
}

func TestRunStopStartRemove(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	in, err := e.w.RunVersion(ctx, "shop", "v1", spec())
	if err != nil {
		t.Fatal(err)
	}
	if in.State != apps.StateRunning || in.Upstream != "127.0.0.1:20000" || in.Desired != apps.DesiredRunning {
		t.Fatalf("instance: %+v", in)
	}
	name := containerName("shop", "v1")
	if !e.rt.running(name) {
		t.Fatal("no container runs")
	}
	s := e.rt.starts[0]
	if s.IDBase != 1 || s.HostPort != 20000 || s.Port != 3000 || s.Limits != apps.DefaultLimits || !slices.Equal(s.Resolvers, []netip.Addr{netip.MustParseAddr("192.0.2.53")}) {
		t.Errorf("start: %+v", s)
	}
	if got := e.rt.envSeen[name]; !strings.Contains(got, "\nMODE=production\n") || !strings.Contains(got, "\nAPI_KEY=s3cr3t-value\n") {
		t.Errorf("env file: %q", got)
	}
	if _, err := os.Stat(s.EnvFile); !os.IsNotExist(err) {
		t.Error("the variables are left on disk after the start")
	}
	// The same again changes nothing.
	if _, err := e.w.RunVersion(ctx, "shop", "v1", spec()); err != nil || e.rt.startCount() != 1 {
		t.Fatalf("a second run of the same spec started again (%d starts, %v)", e.rt.startCount(), err)
	}
	// Another version of the same app shares its slot, not its port.
	in2, err := e.w.RunVersion(ctx, "shop", "v2", spec())
	if err != nil || in2.Upstream != "127.0.0.1:20001" || e.rt.starts[1].IDBase != 1 {
		t.Fatalf("second version: %+v %v", in2, err)
	}
	// Another app gets the next id range.
	if _, err := e.w.RunVersion(ctx, "blog", "1", spec()); err != nil || e.rt.starts[2].IDBase != 1+IDsPerApp {
		t.Fatalf("second app: %v, %+v", err, e.rt.starts[2])
	}

	in, err = e.w.StopVersion(ctx, "shop", "v1")
	if err != nil || in.State != apps.StateStopped || e.rt.running(name) || in.Upstream != "" {
		t.Fatalf("stop: %+v %v", in, err)
	}
	in, err = e.w.StartVersion(ctx, "shop", "v1")
	if err != nil || in.State != apps.StateRunning || !e.rt.running(name) {
		t.Fatalf("start: %+v %v", in, err)
	}

	logs := e.w.keptLogPath("shop", "v1")
	os.WriteFile(logs, []byte("x\n"), 0o600)
	os.WriteFile(e.w.rawLogPath("shop", "v1"), []byte("x\n"), 0o600)
	if err := e.w.RemoveVersion(ctx, "shop", "v1"); err != nil {
		t.Fatal(err)
	}
	if e.rt.running(name) {
		t.Error("the removed version still runs")
	}
	if _, err := os.Stat(logs); !os.IsNotExist(err) {
		t.Error("the log of a removed version is kept")
	}
	if _, err := os.Stat(e.w.rawLogPath("shop", "v1")); !os.IsNotExist(err) {
		t.Error("the raw log of a removed version is kept")
	}
	if _, err := e.w.Get("shop", "v1"); !isStatus(err, statusNotFound) {
		t.Errorf("get after remove: %v", err)
	}
	// The last version takes the app's folder and slot with it.
	if err := e.w.RemoveVersion(ctx, "shop", "v2"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.w.appDir("shop")); !os.IsNotExist(err) {
		t.Error("the folder of a removed app is kept")
	}
	// The data stays, and with it the slot, until it is removed (#147).
	e.w.mu.Lock()
	_, hasSlot := e.w.slots["shop"]
	e.w.mu.Unlock()
	if !hasSlot {
		t.Error("the slot of an app with data is gone")
	}
	if err := e.w.RemoveData(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	e.w.mu.Lock()
	_, hasSlot = e.w.slots["shop"]
	e.w.mu.Unlock()
	if hasSlot {
		t.Error("the slot of a removed app is kept")
	}
	if _, err := os.Stat(e.w.dataDir("shop")); !os.IsNotExist(err) {
		t.Error("the data of a removed app is kept")
	}
}

func isStatus(err error, status int) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.status == status
}

func TestReplaceWithNewSpec(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	s := spec()
	s.Env["MODE"] = "staging"
	in, err := e.w.RunVersion(ctx, "shop", "v1", s)
	if err != nil || in.State != apps.StateRunning {
		t.Fatalf("replace: %+v %v", in, err)
	}
	if e.rt.startCount() != 2 || !strings.Contains(e.rt.envSeen[containerName("shop", "v1")], "MODE=staging") {
		t.Fatalf("the container was not made again with the new spec (%d starts)", e.rt.startCount())
	}
}

func TestCrashRestartAndCrashLoop(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	name := containerName("shop", "v1")
	var waits []time.Duration
	for i := 1; i <= apps.CrashLoopCount; i++ {
		e.rt.crash(name, Ended{ExitCode: 3})
		waitFor(t, "the crash to be noticed", func() bool {
			in, _ := e.w.Get("shop", "v1")
			return in.State == apps.StateRestarting || in.State == apps.StateCrashLoop
		})
		in, _ := e.w.Get("shop", "v1")
		retry, _ := time.Parse(time.RFC3339, in.RetryAt)
		waits = append(waits, retry.Sub(e.clock.Now()))
		if in.ExitCode != 3 || !strings.Contains(in.Message, "exit code 3") {
			t.Errorf("crash %d: %+v", i, in)
		}
		if i < apps.CrashLoopCount && in.State != apps.StateRestarting {
			t.Errorf("crash %d: state %s", i, in.State)
		}
		if i == apps.CrashLoopCount && (in.State != apps.StateCrashLoop || !strings.Contains(in.Message, "5 times")) {
			t.Errorf("not reported as a crash loop: %+v", in)
		}
		// Not before its pause is over.
		time.Sleep(30 * time.Millisecond)
		if e.rt.running(name) {
			t.Fatalf("crash %d: started again at once", i)
		}
		e.clock.add(waits[len(waits)-1])
		waitFor(t, "the restart", func() bool {
			in, _ := e.w.Get("shop", "v1")
			return e.rt.running(name) && in.State == apps.StateRunning
		})
	}
	if !slices.Equal(waits, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, time.Minute}) {
		t.Errorf("pauses: %v", waits)
	}
	in, _ := e.w.Get("shop", "v1")
	if in.Restarts != apps.CrashLoopCount || in.State != apps.StateRunning {
		t.Errorf("after the restarts: %+v", in)
	}
	if st := e.w.Status(); st.Running != 1 {
		t.Errorf("status: %+v", st)
	}

	// Running long enough without a crash starts the pauses over.
	e.clock.add(apps.RestartReset)
	time.Sleep(30 * time.Millisecond)
	e.rt.crash(name, Ended{ExitCode: 137, OutOfMemory: true})
	waitFor(t, "the crash", func() bool { in, _ := e.w.Get("shop", "v1"); return in.State == apps.StateRestarting })
	in, _ = e.w.Get("shop", "v1")
	retry, _ := time.Parse(time.RFC3339, in.RetryAt)
	if retry.Sub(e.clock.Now()) != time.Second || !in.OutOfMemory || !strings.Contains(in.Message, "512 MB of memory") {
		t.Errorf("after a long run: %+v", in)
	}
}

func TestStartFailureIsReported(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	e.rt.failStart = errors.New("port is already allocated")
	in, err := e.w.RunVersion(context.Background(), "shop", "v1", spec())
	if err != nil {
		t.Fatal(err)
	}
	if in.State != apps.StateFailed || !strings.Contains(in.Message, "port is already allocated") || in.RetryAt == "" {
		t.Fatalf("instance: %+v", in)
	}
	if st := e.w.Status(); st.Failing != 1 {
		t.Errorf("status: %+v", st)
	}
	e.rt.mu.Lock()
	e.rt.failStart = nil
	e.rt.mu.Unlock()
	e.clock.add(time.Second)
	waitFor(t, "the retry", func() bool { return e.rt.running(containerName("shop", "v1")) })
}

func TestStateSurvivesRestart(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.RunVersion(ctx, "shop", "v2", spec()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.StopVersion(ctx, "shop", "v2"); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(work, dirState, stateFile))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v %v", st, err)
	}
	e.close()

	// A new run of the service, as after an update, a restart or a crash of
	// it: the running container is what should run, so it is adopted and
	// keeps running; nothing is made again, and v2 stays stopped.
	rt := e.rt
	starts := rt.startCount()
	e2 := start(t, work, rt)
	in, err := e2.w.Get("shop", "v1")
	if err != nil || in.State != apps.StateRunning || in.Upstream != "127.0.0.1:20000" {
		t.Fatalf("v1 after the restart: %+v %v", in, err)
	}
	time.Sleep(50 * time.Millisecond)
	if rt.startCount() != starts || slices.Contains(rt.stops, containerName("shop", "v1")) || !rt.running(containerName("shop", "v1")) {
		t.Errorf("v1 was not adopted (%d starts before, %d after, stops %v)", starts, rt.startCount(), rt.stops)
	}
	// Every process of a version but the adopted ones was ended.
	rt.mu.Lock()
	last := rt.sweeps[len(rt.sweeps)-1]
	rt.mu.Unlock()
	if !slices.Equal(last, []string{containerName("shop", "v1")}) {
		t.Errorf("swept all but %v, want only the adopted v1 kept", last)
	}
	in, err = e2.w.Get("shop", "v2")
	if err != nil || in.State != apps.StateStopped || rt.running(containerName("shop", "v2")) {
		t.Fatalf("v2 after the restart: %+v %v", in, err)
	}
	if got := rt.envSeen[containerName("shop", "v1")]; !strings.Contains(got, "API_KEY=s3cr3t-value") {
		t.Error("the variables did not survive the restart")
	}
	e2.close()

	// A container that is not what should run (another spec, as when the
	// state changed while the service was away, or one not made by the
	// service) is removed and made again.
	rt.mu.Lock()
	rt.containers[containerName("shop", "v1")].start.Spec = "something else"
	rt.containers["ownpanel-app-ghost_1"] = &fakeContainer{running: true}
	rt.mu.Unlock()
	starts = rt.startCount()
	e3 := start(t, work, rt)
	waitFor(t, "v1 to be made again", func() bool {
		in, _ := e3.w.Get("shop", "v1")
		return rt.startCount() == starts+1 && in.State == apps.StateRunning
	})
	if rt.running("ownpanel-app-ghost_1") {
		t.Error("a container nobody wants kept running")
	}
}

func TestBadStateIsNotRun(t *testing.T) {
	work := t.TempDir()
	start(t, work, nil).close() // makes the areas with their projects
	bad := `{"slots":{"shop":0,"../x":1},"versions":[
	 {"app":"shop","version":"v1","spec":{"image":"sha256:` + strings.Repeat("1", 64) + `","port":3000,"limits":{}},"desired":"running","host_port":20000},
	 {"app":"shop","version":"v2","spec":{"image":"docker.io/evil","port":3000,"limits":{}},"desired":"running","host_port":20001},
	 {"app":"shop","version":"v3","spec":{"image":"sha256:` + strings.Repeat("1", 64) + `","port":3000,"limits":{}},"desired":"running","host_port":80},
	 {"app":"other","version":"v1","spec":{"image":"sha256:` + strings.Repeat("1", 64) + `","port":3000,"limits":{}},"desired":"running","host_port":20002}]}`
	os.WriteFile(filepath.Join(work, dirState, stateFile), []byte(bad), 0o600)
	e := start(t, work, nil)
	waitFor(t, "v1", func() bool { return e.rt.running(containerName("shop", "v1")) })
	if list := e.w.List(); len(list) != 1 {
		t.Fatalf("versions: %+v", list)
	}
}

func TestFilterLostStopsEverything(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	e.guard.set(errors.New("the packet filter for apps is not active"))
	waitFor(t, "the app to be stopped", func() bool { return !e.rt.running(containerName("shop", "v1")) })
	st := e.w.Status()
	if st.Available || st.Reason != apps.UnavailableNetwork {
		t.Fatalf("status: %+v", st)
	}
	in, _ := e.w.Get("shop", "v1")
	if in.State != apps.StatePaused || in.Desired != apps.DesiredRunning {
		t.Errorf("instance: %+v", in)
	}
	if _, err := e.w.RunVersion(ctx, "shop", "v2", spec()); !isStatus(err, statusUnavailable) {
		t.Errorf("run without the filter: %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	if e.rt.running(containerName("shop", "v1")) {
		t.Fatal("an app runs without the filter")
	}
	// Back: the service recovers (the test does what the 15 s retry does).
	e.guard.set(nil)
	if err := e.w.recover(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the app to run again", func() bool { return e.rt.running(containerName("shop", "v1")) })
}

func TestRefusals(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	for _, tt := range []struct {
		app, version string
		spec         apps.Spec
		status       int
	}{
		{"Shop", "v1", spec(), statusBadRequest},
		{"shop", "v1/../x", spec(), statusBadRequest},
		{"shop", "v1", apps.Spec{Image: "docker.io/library/node:22", Port: 3000}, statusBadRequest},
		{"shop", "v1", apps.Spec{Image: testImage, Port: 0}, statusBadRequest},
		{"shop", "v1", apps.Spec{Image: testImage, Port: 3000, Env: map[string]string{"A": "line\nbreak"}}, statusBadRequest},
		{"shop", "v1", apps.Spec{Image: testImage, Port: 3000, Env: map[string]string{"1A": "x"}}, statusBadRequest},
		{"shop", "v1", apps.Spec{Image: testImage, Port: 3000, Limits: apps.Limits{MemoryBytes: 1 << 20}}, statusBadRequest},
		{"shop", "v1", apps.Spec{Image: "sha256:" + strings.Repeat("2", 64), Port: 3000}, statusNotFound},
	} {
		if _, err := e.w.RunVersion(ctx, tt.app, tt.version, tt.spec); !isStatus(err, tt.status) {
			t.Errorf("%s/%s %v: %v, want %d", tt.app, tt.version, tt.spec, err, tt.status)
		} else if strings.Contains(err.Error(), "line\nbreak") {
			t.Errorf("the error repeats a value: %v", err)
		}
	}
	// Limits above the maxima are lowered to them (half the memory).
	s := spec()
	s.Limits = apps.Limits{MemoryBytes: 64 << 30, CPUMillis: 64000}
	in, err := e.w.RunVersion(ctx, "big", "1", s)
	if err != nil || in.Limits.MemoryBytes != 2<<30 || in.Limits.CPUMillis != 2000 {
		t.Fatalf("limits: %+v %v", in.Limits, err)
	}
	// Versions per app, apps, ports.
	for i := 2; i <= apps.MaxVersionsPerApp; i++ {
		if _, err := e.w.RunVersion(ctx, "big", strings.Repeat("v", i), spec()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.w.RunVersion(ctx, "big", "one-more", spec()); !isStatus(err, statusTooMany) {
		t.Errorf("versions per app: %v", err)
	}
	// 5 ports: 4 taken by big, 1 left.
	if _, err := e.w.RunVersion(ctx, "a2", "1", spec()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.RunVersion(ctx, "a3", "1", spec()); !isStatus(err, statusTooMany) || !strings.Contains(err.Error(), "ports") {
		t.Errorf("ports: %v", err)
	}
	e2 := start(t, t.TempDir(), nil)
	for _, app := range []string{"a1", "a2", "a3"} {
		if _, err := e2.w.RunVersion(ctx, app, "1", spec()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e2.w.RunVersion(ctx, "a4", "1", spec()); !isStatus(err, statusTooMany) {
		t.Errorf("apps: %v", err)
	}
}

func TestOrphanContainersAreRemoved(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	e.rt.mu.Lock()
	e.rt.containers["ownpanel-app-ghost_1"] = &fakeContainer{running: true}
	e.rt.mu.Unlock()
	waitFor(t, "the orphan to go", func() bool { return !e.rt.running("ownpanel-app-ghost_1") })
}

func TestResolversReachRunningApps(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(e.cfg.Resolvers, []byte("198.51.100.7\n"), 0o644)
	e.w.updateResolvers(context.Background())
	e.rt.mu.Lock()
	got := e.rt.resolvers[containerName("shop", "v1")]
	e.rt.mu.Unlock()
	if !slices.Equal(got, []netip.Addr{netip.MustParseAddr("198.51.100.7")}) {
		t.Errorf("resolvers: %v", got)
	}
}

func TestHandler(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	srv := httptest.NewServer(e.w.Handler())
	defer srv.Close()
	do := func(method, path, body string) (*http.Response, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp, string(data)
	}
	body, _ := json.Marshal(spec())
	resp, text := do("PUT", "/apps/shop/v1", string(body))
	if resp.StatusCode != 200 || !strings.Contains(text, `"state":"running"`) || strings.Contains(text, "s3cr3t") {
		t.Fatalf("put: %d %s", resp.StatusCode, text)
	}
	// Unknown fields (a mount, an option of the runtime) are refused, and
	// the answer does not quote the request.
	resp, text = do("PUT", "/apps/shop/v2", `{"image":"`+testImage+`","port":1,"volumes":["/:/host"],"secrets":{"K":"s3cr3t-value"}}`)
	if resp.StatusCode != 400 || strings.Contains(text, "host") || strings.Contains(text, "s3cr3t") {
		t.Errorf("unknown field: %d %s", resp.StatusCode, text)
	}
	resp, text = do("GET", "/apps", "")
	if resp.StatusCode != 200 || !strings.Contains(text, `"upstream":"127.0.0.1:20000"`) || strings.Contains(text, "s3cr3t") || strings.Contains(text, "production") {
		t.Errorf("list: %d %s", resp.StatusCode, text)
	}
	if resp, _ = do("GET", "/apps/shop/v1/log?bytes=x", ""); resp.StatusCode != 400 {
		t.Errorf("log with a bad size: %d", resp.StatusCode)
	}
	if resp, _ = do("GET", "/apps/shop/nope/log", ""); resp.StatusCode != 404 {
		t.Errorf("log of an unknown version: %d", resp.StatusCode)
	}
	resp, text = do("GET", "/images", "")
	if resp.StatusCode != 200 || !strings.Contains(text, testImage) {
		t.Errorf("images: %d %s", resp.StatusCode, text)
	}
	if resp, _ = do("POST", "/apps/shop/v1/stop", ""); resp.StatusCode != 200 {
		t.Errorf("stop: %d", resp.StatusCode)
	}
	if resp, _ = do("DELETE", "/apps/shop/v1", ""); resp.StatusCode != 204 {
		t.Errorf("delete: %d", resp.StatusCode)
	}
	resp, text = do("GET", "/status", "")
	if resp.StatusCode != 200 || !strings.Contains(text, `"available":true`) || !strings.Contains(text, `"max_apps":3`) {
		t.Errorf("status: %d %s", resp.StatusCode, text)
	}
}

func TestClientAgainstHandler(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	sock := filepath.Join(t.TempDir(), "s.sock")
	if len(sock) > 100 {
		t.Skip("temporary path too long for a socket")
	}
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: e.w.Handler()}
	go srv.Serve(ln)
	defer srv.Close()
	c := apps.NewClient(sock)
	ctx := context.Background()
	in, err := c.Run(ctx, "shop", "v1", spec())
	if err != nil || in.State != apps.StateRunning {
		t.Fatalf("run: %+v %v", in, err)
	}
	if _, err := c.Get(ctx, "shop", "nope"); !apps.IsNotFound(err) {
		t.Errorf("get unknown: %v", err)
	}
	if _, err := c.Run(ctx, "../etc", "v1", spec()); err == nil {
		t.Error("the client sent an invalid name")
	}
	if list, err := c.List(ctx); err != nil || len(list) != 1 {
		t.Errorf("list: %v %v", list, err)
	}
	if _, err := c.Stop(ctx, "shop", "v1"); err != nil {
		t.Error(err)
	}
	if err := c.Remove(ctx, "shop", "v1"); err != nil {
		t.Error(err)
	}
	if err := c.Remove(ctx, "shop", "v1"); err != nil {
		t.Errorf("removing twice: %v", err)
	}
	st, err := c.Status(ctx)
	if err != nil || !st.Available {
		t.Errorf("status: %+v %v", st, err)
	}
}

const otherImage = "sha256:2222222222222222222222222222222222222222222222222222222222222222"

// An image no version uses any more goes, with Podman's copies of it; one
// another version still uses, and one nobody ever used, stay.
func TestImagesArePruned(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	e.rt.mu.Lock()
	e.rt.images[otherImage] = true
	e.rt.images["sha256:"+strings.Repeat("3", 64)] = true // loaded for later
	e.rt.mu.Unlock()
	ctx := context.Background()
	for _, ver := range []string{"v1", "v2"} {
		if _, err := e.w.RunVersion(ctx, "shop", ver, spec()); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.w.RemoveVersion(ctx, "shop", "v1"); err != nil {
		t.Fatal(err)
	}
	if len(e.rt.removedImages) != 0 {
		t.Fatalf("an image v2 uses was removed: %v", e.rt.removedImages)
	}
	// v2 moves to another image: the first one is used by nobody now.
	s := spec()
	s.Image = otherImage
	if _, err := e.w.RunVersion(ctx, "shop", "v2", s); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.rt.removedImages, []string{testImage}) {
		t.Errorf("removed: %v", e.rt.removedImages)
	}
	if err := e.w.RemoveVersion(ctx, "shop", "v2"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.rt.removedImages, []string{testImage, otherImage}) {
		t.Errorf("removed: %v", e.rt.removedImages)
	}
}

// The images of one app's versions must fit into its share of the images
// area (half by default), so no app can fill it for the others.
func TestImageBudgetPerApp(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	e.rt.mu.Lock()
	e.rt.images[otherImage] = true
	e.rt.sizes = map[string]int64{testImage: 300 << 20, otherImage: 300 << 20} // budget: 1 GB / 2 = 512 MB
	e.rt.mu.Unlock()
	if got := e.w.Status().AppImagesBytes; got != e.w.cfg.ImagesBytes/2 {
		t.Fatalf("default share %d, want half of %d", got, e.w.cfg.ImagesBytes)
	}
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	// Another version of the same image costs nothing more.
	if _, err := e.w.RunVersion(ctx, "shop", "v2", spec()); err != nil {
		t.Fatal(err)
	}
	s := spec()
	s.Image = otherImage
	if _, err := e.w.RunVersion(ctx, "shop", "v3", s); !isStatus(err, statusNoSpace) {
		t.Fatalf("over the budget: %v", err)
	}
	// Another app has a budget of its own.
	if _, err := e.w.RunVersion(ctx, "blog", "1", s); err != nil {
		t.Fatal(err)
	}
	// Replacing the image of the only version counts the new one only.
	if err := e.w.RemoveVersion(ctx, "shop", "v2"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.RunVersion(ctx, "shop", "v1", s); err != nil {
		t.Fatalf("replacing the image: %v", err)
	}
}

// The filter is checked before every start, not once per pass: when it
// goes away in the middle of a pass, no further app starts, and the ones
// that run are stopped (security review M1).
func TestFilterLostMidPass(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	ctx := context.Background()
	for _, app := range []string{"a1", "a2", "a3"} {
		if _, err := e.w.RunVersion(ctx, app, "1", spec()); err != nil {
			t.Fatal(err)
		}
	}
	e.close()
	// A new run of the service starts all three again (their containers
	// are gone); the filter disappears right after the first start.
	rt := newFakeRuntime()
	var once sync.Once
	rt.onStart = func() {
		once.Do(func() {
			rt.mu.Lock()
			g := rt.guard
			rt.mu.Unlock()
			g.set(errors.New("the packet filter for apps is not active"))
		})
	}
	e2 := startNoWait(t, work, rt)
	waitFor(t, "the first start", func() bool { return rt.startCount() > 0 })
	waitFor(t, "the service to notice", func() bool { return !e2.w.Status().Available })
	time.Sleep(50 * time.Millisecond)
	rt.mu.Lock()
	starts, running := len(rt.starts), len(rt.containers)
	rt.mu.Unlock()
	if starts > 1 || running != 0 {
		t.Errorf("%d apps started and %d run without the filter", starts, running)
	}
}

// A running container whose label matches but that the runtime finds not
// to be what it should be (verification) is not adopted: it is made again.
func TestUnverifiedContainerIsNotAdopted(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	e.close()
	rt := e.rt
	rt.mu.Lock()
	rt.badVerify = map[string]bool{containerName("shop", "v1"): true}
	rt.mu.Unlock()
	starts := rt.startCount()
	e2 := start(t, work, rt)
	waitFor(t, "v1 to be made again", func() bool {
		in, _ := e2.w.Get("shop", "v1")
		return rt.startCount() == starts+1 && in.State == apps.StateRunning
	})
	if !slices.Contains(rt.stops, containerName("shop", "v1")) {
		t.Error("the unverified container was not removed first")
	}
}

// A port freed by a removed version goes to another version only after
// every other port was used (#143 review M3), also after a restart.
func TestFreedPortIsNotHandedOutAgainAtOnce(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	ctx := context.Background()
	a, err := e.w.RunVersion(ctx, "acme", "v1", spec())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.w.RemoveVersion(ctx, "acme", "v1"); err != nil {
		t.Fatal(err)
	}
	e.rt.mu.Lock()
	e.rt.images[testImage] = true // pruned with the last version that used it
	e.rt.mu.Unlock()
	b, err := e.w.RunVersion(ctx, "other", "v1", spec())
	if err != nil {
		t.Fatal(err)
	}
	if a.Upstream == b.Upstream {
		t.Fatalf("the freed port %s went to another app at once", a.Upstream)
	}
	e.close()
	e2 := start(t, work, e.rt)
	e.rt.mu.Lock()
	e.rt.images[testImage] = true // pruned with the last version that used it
	e.rt.mu.Unlock()
	c, err := e2.w.RunVersion(ctx, "third", "v1", spec())
	if err != nil {
		t.Fatal(err)
	}
	if c.Upstream == a.Upstream || c.Upstream == b.Upstream {
		t.Fatalf("after a restart: %s (had %s and %s)", c.Upstream, a.Upstream, b.Upstream)
	}
}
