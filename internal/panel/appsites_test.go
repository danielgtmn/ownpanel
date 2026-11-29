package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/appimage"
	"github.com/danielgtmn/ownpanel/internal/appimage/appimagetest"
	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/build/buildtest"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// fakeRunner is an app service that runs versions in memory. behave says
// how a version does once run: "healthy" (the default), "unhealthy" or
// "crash".
type fakeRunner struct {
	mu        sync.Mutex
	instances map[string]*apps.Instance
	kept      map[string]string // app/version → image
	sizes     map[string]int64  // image → bytes
	behave    map[string]string // version → behaviour
	budget    int64
	down      bool
	nextPort  int
	calls     []string
	// failRun makes Run fail while the rest answers.
	failRun bool
	// onLoad runs after an image was kept, before LoadImage answers.
	onLoad func(app, version string)
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{instances: map[string]*apps.Instance{}, kept: map[string]string{}, sizes: map[string]int64{},
		behave: map[string]string{}, nextPort: 20000}
}

var errDown = errors.New("app service: connection refused")

func (f *fakeRunner) call(c string) {
	f.calls = append(f.calls, c)
}

func (f *fakeRunner) Status(context.Context) (apps.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return apps.Status{}, errDown
	}
	return apps.Status{Available: true, AppImagesBytes: f.budget}, nil
}

func (f *fakeRunner) List(context.Context) ([]apps.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errDown
	}
	var out []apps.Instance
	for _, in := range f.instances {
		out = append(out, *in)
	}
	return out, nil
}

func (f *fakeRunner) Images(context.Context) ([]apps.Image, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errDown
	}
	by := map[string][]string{}
	for k, id := range f.kept {
		by[id] = append(by[id], k)
	}
	var out []apps.Image
	for id, n := range f.sizes {
		out = append(out, apps.Image{ID: id, Bytes: n, Kept: by[id]})
	}
	return out, nil
}

func (f *fakeRunner) LoadImage(_ context.Context, app, version string, r io.Reader) (apps.Image, error) {
	info, err := appimage.Copy(io.Discard, r, appimage.Limits{MaxBytes: apps.MaxImageArchiveBytes, MaxLayers: apps.MaxImageLayers})
	if err != nil {
		return apps.Image{}, &apps.Error{Status: http.StatusBadRequest, Message: err.Error()}
	}
	f.mu.Lock()
	f.call("load " + app + "/" + version)
	f.kept[app+"/"+version] = info.ID
	f.sizes[info.ID] = info.Bytes
	onLoad := f.onLoad
	f.mu.Unlock()
	if onLoad != nil {
		onLoad(app, version)
	}
	return apps.Image{ID: info.ID, Bytes: info.Bytes, Kept: []string{app + "/" + version}}, nil
}

func (f *fakeRunner) Run(_ context.Context, app, version string, spec apps.Spec) (apps.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down || f.failRun {
		return apps.Instance{}, errDown
	}
	f.call("run " + app + "/" + version)
	k := app + "/" + version
	if in := f.instances[k]; in != nil && in.Desired == apps.DesiredRunning {
		return *in, nil
	}
	in := &apps.Instance{App: app, Version: version, Image: spec.Image, Port: spec.Port, Desired: apps.DesiredRunning,
		State: apps.StateRunning, Upstream: fmt.Sprintf("127.0.0.1:%d", f.nextPort)}
	f.nextPort++
	switch f.behave[version] {
	case "unhealthy":
		in.Health, in.HealthMessage = apps.HealthUnhealthy, "the answer was 500"
	case "crash":
		in.State, in.Upstream, in.Message = apps.StateCrashLoop, "", "it ended with exit code 1"
	default:
		in.Health = apps.HealthHealthy
	}
	f.instances[k] = in
	return *in, nil
}

func (f *fakeRunner) Get(_ context.Context, app, version string) (apps.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return apps.Instance{}, errDown
	}
	in := f.instances[app+"/"+version]
	if in == nil {
		return apps.Instance{}, &apps.Error{Status: 404, Message: "unknown version"}
	}
	return *in, nil
}

func (f *fakeRunner) Forget(_ context.Context, app, version string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("forget " + app + "/" + version)
	delete(f.instances, app+"/"+version)
	return nil
}

func (f *fakeRunner) Remove(_ context.Context, app, version string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("remove " + app + "/" + version)
	delete(f.instances, app+"/"+version)
	delete(f.kept, app+"/"+version)
	return nil
}

func (f *fakeRunner) running(app, version string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	in := f.instances[app+"/"+version]
	return in != nil && in.State == apps.StateRunning
}

func (f *fakeRunner) keeps(app, version string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.kept[app+"/"+version]
	return ok
}

// appSiteService is a panel with a build service that builds images, an
// app service, and the app site "acme" of the admin.
func appSiteService(t *testing.T) (*Service, *fakeRunner, *fakeWeb) {
	t.Helper()
	oldDrain, oldPoll := appDrain, appPoll
	appDrain, appPoll = 30*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { appDrain, appPoll = oldDrain, oldPoll })
	svc, web, _ := newService(t)
	fake := buildtest.Start(t)
	svc.builds = fake.Client()
	svc.build.poll = 5 * time.Millisecond
	archive, id := appimagetest.Archive(appimagetest.Image{Ports: []int{3000}})
	fake.Result = func(spec build.Spec) buildtest.Result {
		return buildtest.Result{Image: archive, ImageID: id, Recipe: build.RecipeDockerfile, Log: "built\n"}
	}
	runner := newFakeRunner()
	svc.apps = runner
	if _, err := svc.CreateAppSite(context.Background(), admin, "acme", []string{"acme.example.com"}, AppSettings{HealthTimeoutSeconds: 5}); err != nil {
		t.Fatal(err)
	}
	return svc, runner, web
}

