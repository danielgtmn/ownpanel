package panel

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// fakeAppControl is an app service with versions in memory.
type fakeAppControl struct {
	fakeApps
	mu        sync.Mutex
	instances []apps.Instance
	log       string
	listErr   error
	calls     []string
	follow    func(line func(at, text string) error) error
	startErr  error
}

func (f *fakeAppControl) call(c string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

func (f *fakeAppControl) List(context.Context) ([]apps.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]apps.Instance(nil), f.instances...), f.listErr
}

func (f *fakeAppControl) set(app, version string, change func(*apps.Instance)) (apps.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.instances {
		if f.instances[i].App == app && f.instances[i].Version == version {
			change(&f.instances[i])
			return f.instances[i], nil
		}
	}
	return apps.Instance{}, &apps.Error{Status: 404, Message: "there is no such version"}
}

func (f *fakeAppControl) Stop(_ context.Context, app, version string) (apps.Instance, error) {
	f.call("stop " + app + "/" + version)
	return f.set(app, version, func(in *apps.Instance) { in.State, in.Desired = apps.StateStopped, apps.DesiredStopped })
}

func (f *fakeAppControl) Start(_ context.Context, app, version string) (apps.Instance, error) {
	f.call("start " + app + "/" + version)
	if f.startErr != nil {
		return apps.Instance{}, f.startErr
	}
	return f.set(app, version, func(in *apps.Instance) { in.State, in.Desired = apps.StateRunning, apps.DesiredRunning })
}

func (f *fakeAppControl) Log(_ context.Context, app, version string, bytes int) (string, error) {
	f.call("log " + app + "/" + version)
	return f.log, nil
}

func (f *fakeAppControl) FollowLog(_ context.Context, app, version string, _ int, line func(at, text string) error) error {
	f.call("follow " + app + "/" + version)
	f.mu.Lock()
	follow := f.follow
	f.mu.Unlock()
	if follow != nil {
		return follow(line)
	}
	return nil
}

func appWorld(t *testing.T) (world, *fakeAppControl) {
	t.Helper()
	w := newWorld(t)
	fa := &fakeAppControl{instances: []apps.Instance{
		{App: "bobsite", Version: "0-older", State: apps.StateStopped, Desired: apps.DesiredStopped, Limits: apps.DefaultLimits},
		{App: "bobsite", Version: w.release, State: apps.StateRunning, Desired: apps.DesiredRunning, Since: "2026-11-28T12:00:00Z",
			Limits: apps.DefaultLimits, Usage: &apps.Usage{MemoryBytes: 100 << 20, CPUMillis: 250, Processes: 12, At: "2026-11-28T12:00:05Z"}},
		{App: "rootsite", Version: "v1", State: apps.StateCrashLoop, Desired: apps.DesiredRunning, Restarts: 7, ExitCode: 1,
			Message: "it ended\nwith \x1b[31mexit code 1", Health: "bogus", Limits: apps.DefaultLimits},
		{App: "orphan", Version: "v1", State: "<script>", Desired: apps.DesiredRunning},
		{App: "Bad Name", Version: "v1", State: apps.StateRunning},
	}}
	fa.st.Available = true
	w.svc.apps = fa
	return w, fa
}

func TestSiteAppStatus(t *testing.T) {
	w, fa := appWorld(t)
	ctx := context.Background()
	app, err := w.svc.SiteApp(ctx, bob, "bobsite")
	if err != nil {
		t.Fatal(err)
	}
	if len(app.Versions) != 2 || app.Versions[0].Version != w.release || !app.Versions[0].Live || app.Versions[1].Live || !app.Versions[1].Stopped {
		t.Fatalf("versions: %+v", app.Versions)
	}
	live := app.Versions[0]
	if live.State != apps.StateRunning || live.Usage == nil || live.Usage.MemoryBytes != 100<<20 || live.Limits.MemoryBytes != apps.DefaultLimits.MemoryBytes {
		t.Errorf("live: %+v", live)
	}
	if app.Versions[1].Usage != nil {
		t.Error("a stopped version has a usage")
	}

	root, err := w.svc.SiteApp(ctx, admin, "rootsite")
	if err != nil {
		t.Fatal(err)
	}
	if v := root.Versions[0]; v.Message != "it ended with exit code 1" && strings.ContainsAny(v.Message, "\x1b\n") || v.Health != "" || v.Restarts != 7 {
		t.Errorf("untrusted fields: %+v", v)
	}

	// A static site, a site of someone else and a missing one look alike.
	for _, c := range []struct {
		a    Actor
		site string
	}{{bob, "bobother"}, {bob, "rootsite"}, {bob, "missing"}, {bobLimited, "bobother"}} {
		if _, err := w.svc.SiteApp(ctx, c.a, c.site); KindOf(err) != NotFound {
			t.Errorf("%s on %s: %v", c.a.Name, c.site, err)
		}
	}
	if _, err := w.svc.SiteApp(ctx, nobody, "bobsite"); KindOf(err) != Unauthenticated {
		t.Errorf("nobody: %v", err)
	}
	// The service does not answer: no app to show.
	fa.listErr = errors.New("connection refused")
	if _, err := w.svc.SiteApp(ctx, bob, "bobsite"); KindOf(err) != NotFound {
		t.Errorf("service down: %v", err)
	}
	// Without an app service at all.
	w.svc.apps = &fakeApps{}
	if _, err := w.svc.SiteApp(ctx, bob, "bobsite"); KindOf(err) != NotFound {
		t.Errorf("no app control: %v", err)
	}
	w.svc.apps = nil
	if _, err := w.svc.SiteApp(ctx, bob, "bobsite"); KindOf(err) != NotFound {
		t.Errorf("no app service: %v", err)
	}
}