func buildApp(t *testing.T, svc *Service, live bool) (string, error) {
	t.Helper()
	res, err := svc.BuildSite(context.Background(), admin, BuildRequest{Site: "acme", Tree: source(), Settings: settings, Live: live})
	if res.AppImage == nil {
		t.Fatalf("no image: %+v %v", res, err)
	}
	return res.AppImage.Version, err
}

func appConfig(web *fakeWeb) string {
	web.mu.Lock()
	defer web.mu.Unlock()
	return web.cfgs[len(web.cfgs)-1]
}

func TestCreateAppSite(t *testing.T) {
	svc, web, _ := newService(t)
	ctx := context.Background()
	addUser(t, svc, "bob", store.RoleMember)
	// No app service: not offered, not created.
	if ok, _ := svc.AppsOffered(ctx, bob); ok {
		t.Fatal("offered without an app service")
	}
	if _, err := svc.CreateAppSite(ctx, bob, "shop", nil, AppSettings{}); KindOf(err) != Unavailable {
		t.Fatalf("without apps: %v", err)
	}
	svc.builds = buildtest.Start(t).Client()
	runner := newFakeRunner()
	svc.apps = runner
	if ok, _ := svc.AppsOffered(ctx, bob); !ok {
		t.Fatal("not offered")
	}
	if _, err := svc.AppsOffered(ctx, Actor{}); KindOf(err) != Unauthenticated {
		t.Fatalf("anonymous: %v", err)
	}
	for _, bad := range []AppSettings{{HealthPath: "health"}, {HealthTimeoutSeconds: 1}, {HealthTimeoutSeconds: 601}, {Preset: "rails"}, {Dockerfile: "../Dockerfile"}, {Dockerfile: "apps/web/package.json"}} {
		if _, err := svc.CreateAppSite(ctx, bob, "shop", nil, bad); KindOf(err) != Invalid {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if _, err := svc.CreateAppSite(ctx, Actor{UserID: "2", Name: "bob", Via: ViaToken, ReadOnly: true}, "shop", nil, AppSettings{}); KindOf(err) != Forbidden {
		t.Errorf("read-only token: %v", err)
	}
	site, err := svc.CreateAppSite(ctx, bob, "shop", []string{"shop.example.com"}, AppSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if site.Kind != "app" || site.App == nil || site.App.HealthPath != "/" || site.App.HealthTimeoutSeconds != DefaultAppHealthTimeout {
		t.Fatalf("%+v", site)
	}
	// No live version yet: the domain answers that there is no content.
	if cfg := appConfig(web); !strings.Contains(cfg, "shop.example.com") || !strings.Contains(cfg, "no content yet") {
		t.Errorf("config %s", cfg)
	}
	// The name is taken, by an app or a static site.
	if _, err := svc.CreateAppSite(ctx, bob, "shop", nil, AppSettings{}); KindOf(err) != Conflict {
		t.Errorf("twice: %v", err)
	}
	// Others see nothing of it.
	if _, err := svc.SetSiteAppSettings(ctx, Actor{UserID: "3", Name: "eve", Via: ViaSession}, "shop", AppSettingsInput{}); KindOf(err) != NotFound {
		t.Errorf("other user: %v", err)
	}
	if _, err := svc.MakeLive(ctx, Actor{UserID: "3", Name: "eve", Via: ViaSession}, "shop", ""); KindOf(err) != NotFound {
		t.Errorf("other user make live: %v", err)
	}
	// Files are not uploaded to an app.
	if _, err := svc.Publish(ctx, bob, "shop", tarGz(t, map[string]string{"index.html": "x"})); KindOf(err) != Conflict {
		t.Errorf("publish files: %v", err)
	}
	// Static sites have no app settings.
	if _, err := svc.SaveSite(ctx, bob, "blog", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetSiteAppSettings(ctx, bob, "blog", AppSettingsInput{}); KindOf(err) != NotFound {
		t.Errorf("static: %v", err)
	}
	got, err := svc.SetSiteAppSettings(ctx, bob, "shop", AppSettingsInput{HealthPath: "/health", HealthTimeoutSeconds: 30, Preset: "astro", Dockerfile: ptr("./apps/web/Dockerfile")})
	if err != nil || got.App.HealthPath != "/health" || got.App.Preset != "astro" || got.App.Dockerfile != "apps/web/Dockerfile" {
		t.Fatalf("settings: %+v %v", got.App, err)
	}
	if _, err := svc.SetSiteAppSettings(ctx, bob, "shop", AppSettingsInput{Dockerfile: ptr("/etc/Dockerfile")}); KindOf(err) != Invalid {
		t.Errorf("bad Dockerfile: %v", err)
	}
	// Left out, the chosen Dockerfile stays; empty looks for one again.
	got, err = svc.SetSiteAppSettings(ctx, bob, "shop", AppSettingsInput{HealthPath: "/ready"})
	if err != nil || got.App.Dockerfile != "apps/web/Dockerfile" || got.App.HealthPath != "/ready" {
		t.Fatalf("kept: %+v %v", got.App, err)
	}
	got, err = svc.SetSiteAppSettings(ctx, bob, "shop", AppSettingsInput{Dockerfile: ptr("")})
	if err != nil || got.App.Dockerfile != "" {
		t.Fatalf("cleared: %+v %v", got.App, err)
	}
	// Existing static sites stay static.
	b, _ := svc.Site(ctx, bob, "blog")
	if b.Kind != "static" || b.App != nil {
		t.Errorf("static site: %+v", b)
	}
}

func TestAppSwitch(t *testing.T) {
	svc, runner, web := appSiteService(t)
	ctx := context.Background()

	v1, err := buildApp(t, svc, true)
	if err != nil {
		t.Fatal(err)
	}
	if cur := svc.deploys.Current("acme"); cur != v1 {
		t.Fatalf("live %q, want %q", cur, v1)
	}
	row, _ := svc.store.AppVersion(ctx, "acme", v1)
	if row.Port != appDefaultPort || row.Upstream == "" || row.State != store.AppVersionReady {
		t.Fatalf("row %+v", row)
	}
	if cfg := appConfig(web); !strings.Contains(cfg, `"dial":"`+row.Upstream+`"`) {
		t.Fatalf("config does not reach v1: %s", cfg)
	}
	loaded := web.count()

	v2, err := buildApp(t, svc, true)
	if err != nil {
		t.Fatal(err)
	}
	row2, _ := svc.store.AppVersion(ctx, "acme", v2)
	if svc.deploys.Current("acme") != v2 || !strings.Contains(appConfig(web), row2.Upstream) {
		t.Fatal("not switched to v2")
	}
	// Every config loaded since v1 went live reaches a running version.
	web.mu.Lock()
	for _, cfg := range web.cfgs[loaded-1:] {
		if !strings.Contains(cfg, row.Upstream) && !strings.Contains(cfg, row2.Upstream) {
			t.Errorf("a config without the app: %s", cfg)
		}
	}
	web.mu.Unlock()
	// The old version drains, then goes; its image stays.
	if !runner.running("acme", v1) {
		t.Fatal("v1 stopped before it drained")
	}
	waitFor(t, func() bool { return !runner.running("acme", v1) })
	if !runner.keeps("acme", v1) {
		t.Fatal("v1's image is gone")
	}

	// Going back starts the kept image.
	site, err := svc.MakeLive(ctx, admin, "acme", "")
	if err != nil {
		t.Fatal(err)
	}
	if site.Current != v1 || !runner.running("acme", v1) {
		t.Fatalf("went back to %q", site.Current)
	}
	waitFor(t, func() bool { return !runner.running("acme", v2) })

	// A version that never answers: the live one keeps serving.
	runner.behave = map[string]string{}
	v3, err := buildApp(t, svc, false)
	if err != nil {
		t.Fatal(err)
	}
	runner.behave[v3] = "crash"
	before := web.count()
	_, err = svc.MakeLive(ctx, admin, "acme", v3)
	if KindOf(err) != Conflict || CodeOf(err) != CodeAppUnhealthy || !strings.Contains(err.Error(), "keeps serving") {
		t.Fatalf("crashing version: %v", err)
	}
	if svc.deploys.Current("acme") != v1 || !runner.running("acme", v1) || runner.running("acme", v3) || web.count() != before {
		t.Fatal("the live version was touched")
	}
	row3, _ := svc.store.AppVersion(ctx, "acme", v3)
	if row3.State != store.AppVersionFailed || !strings.Contains(row3.Message, "exit code 1") {
		t.Errorf("v3 %+v", row3)
	}
	view, _ := svc.Site(ctx, admin, "acme")
	for _, v := range view.Versions {
		if v.ID == v3 && (v.App == nil || v.App.State != store.AppVersionFailed) {
			t.Errorf("view of v3 %+v", v.App)
		}
	}

	// Unhealthy until the time is up.
	v4, _ := buildApp(t, svc, false)
	runner.behave[v4] = "unhealthy"
	start := time.Now()
	_, err = svc.MakeLive(ctx, admin, "acme", v4)
	if CodeOf(err) != CodeAppUnhealthy || !strings.Contains(err.Error(), "the answer was 500") || time.Since(start) < 5*time.Second {
		t.Fatalf("unhealthy: %v after %v", err, time.Since(start))
	}
	if svc.deploys.Current("acme") != v1 || !runner.running("acme", v1) {
		t.Fatal("the live version was touched")
	}

	// The web server refuses the new config: back to the old one.
	runner.behave[v4] = ""
	web.mu.Lock()
	web.fail = errors.New("caddy said no")
	web.mu.Unlock()
	if _, err := svc.MakeLive(ctx, admin, "acme", v4); err == nil {
		t.Fatal("switched without the web server")
	}
	web.mu.Lock()
	web.fail = nil
	web.mu.Unlock()
	if svc.deploys.Current("acme") != v1 || !runner.running("acme", v1) || runner.running("acme", v4) {
		t.Fatal("not put back after the web server refused")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Going back while the old version still drains keeps it running.
func TestAppSwitchBackWhileDraining(t *testing.T) {
	svc, runner, _ := appSiteService(t)
	appDrain = 300 * time.Millisecond
	ctx := context.Background()
	v1, _ := buildApp(t, svc, true)
	v2, _ := buildApp(t, svc, true)
	if _, err := svc.MakeLive(ctx, admin, "acme", v1); err != nil {
		t.Fatal(err)
	}
	time.Sleep(appDrain + 200*time.Millisecond)
	if !runner.running("acme", v1) {
		t.Fatal("the live version was stopped by the drain of the switch before")
	}
	waitFor(t, func() bool { return !runner.running("acme", v2) })
}

func TestAppUntrustedAndRebuild(t *testing.T) {
	svc, runner, _ := appSiteService(t)
	ctx := context.Background()
	_, err := svc.BuildSite(ctx, admin, BuildRequest{Site: "acme", Tree: source(), Settings: settings, Tag: "pr-1", Untrusted: true})
	if KindOf(err) != Invalid || !strings.Contains(err.Error(), "untrusted") {
		t.Fatalf("fork: %v", err)
	}

	// Room for two images: the third drops the oldest that is neither
	// live nor the one going back returns to.
	v1, _ := buildApp(t, svc, true)
	v2, _ := buildApp(t, svc, true)
	v3, _ := buildApp(t, svc, false)
	runner.mu.Lock()
	var size int64
	for _, n := range runner.sizes {
		size = n
	}
	runner.budget = 3*size - 1
	runner.mu.Unlock()
	// Each version has its own image here (the fake counts per version).
	runner.mu.Lock()
	for i, k := range []string{"acme/" + v1, "acme/" + v2, "acme/" + v3} {
		id := fmt.Sprintf("sha256:%064d", i)
		runner.kept[k], runner.sizes[id] = id, size
	}
	runner.mu.Unlock()
	waitFor(t, func() bool { return !runner.running("acme", v1) })
	v4, _ := buildApp(t, svc, false)
	if runner.keeps("acme", v3) {
		t.Fatal("the oldest spare version kept its image")
	}
	for _, v := range []string{v1, v2, v4} {
		if !runner.keeps("acme", v) {
			t.Errorf("%s lost its image", v)
		}
	}
	_, err = svc.MakeLive(ctx, admin, "acme", v3)
	if CodeOf(err) != CodeAppRebuild {
		t.Fatalf("dropped version: %v", err)
	}
	view, _ := svc.Site(ctx, admin, "acme")
	for _, v := range view.Versions {
		if v.ID == v3 && (v.App == nil || !v.App.ImageGone) {
			t.Errorf("v3 %+v", v.App)
		}
	}
}

func TestReconcileApps(t *testing.T) {
	svc, runner, web := appSiteService(t)
	ctx := context.Background()
	v1, _ := buildApp(t, svc, true)
	v2, _ := buildApp(t, svc, false)

	// A switch interrupted by a restart of the panel.
	if _, err := svc.store.UpdateAppVersion(ctx, "acme", v2, func(v *store.AppVersion) { v.State = store.AppVersionSwitching }); err != nil {
		t.Fatal(err)
	}
	// The app service lost the live version (its state was gone).
	runner.mu.Lock()
	delete(runner.instances, "acme/"+v1)
	runner.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if row, _ := svc.store.AppVersion(ctx, "acme", v2); row.State != store.AppVersionFailed || !strings.Contains(row.Message, "restart") {
		t.Errorf("interrupted switch: %+v", row)
	}
	if !runner.running("acme", v1) {
		t.Fatal("the live version was not run again")
	}
	row, _ := svc.store.AppVersion(ctx, "acme", v1)
	if !strings.Contains(appConfig(web), `"dial":"`+row.Upstream+`"`) {
		t.Fatal("the web server does not reach the new address")
	}

	// The app service does not answer: nothing changes, the stored address
	// stays in the config.
	runner.mu.Lock()
	runner.down = true
	runner.mu.Unlock()
	n := web.count()
	if err := svc.reconcileApps(ctx); err == nil {
		t.Fatal("no error while the service is down")
	}
	if web.count() != n {
		t.Fatal("config changed while the app service was down")
	}
	if err := svc.Sync(ctx, System); err != nil || !strings.Contains(appConfig(web), row.Upstream) {
		t.Fatalf("sync without the app service lost the app: %v", err)
	}
	runner.mu.Lock()
	runner.down = false
	// A version that runs without being live, busy or a preview (left from
	// before) and an app of a site that no longer exists.
	runner.instances["acme/"+v2] = &apps.Instance{App: "acme", Version: v2, State: apps.StateRunning, Desired: apps.DesiredRunning}
	runner.instances["gone/v1"] = &apps.Instance{App: "gone", Version: "v1", State: apps.StateRunning}
	runner.kept["gone/v1"] = "sha256:x"
	runner.mu.Unlock()
	svc.appSites.mu.Lock()
	svc.appSites.started = time.Now().Add(-time.Hour)
	svc.appSites.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if runner.running("acme", v2) || !runner.keeps("acme", v2) {
		t.Error("the spare version was not let go, or lost its image")
	}
	if runner.running("gone", "v1") || runner.keeps("gone", "v1") {
		t.Error("the app of a deleted site stayed")
	}
	if !runner.running("acme", v1) {
		t.Error("the live version was stopped")
	}

	// Deleting the site removes its versions and images.
	if err := svc.DeleteSite(ctx, admin, "acme"); err != nil {
		t.Fatal(err)
	}
	if runner.running("acme", v1) || runner.keeps("acme", v1) || runner.keeps("acme", v2) {
		t.Error("the deleted site's app stayed")
	}
}

func TestAppPreview(t *testing.T) {
	svc, runner, web := appSiteService(t)
	ctx := context.Background()
	svc.opts.PanelUpstream = "127.0.0.1:8600"
	svc.settingsMu.Lock()
	svc.settings.previewDomain = "preview.example.net"
	svc.settingsMu.Unlock()
	v1, _ := buildApp(t, svc, true)
	v2, _ := buildApp(t, svc, false)
	label, key := svc.previewLabel("acme", v2), svc.previewKey("acme", v2)

	if _, err := svc.AppPreview(ctx, label, "wrong", "none"); KindOf(err) != NotFound {
		t.Fatalf("wrong key: %v", err)
	}
	if _, err := svc.AppPreview(ctx, "abc", key, "none"); KindOf(err) != NotFound {
		t.Fatalf("wrong label: %v", err)
	}
	ans, err := svc.AppPreview(ctx, label, key, "none")
	if err != nil || ans.Pass || ans.Status != 503 || !strings.Contains(ans.Page, "starting") {
		t.Fatalf("first: %+v %v", ans, err)
	}
	// The live version's preview names an address too: wait for v2's own.
	var in apps.Instance
	waitFor(t, func() bool {
		in, _ = runner.Get(ctx, "acme", v2)
		return runner.running("acme", v2) && in.Upstream != "" && strings.Contains(appConfig(web), in.Upstream)
	})
	// M4: only a config that sends the request where the version runs now
	// passes; an old or not yet loaded one gets the waiting page.
	for _, up := range []string{"none", "127.0.0.1:29999"} {
		if a, _ := svc.AppPreview(ctx, label, key, up); a.Pass {
			t.Errorf("passed with a config naming %s (runs on %s)", up, in.Upstream)
		}
	}
	if a, _ := svc.AppPreview(ctx, label, key, in.Upstream); !a.Pass {
		t.Fatalf("not passed with its own address: %+v", a)
	}
	// The live version's preview passes to the live one, and only there.
	live, _ := svc.store.AppVersion(ctx, "acme", v1)
	l1, k1 := svc.previewLabel("acme", v1), svc.previewKey("acme", v1)
	if a, _ := svc.AppPreview(ctx, l1, k1, live.Upstream); !a.Pass {
		t.Errorf("live preview: %+v", a)
	}
	if a, _ := svc.AppPreview(ctx, l1, k1, in.Upstream); a.Pass {
		t.Error("the live preview passed to another version's address")
	}
	// Used lately: it keeps running.
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if !runner.running("acme", v2) {
		t.Fatal("a preview in use was stopped")
	}
	// Idle: let go, and out of the config.
	svc.appSites.mu.Lock()
	svc.appSites.previews["acme/"+v2].lastSeen = time.Now().Add(-appPreviewIdle - time.Minute)
	svc.appSites.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if runner.running("acme", v2) || !runner.keeps("acme", v2) {
		t.Fatal("the idle preview was not let go, or lost its image")
	}
	if strings.Contains(appConfig(web), in.Upstream) {
		t.Fatal("the idle preview is still in the config")
	}
	if !runner.running("acme", v1) {
		t.Fatal("the live version was stopped")
	}
}

// A switch that ends while the reconcile loop waits for the site's lock is
// not taken for one the panel never finished (found end to end).
func TestReconcileWaitsForSwitch(t *testing.T) {
	svc, _, _ := appSiteService(t)
	ctx := context.Background()
	v1, _ := buildApp(t, svc, true)
	v2, _ := buildApp(t, svc, false)
	unlock := svc.appLock("acme")
	svc.appSites.mu.Lock()
	svc.appSites.switching["acme"] = v2
	svc.appSites.mu.Unlock()
	if _, err := svc.store.UpdateAppVersion(ctx, "acme", v2, func(v *store.AppVersion) { v.State = store.AppVersionSwitching }); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() { done <- svc.reconcileApps(ctx) }()
	time.Sleep(100 * time.Millisecond) // reconcile reads the sites and waits for the lock
	svc.store.UpdateAppVersion(ctx, "acme", v2, func(v *store.AppVersion) { v.State = store.AppVersionReady })
	svc.appSites.mu.Lock()
	delete(svc.appSites.switching, "acme")
	svc.appSites.mu.Unlock()
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{v1, v2} {
		if row, _ := svc.store.AppVersion(ctx, "acme", v); row.State != store.AppVersionReady {
			t.Errorf("%s: %+v", v, row)
		}
	}
}

// M1: the reconcile loop runs while a build's image is handed over (kept
// by the app service, but no release or row yet): the new version and its
// image survive.
func TestReconcileDuringHandOver(t *testing.T) {
	svc, runner, _ := appSiteService(t)
	ctx := context.Background()
	runner.onLoad = func(app, version string) {
		if err := svc.reconcileApps(ctx); err != nil {
			t.Errorf("reconcile: %v", err)
		}
	}
	v1, err := buildApp(t, svc, true)
	if err != nil {
		t.Fatal(err)
	}
	if !runner.keeps("acme", v1) || !runner.running("acme", v1) || svc.deploys.Current("acme") != v1 {
		t.Fatal("the version was removed while it was handed over")
	}
	if _, err := svc.store.AppVersion(ctx, "acme", v1); err != nil {
		t.Fatal(err)
	}
}

// M2: no path that stops versions stops what serves the site, what is
// being made live or what drains.
func TestStopPathsSpareTheLiveVersion(t *testing.T) {
	svc, runner, _ := appSiteService(t)
	ctx := context.Background()
	appDrain = time.Hour
	v1, _ := buildApp(t, svc, true)
	v2, _ := buildApp(t, svc, true) // v1 drains now
	v3, _ := buildApp(t, svc, false)
	for _, v := range []string{v2, v1} {
		if svc.letGo(ctx, runner, "acme", v) || !runner.running("acme", v) {
			t.Errorf("letGo stopped %s (live or draining)", v)
		}
	}
	runner.Run(ctx, "acme", v3, apps.Spec{})
	svc.appSites.mu.Lock()
	svc.appSites.switching["acme"] = v3
	svc.appSites.mu.Unlock()
	if svc.letGo(ctx, runner, "acme", v3) || !runner.running("acme", v3) {
		t.Error("letGo stopped the version being made live")
	}
	svc.appSites.mu.Lock()
	delete(svc.appSites.switching, "acme")
	svc.appSites.mu.Unlock()

	// A preview opened before its version went live, started after: the
	// failing health wait must not stop the live version.
	runner.behave[v2] = "unhealthy"
	svc.appSites.mu.Lock()
	svc.appSites.previews["acme/"+v2] = &appPreview{starting: true, lastSeen: time.Now()}
	svc.appSites.mu.Unlock()
	svc.startPreview("acme", v2)
	if !runner.running("acme", v2) || svc.deploys.Current("acme") != v2 {
		t.Fatal("starting a preview of the live version stopped it")
	}
	// The reconcile loop and the preview limit leave the live one too.
	svc.appSites.mu.Lock()
	svc.appSites.started = time.Now().Add(-time.Hour)
	svc.appSites.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	svc.limitPreviews(ctx, runner, "acme", "other")
	if !runner.running("acme", v2) {
		t.Fatal("the live version was stopped")
	}
}

// failOnceWeb fails the next load once failNext is set, and keeps the
// configs it took.
type failOnceWeb struct {
	mu       sync.Mutex
	failNext bool
	taken    []string
}

func (w *failOnceWeb) Load(_ context.Context, cfg any) error {
	b, _ := json.Marshal(cfg)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failNext {
		w.failNext = false
		return errors.New("caddy said no")
	}
	w.taken = append(w.taken, string(b))
	return nil
}

func (w *failOnceWeb) last() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.taken[len(w.taken)-1]
}

// M5: the periodic sync runs while a switch has just pointed "current" at
// the new version, and the switch's own load then fails: the web server
// must end up on the old version, which still runs.
func TestSyncDuringSwitch(t *testing.T) {
	svc, runner, _ := appSiteService(t)
	ctx := context.Background()
	v1, _ := buildApp(t, svc, true)
	v2, _ := buildApp(t, svc, false)
	web := &failOnceWeb{}
	svc.web = web
	synced := make(chan error, 1)
	afterAppRollback = func() {
		go func() { synced <- svc.Sync(ctx, System) }()
		time.Sleep(100 * time.Millisecond) // the periodic sync would load now
		web.mu.Lock()
		web.failNext = true
		web.mu.Unlock()
	}
	t.Cleanup(func() { afterAppRollback = func() {} })
	if _, err := svc.MakeLive(ctx, admin, "acme", v2); err == nil {
		t.Fatal("switched although the web server refused")
	}
	if err := <-synced; err != nil {
		t.Fatal(err)
	}
	row1, _ := svc.store.AppVersion(ctx, "acme", v1)
	if svc.deploys.Current("acme") != v1 || !runner.running("acme", v1) || runner.running("acme", v2) {
		t.Fatal("not back on v1")
	}
	if !strings.Contains(web.last(), `"dial":"`+row1.Upstream+`"`) {
		t.Fatalf("the web server was left on another version: %s", web.last())
	}
}

// M6: the first version of a site cannot go live because the web server
// refuses: the site has no live version again, no stored address, and the
// reconcile loop does not run it again.
func TestFirstSwitchWebServerRefuses(t *testing.T) {
	svc, runner, _ := appSiteService(t)
	ctx := context.Background()
	v1, _ := buildApp(t, svc, false)
	web := &failOnceWeb{failNext: true}
	svc.web = web
	if _, err := svc.MakeLive(ctx, admin, "acme", v1); err == nil {
		t.Fatal("went live although the web server refused")
	}
	row, _ := svc.store.AppVersion(ctx, "acme", v1)
	if cur := svc.deploys.Current("acme"); cur != "" || row.Upstream != "" || row.State != store.AppVersionFailed {
		t.Fatalf("live %q, row %+v", cur, row)
	}
	if runner.running("acme", v1) {
		t.Fatal("the failed version still runs")
	}
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if runner.running("acme", v1) {
		t.Fatal("the reconcile loop ran the failed version again")
	}
	// It can be tried again.
	if _, err := svc.MakeLive(ctx, admin, "acme", v1); err != nil || svc.deploys.Current("acme") != v1 {
		t.Fatalf("again: %v", err)
	}
}

// M3: the app service lost the live version and cannot run it again: its
// old address may belong to another app by now, so the web server stops
// sending visitors there until it runs again.
func TestLostLiveVersionThatCannotRun(t *testing.T) {
	svc, runner, web := appSiteService(t)
	ctx := context.Background()
	v1, _ := buildApp(t, svc, true)
	row, _ := svc.store.AppVersion(ctx, "acme", v1)
	runner.mu.Lock()
	delete(runner.instances, "acme/"+v1)
	runner.failRun = true
	runner.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := appConfig(web)
	if strings.Contains(cfg, row.Upstream) || !strings.Contains(cfg, "not running") {
		t.Fatalf("the web server still sends visitors to %s", row.Upstream)
	}
	runner.mu.Lock()
	runner.failRun = false
	runner.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	row, _ = svc.store.AppVersion(ctx, "acme", v1)
	if row.Upstream == "" || !strings.Contains(appConfig(web), `"dial":"`+row.Upstream+`"`) {
		t.Fatal("not served again once it runs")
	}
}

// L1: a version that drains a second time is not cut short by the end of
// its first drain.
func TestSecondDrainIsNotCutShort(t *testing.T) {
	svc, runner, _ := appSiteService(t)
	ctx := context.Background()
	appDrain = 300 * time.Millisecond
	v1, _ := buildApp(t, svc, true)
	v2, _ := buildApp(t, svc, true) // v1 drains until t+300ms
	time.Sleep(200 * time.Millisecond)
	if _, err := svc.MakeLive(ctx, admin, "acme", v1); err != nil { // v2 drains
		t.Fatal(err)
	}
	if _, err := svc.MakeLive(ctx, admin, "acme", v2); err != nil { // v1 drains again until ~t+500ms
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond) // the first drain of v1 has ended
	if !runner.running("acme", v1) {
		t.Fatal("the second drain of v1 was cut short")
	}
	waitFor(t, func() bool { return !runner.running("acme", v1) })
	if !runner.running("acme", v2) {
		t.Fatal("the live version was stopped")
	}
}

// L2: a preview stopped to make room for another leaves the web server's
// config even when the other one then fails to start.
func TestPreviewLimitSyncs(t *testing.T) {
	svc, runner, web := appSiteService(t)
	ctx := context.Background()
	svc.opts.PanelUpstream = "127.0.0.1:8600"
	svc.settingsMu.Lock()
	svc.settings.previewDomain = "preview.example.net"
	svc.settingsMu.Unlock()
	buildApp(t, svc, true)
	var vs []string
	for range 3 {
		v, _ := buildApp(t, svc, false)
		vs = append(vs, v)
	}
	open := func(v string) {
		svc.AppPreview(ctx, svc.previewLabel("acme", v), svc.previewKey("acme", v), "none")
	}
	for _, v := range vs[:2] {
		open(v)
		waitFor(t, func() bool { return runner.running("acme", v) })
		time.Sleep(10 * time.Millisecond)
	}
	first, _ := runner.Get(ctx, "acme", vs[0])
	waitFor(t, func() bool { return strings.Contains(appConfig(web), first.Upstream) })
	runner.behave[vs[2]] = "crash"
	open(vs[2])
	waitFor(t, func() bool { return !runner.running("acme", vs[0]) })
	waitFor(t, func() bool { return !strings.Contains(appConfig(web), first.Upstream) })
}

// L3: unknown preview labels do not make the panel look through every app
// site each time; a new version's preview is found at once.
func TestUnknownPreviewLabelsAreCheap(t *testing.T) {
	svc, _, _ := appSiteService(t)
	ctx := context.Background()
	svc.opts.PanelUpstream = "127.0.0.1:8600"
	svc.settingsMu.Lock()
	svc.settings.previewDomain = "preview.example.net"
	svc.settingsMu.Unlock()
	unknown := strings.Repeat("a", previewLabelLen)
	if _, _, ok := svc.findAppPreview(ctx, unknown); ok {
		t.Fatal("found an unknown label")
	}
	svc.appSites.mu.Lock()
	built := svc.appSites.labelsAt
	svc.appSites.mu.Unlock()
	for i := range 50 {
		svc.findAppPreview(ctx, strings.Repeat(string(rune('b'+i%20)), previewLabelLen))
	}
	svc.appSites.mu.Lock()
	again := svc.appSites.labelsAt
	svc.appSites.mu.Unlock()
	if !again.Equal(built) || built.IsZero() {
		t.Fatal("unknown labels rebuilt the map")
	}
	v, _ := buildApp(t, svc, false)
	if site, ver, ok := svc.findAppPreview(ctx, svc.previewLabel("acme", v)); !ok || site != "acme" || ver != v {
		t.Fatal("a new version's preview is not found at once")
	}
	// A version no longer kept is not found from the old map.
	svc.deploys.RemoveRelease("acme", v)
	if _, _, ok := svc.findAppPreview(ctx, svc.previewLabel("acme", v)); ok {
		t.Fatal("found a removed version")
	}
}

// Nit: a version found running when the panel starts keeps an address only
// when it is a valid one.
func TestUnknownRunningVersionAddressChecked(t *testing.T) {
	svc, runner, _ := appSiteService(t)
	ctx := context.Background()
	buildApp(t, svc, true)
	v2, _ := buildApp(t, svc, false)
	runner.mu.Lock()
	runner.instances["acme/"+v2] = &apps.Instance{App: "acme", Version: v2, State: apps.StateRunning, Desired: apps.DesiredRunning, Upstream: "10.0.0.1:80"}
	runner.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	svc.appSites.mu.Lock()
	p := svc.appSites.previews["acme/"+v2]
	svc.appSites.mu.Unlock()
	if p == nil || p.upstream != "" {
		t.Fatalf("taken over with address %+v", p)
	}
}

// Settings changed while a switch runs wait for it and then reach the new
// live version; nothing runs the old one again.
func TestAppSettingsDuringSwitch(t *testing.T) {
	svc, runner, _ := appSiteService(t)
	ctx := context.Background()
	v1, _ := buildApp(t, svc, true)
	v2, _ := buildApp(t, svc, false)
	done := make(chan error, 1)
	afterAppRollback = func() {
		go func() {
			_, err := svc.SetSiteAppSettings(ctx, admin, "acme", AppSettingsInput{HealthPath: "/ready", HealthTimeoutSeconds: 30})
			done <- err
		}()
		time.Sleep(50 * time.Millisecond)
	}
	t.Cleanup(func() { afterAppRollback = func() {} })
	runner.mu.Lock()
	runner.calls = nil
	runner.mu.Unlock()
	if _, err := svc.MakeLive(ctx, admin, "acme", v2); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	set, _ := svc.store.SiteApp(ctx, "acme")
	if set.HealthPath != "/ready" || svc.deploys.Current("acme") != v2 {
		t.Fatalf("settings %+v, live %s", set, svc.deploys.Current("acme"))
	}
	runner.mu.Lock()
	calls := slices.Clone(runner.calls)
	runner.mu.Unlock()
	if slices.Contains(calls, "run acme/"+v1) || calls[len(calls)-1] != "run acme/"+v2 {
		t.Fatalf("calls %v", calls)
	}
}

// Making room for a new image spares a preview that is starting and a
// version that drains, as it spares the live one and the one to go back to.
func TestImageRoomSparesBusyVersions(t *testing.T) {
	svc, runner, _ := appSiteService(t)
	appDrain = time.Hour
	v1, _ := buildApp(t, svc, true)
	v2, _ := buildApp(t, svc, true) // v1 drains, and is the one to go back to
	v3, _ := buildApp(t, svc, false)
	v4, _ := buildApp(t, svc, false)
	v5, _ := buildApp(t, svc, false)
	svc.appSites.mu.Lock()
	svc.appSites.previews["acme/"+v3] = &appPreview{starting: true, lastSeen: time.Now()}
	svc.appSites.mu.Unlock()
	runner.mu.Lock()
	const size = 100 << 20
	for i, v := range []string{v1, v2, v3, v4, v5} {
		id := fmt.Sprintf("sha256:%064d", i+1)
		runner.kept["acme/"+v], runner.sizes[id] = id, size
	}
	runner.budget = 5*size + 1 // the next image needs one to go
	runner.mu.Unlock()
	buildApp(t, svc, false)
	for _, v := range []string{v1, v2, v3, v5} {
		if !runner.keeps("acme", v) {
			t.Errorf("%s lost its image", v)
		}
	}
	if runner.keeps("acme", v4) {
		t.Error("the oldest idle version kept its image")
	}
}

// TestAppBuildFolderAndDockerfile: a build of an app site from its linked
// repository tells the build service the site's folder and the Dockerfile
// chosen for it; an uploaded source has no folder.
func TestAppBuildFolderAndDockerfile(t *testing.T) {
	svc, _, _ := appSiteService(t)
	ctx := context.Background()
	fake := buildtest.Start(t)
	svc.builds = fake.Client()
	archive, id := appimagetest.Archive(appimagetest.Image{})
	var mu sync.Mutex
	var specs []build.Spec
	fake.Result = func(spec build.Spec) buildtest.Result {
		mu.Lock()
		specs = append(specs, spec)
		mu.Unlock()
		return buildtest.Result{Image: archive, ImageID: id, Recipe: build.RecipeDockerfile}
	}
	last := func() build.Spec {
		mu.Lock()
		defer mu.Unlock()
		return specs[len(specs)-1]
	}
	var got SourceRef
	svc.build.sources = fakeSources{&got}
	if _, err := svc.store.PutSiteSource(ctx, store.SiteSource{Site: "acme", Kind: store.SourceGitHub, RepositoryID: 7,
		Repository: "acme/mono", Branch: "main", Folder: "apps/web"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BuildCommit(ctx, admin, SourceRef{Site: "acme", Commit: "abc"}, BuildSettings{Image: "node-24"}, false, ""); err != nil {
		t.Fatal(err)
	}
	if s := last(); s.Kind != build.KindImage || s.Folder != "apps/web" || s.Dockerfile != "" {
		t.Fatalf("folder: %+v", s)
	}
	if _, err := svc.SetSiteAppSettings(ctx, admin, "acme", AppSettingsInput{HealthTimeoutSeconds: 5, Dockerfile: ptr("deploy/web.Dockerfile")}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BuildCommit(ctx, admin, SourceRef{Site: "acme", Commit: "def"}, BuildSettings{Image: "node-24"}, false, ""); err != nil {
		t.Fatal(err)
	}
	if s := last(); s.Folder != "apps/web" || s.Dockerfile != "deploy/web.Dockerfile" {
		t.Fatalf("chosen: %+v", s)
	}
	// An uploaded source tree is not the repository: no folder, and the
	// Dockerfile chosen in the repository does not apply.
	if _, err := svc.BuildSite(ctx, admin, BuildRequest{Site: "acme", Tree: source(), Settings: settings}); err != nil {
		t.Fatal(err)
	}
	if s := last(); s.Folder != "" || s.Dockerfile != "" {
		t.Fatalf("upload: %+v", s)
	}
	acts, _ := svc.store.Activities(ctx, 50)
	if !strings.Contains(asJSON(t, acts), "Dockerfile deploy/web.Dockerfile") {
		t.Error("the activity log does not name the chosen Dockerfile")
	}
}