func TestRestartAndStopApp(t *testing.T) {
	w, fa := appWorld(t)
	ctx := context.Background()
	for _, a := range []Actor{bobRead, rootRead} {
		if _, err := w.svc.RestartApp(ctx, a, "bobsite", ""); KindOf(err) != Forbidden {
			t.Errorf("read-only restart: %v", err)
		}
		if _, err := w.svc.StopApp(ctx, a, "bobsite", ""); KindOf(err) != Forbidden {
			t.Errorf("read-only stop: %v", err)
		}
	}
	if _, err := w.svc.StopApp(ctx, bob, "rootsite", ""); KindOf(err) != NotFound {
		t.Errorf("stop of someone else's app: %v", err)
	}
	if _, err := w.svc.RestartApp(ctx, bob, "bobother", ""); KindOf(err) != NotFound {
		t.Errorf("restart of a static site: %v", err)
	}
	if _, err := w.svc.StopApp(ctx, bob, "bobsite", "nope"); KindOf(err) != NotFound {
		t.Errorf("unknown version: %v", err)
	}
	if len(fa.calls) != 0 {
		t.Fatalf("the service was asked: %v", fa.calls)
	}

	v, err := w.svc.StopApp(ctx, bob, "bobsite", "")
	if err != nil || v.State != apps.StateStopped || !v.Stopped || v.Version != w.release {
		t.Fatalf("stop: %+v %v", v, err)
	}
	// A stopped version is started, without stopping it first.
	v, err = w.svc.RestartApp(ctx, bobLimited, "bobsite", w.release)
	if err != nil || v.State != apps.StateRunning {
		t.Fatalf("start: %+v %v", v, err)
	}
	// A running one is stopped and started.
	if _, err := w.svc.RestartApp(ctx, admin, "bobsite", ""); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop bobsite/" + w.release, "start bobsite/" + w.release, "stop bobsite/" + w.release, "start bobsite/" + w.release}
	if strings.Join(fa.calls, ",") != strings.Join(want, ",") {
		t.Errorf("calls: %v", fa.calls)
	}
	acts, _ := w.svc.store.Activities(ctx, 10)
	n := 0
	for _, a := range acts {
		if a.Action == "app.start" || a.Action == "app.stop" {
			n++
		}
	}
	if n != 4 {
		t.Errorf("%d activity entries, want 4 (stop; start; stop and start)", n)
	}
}

func TestSiteAppLog(t *testing.T) {
	w, fa := appWorld(t)
	ctx := context.Background()
	fa.log = "2026-11-28T12:00:00Z hello\n" +
		"not a line\n" +
		"2026-11-28T12:00:01Z \x1b[31mred\x1b[0m \xff\n" +
		"2026-11-28T12:00:02Z " + strings.Repeat("x", 3*apps.MaxLogLine) + "\n"
	log, err := w.svc.SiteAppLog(ctx, bobRead, "bobsite", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if log.Version != w.release || len(log.Lines) != 3 || log.Lines[0].Text != "hello" || log.Lines[1].Text != "red �" ||
		len(log.Lines[2].Text) > apps.MaxLogLine || log.Lines[0].Time != "2026-11-28T12:00:00Z" {
		t.Errorf("log: %+v", log.Lines[:2])
	}
	if _, err := w.svc.SiteAppLog(ctx, bob, "rootsite", "", 0); KindOf(err) != NotFound {
		t.Errorf("someone else's log: %v", err)
	}
	if appLogBytes(0) != DefaultAppLogBytes || appLogBytes(10<<20) != MaxAppLogBytes || appLogBytes(100) != 100 {
		t.Error("log bytes not bounded")
	}
}

func TestFollowSiteAppLog(t *testing.T) {
	w, fa := appWorld(t)
	ctx := context.Background()
	fa.follow = func(line func(at, text string) error) error {
		if err := line("2026-11-28T12:00:00Z", "one"); err != nil {
			return err
		}
		return line("2026-11-28T12:00:01Z", "two")
	}
	var got []AppLogLine
	var version string
	err := w.svc.FollowSiteAppLog(ctx, bob, "bobsite", "", 0, func(v string) { version = v }, func(l AppLogLine) error {
		got = append(got, l)
		return nil
	})
	if err != nil || version != w.release || len(got) != 2 || got[1].Text != "two" {
		t.Fatalf("follow: %v %q %+v", err, version, got)
	}
	if err := w.svc.FollowSiteAppLog(ctx, bob, "rootsite", "", 0, func(string) {}, func(AppLogLine) error { return nil }); KindOf(err) != NotFound {
		t.Errorf("someone else's live log: %v", err)
	}

	// Open live logs are limited per person.
	block := make(chan struct{})
	opened := make(chan struct{}, MaxAppLogStreamsPerUser)
	fa.mu.Lock()
	fa.follow = func(func(at, text string) error) error {
		opened <- struct{}{}
		<-block
		return nil
	}
	fa.mu.Unlock()
	var wg sync.WaitGroup
	for range MaxAppLogStreamsPerUser {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = w.svc.FollowSiteAppLog(ctx, bob, "bobsite", "", 0, func(string) {}, func(AppLogLine) error { return nil })
		}()
	}
	for range MaxAppLogStreamsPerUser {
		<-opened
	}
	if err := w.svc.FollowSiteAppLog(ctx, bob, "bobsite", "", 0, func(string) {}, func(AppLogLine) error { return nil }); KindOf(err) != Throttled {
		t.Errorf("one live log too many: %v", err)
	}
	close(block)
	wg.Wait()
	fa.mu.Lock()
	fa.follow = nil
	fa.mu.Unlock()
	if err := w.svc.FollowSiteAppLog(ctx, bob, "bobsite", "", 0, func(string) {}, func(AppLogLine) error { return nil }); err != nil {
		t.Errorf("after the others closed: %v", err)
	}
}

func TestAppsOverview(t *testing.T) {
	w, fa := appWorld(t)
	ctx := context.Background()
	for _, a := range []Actor{bob, rootRead, rootLimited} {
		if _, err := w.svc.AppsOverview(ctx, a); KindOf(err) != Forbidden {
			t.Errorf("%s: %v", a.Via, err)
		}
	}
	list, err := w.svc.AppsOverview(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Site != "bobsite" || list[0].Owner != "bob" || !list[0].Known || len(list[0].Versions) != 2 ||
		list[1].Site != "orphan" || list[1].Known || list[1].Versions[0].State != "unknown" || list[2].Site != "rootsite" {
		t.Errorf("overview: %+v", list)
	}
	fa.listErr = errors.New("connection refused")
	if _, err := w.svc.AppsOverview(ctx, admin); KindOf(err) != Unavailable {
		t.Errorf("service down: %v", err)
	}
	w.svc.apps = nil
	if list, err := w.svc.AppsOverview(ctx, admin); err != nil || len(list) != 0 {
		t.Errorf("no app service: %v %v", list, err)
	}
}

// A restart never leaves an app stopped without saying so (review M2):
// while apps cannot start, nothing is stopped; when the start fails after
// the stop, the stop is in the activity log and the error says so.
func TestRestartAppThatCannotStart(t *testing.T) {
	w, fa := appWorld(t)
	ctx := context.Background()
	fa.st.Available = false
	if _, err := w.svc.RestartApp(ctx, bob, "bobsite", ""); KindOf(err) != Unavailable {
		t.Fatalf("unavailable: %v", err)
	}
	if len(fa.calls) != 0 {
		t.Fatalf("the app was touched while apps are unavailable: %v", fa.calls)
	}
	fa.st.Available = true
	fa.startErr = &apps.Error{Status: 503, Message: "apps are unavailable on this server"}
	_, err := w.svc.RestartApp(ctx, bob, "bobsite", "")
	if KindOf(err) != Unavailable || !strings.Contains(err.Error(), "stopped but could not be started again") {
		t.Fatalf("start failed: %v", err)
	}
	acts, _ := w.svc.store.Activities(ctx, 10)
	if len(acts) == 0 || acts[0].Action != "app.stop" || acts[0].Target != "bobsite" {
		t.Errorf("the stop is not in the activity log: %+v", acts)
	}
}

// A stop is recorded even when the caller went away meanwhile (review M2b).
func TestStopAppRecordedWhenCallerLeaves(t *testing.T) {
	w, _ := appWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	w.svc.apps.(*fakeAppControl).follow = nil
	stopper := &cancelOnStop{fakeAppControl: w.svc.apps.(*fakeAppControl), cancel: cancel}
	w.svc.apps = stopper
	if _, err := w.svc.StopApp(ctx, bob, "bobsite", ""); err != nil {
		t.Fatal(err)
	}
	acts, _ := w.svc.store.Activities(context.Background(), 10)
	if len(acts) == 0 || acts[0].Action != "app.stop" {
		t.Errorf("the stop is not in the activity log: %+v", acts)
	}
}

// cancelOnStop cancels the caller's request while the service stops the
// app, and fails if the context it got is cancelled too.
type cancelOnStop struct {
	*fakeAppControl
	cancel context.CancelFunc
}

func (c *cancelOnStop) Stop(ctx context.Context, app, version string) (apps.Instance, error) {
	c.cancel()
	if ctx.Err() != nil {
		return apps.Instance{}, ctx.Err()
	}
	return c.fakeAppControl.Stop(ctx, app, version)
}

// A live log ends when its reader loses access meanwhile (review L5).
func TestFollowSiteAppLogEndsWhenAccessEnds(t *testing.T) {
	w, fa := appWorld(t)
	ctx := context.Background()
	old := appLogRecheck
	appLogRecheck = 20 * time.Millisecond
	t.Cleanup(func() { appLogRecheck = old })
	tok, err := w.svc.CreateToken(ctx, bob, "live", "read", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := w.svc.TokenActor(ctx, tok.Secret)
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan struct{})
	stream := &blockingFollow{fakeAppControl: fa, opened: opened}
	w.svc.apps = stream
	done := make(chan error, 1)
	go func() {
		done <- w.svc.FollowSiteAppLog(ctx, reader, "bobsite", "", 0, func(string) {}, func(AppLogLine) error { return nil })
	}()
	<-opened
	select {
	case err := <-done:
		t.Fatalf("ended while access still holds: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := w.svc.store.DeleteToken(ctx, bob.UserID, tok.Token.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if KindOf(err) != NotFound {
			t.Errorf("end: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the live log goes on after the token was deleted")
	}
}

// blockingFollow follows until its context ends.
type blockingFollow struct {
	*fakeAppControl
	opened chan struct{}
}

func (b *blockingFollow) FollowLog(ctx context.Context, _, _ string, _ int, _ func(at, text string) error) error {
	close(b.opened)
	<-ctx.Done()
	return nil
}

// The output of a version that could not be made live is read from what
// the app service kept of it, also when the app runs no version at all.
func TestSiteAppLogOfFailedVersion(t *testing.T) {
	w, fa := appWorld(t)
	ctx := context.Background()
	for name, owner := range map[string]string{"bobapp": bob.UserID, "rootapp": admin.UserID} {
		if _, err := w.svc.store.CreateAppSite(ctx, name, nil, owner, store.SiteApp{}, 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []store.AppVersion{
		{Site: "rootapp", Version: "v-failed", State: store.AppVersionFailed},
		{Site: "bobapp", Version: "v-failed", State: store.AppVersionFailed},
		{Site: "bobapp", Version: "v-ready", State: store.AppVersionReady},
	} {
		if err := w.svc.store.AddAppVersion(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	fa.log = "2026-11-28T12:00:00Z cannot open the database\n"
	log, err := w.svc.SiteAppLog(ctx, bobRead, "bobapp", "v-failed", 0)
	if err != nil {
		t.Fatal(err)
	}
	if log.Site != "bobapp" || log.Version != "v-failed" || len(log.Lines) != 1 || log.Lines[0].Text != "cannot open the database" {
		t.Errorf("%+v", log)
	}
	for _, c := range []struct {
		a       Actor
		site, v string
	}{{bob, "bobapp", "v-ready"}, {bob, "bobapp", "v-missing"}, {bob, "bobapp", ""}, {bob, "rootapp", "v-failed"}} {
		if _, err := w.svc.SiteAppLog(ctx, c.a, c.site, c.v, 0); KindOf(err) != NotFound {
			t.Errorf("%s %s: %v", c.site, c.v, err)
		}
	}
}
