package panel

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/panzerschrank"
)

// withSecretKey gives the panel a secret key.
func withSecretKey(t *testing.T, svc *Service) {
	t.Helper()
	key := make([]byte, panzerschrank.KeySize)
	rand.Read(key)
	box, err := panzerschrank.New(key)
	if err != nil {
		t.Fatal(err)
	}
	svc.secrets = box
}

// specRunner is fakeRunner that keeps the spec of every Run, and can stop
// and start versions (AppControl).
type specRunner struct {
	*fakeRunner
	smu   sync.Mutex
	specs map[string]apps.Spec // app/version → last spec run with
}

func (r *specRunner) Run(ctx context.Context, app, version string, spec apps.Spec) (apps.Instance, error) {
	// The app service knows at most apps.MaxVersionsPerApp of an app.
	r.mu.Lock()
	n, known := 0, r.instances[app+"/"+version] != nil
	for _, in := range r.instances {
		if in.App == app {
			n++
		}
	}
	r.mu.Unlock()
	if !known && n >= apps.MaxVersionsPerApp {
		return apps.Instance{}, &apps.Error{Status: 429, Message: "the app " + app + " has 4 versions already; remove one first"}
	}
	r.smu.Lock()
	r.specs[app+"/"+version] = spec
	r.smu.Unlock()
	return r.fakeRunner.Run(ctx, app, version, spec)
}

func (r *specRunner) spec(app, version string) apps.Spec {
	r.smu.Lock()
	defer r.smu.Unlock()
	return r.specs[app+"/"+version]
}

func (r *specRunner) Stop(_ context.Context, app, version string) (apps.Instance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	in := r.instances[app+"/"+version]
	if in == nil {
		return apps.Instance{}, &apps.Error{Status: 404, Message: "unknown version"}
	}
	in.State, in.Desired, in.Upstream = apps.StateStopped, apps.DesiredStopped, ""
	return *in, nil
}

func (r *specRunner) Start(_ context.Context, app, version string) (apps.Instance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	in := r.instances[app+"/"+version]
	if in == nil {
		return apps.Instance{}, &apps.Error{Status: 404, Message: "unknown version"}
	}
	in.State, in.Desired = apps.StateRunning, apps.DesiredRunning
	return *in, nil
}

func (r *specRunner) Log(context.Context, string, string, int) (string, error) { return "", nil }

func (r *specRunner) FollowLog(context.Context, string, string, int, func(at, text string) error) error {
	return nil
}

// appSettingsService is appSiteService with a specRunner and a live
// version v1.
func appSettingsService(t *testing.T) (*Service, *specRunner, *fakeWeb, string) {
	t.Helper()
	svc, runner, web := appSiteService(t)
	withSecretKey(t, svc)
	sr := &specRunner{fakeRunner: runner, specs: map[string]apps.Spec{}}
	svc.apps = sr
	v1, err := buildApp(t, svc, true)
	if err != nil {
		t.Fatal(err)
	}
	return svc, sr, web, v1
}

func ptr(s string) *string { return &s }

func portOf(p int) *int { return &p }

const acmeSecret = "s3cr3t-acme-key-9f8e7d"

func TestAppVariablesValidation(t *testing.T) {
	long := strings.Repeat("x", MaxAppVariableBytes+1)
	many := make([]AppVariableInput, MaxAppVariables+1)
	for i := range many {
		many[i] = AppVariableInput{Name: "V" + strings.Repeat("A", i%5) + string(rune('A'+i%26)) + string(rune('A'+i/26)), Value: ptr("x")}
	}
	cases := map[string][]AppVariableInput{
		"port":          {{Name: "PORT", Value: ptr("1")}},
		"home":          {{Name: "HOME", Value: ptr("/x")}},
		"path":          {{Name: "PATH", Value: ptr("/x")}},
		"hostname":      {{Name: "HOSTNAME", Value: ptr("x")}},
		"linker":        {{Name: "LD_PRELOAD", Value: ptr("x")}},
		"panel":         {{Name: "OWNPANEL_X", Value: ptr("x")}},
		"lower":         {{Name: "api_key", Value: ptr("x")}},
		"digit":         {{Name: "1A", Value: ptr("x")}},
		"empty name":    {{Name: "", Value: ptr("x")}},
		"twice":         {{Name: "A", Value: ptr("x")}, {Name: "A", Value: ptr("y")}},
		"no value":      {{Name: "A"}},
		"line break":    {{Name: "A", Value: ptr("x\ny")}},
		"zero byte":     {{Name: "A", Value: ptr("x\x00")}},
		"long":          {{Name: "A", Value: &long}},
		"short secret":  {{Name: "A", Value: ptr("abc"), Secret: true}},
		"too many":      many,
		"too long name": {{Name: strings.Repeat("A", apps.MaxEnvNameBytes+1), Value: ptr("x")}},
	}
	for name, in := range cases {
		_, err := cleanAppVariables(in, nil)
		if KindOf(err) != Invalid {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, v := range in {
			if v.Value != nil && len(*v.Value) > 1 && strings.Contains(err.Error(), *v.Value) {
				t.Errorf("%s: the message repeats the value: %v", name, err)
			}
		}
	}
	// Together too large.
	var big []AppVariableInput
	for i := range 5 {
		big = append(big, AppVariableInput{Name: "BIG_" + string(rune('A'+i)), Value: ptr(strings.Repeat("x", 30<<10))})
	}
	if _, err := cleanAppVariables(big, nil); KindOf(err) != Invalid {
		t.Errorf("together too large: %v", err)
	}
	// A value left out keeps the stored one; a new one needs a value.
	got, err := cleanAppVariables([]AppVariableInput{{Name: "KEY", Secret: true}, {Name: "MODE", Value: ptr("production")}},
		[]appVar{{Name: "KEY", Value: acmeSecret, Secret: true}})
	if err != nil || len(got) != 2 || got[0].Value != acmeSecret || got[1].Value != "production" {
		t.Fatalf("%v %v", got, err)
	}
	// Formatting the variables never shows a value.
	for _, s := range []string{(AppVariableInput{Name: "KEY", Value: ptr(acmeSecret)}).String(), got[0].String(),
		appEnv{Vars: got}.String()} {
		if strings.Contains(s, acmeSecret) {
			t.Errorf("formatted with the value: %s", s)
		}
	}
}

func TestAppVariablesSealedAndNeverShown(t *testing.T) {
	svc, runner, _, v1 := appSettingsService(t)
	ctx := context.Background()
	site, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{
		{Name: "API_KEY", Value: ptr(acmeSecret), Secret: true},
		{Name: "MODE", Value: ptr("production")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if site.App == nil || len(site.App.Variables) != 2 {
		t.Fatalf("%+v", site.App)
	}
	for _, v := range site.App.Variables {
		if v.Name == "API_KEY" && (v.Value != "" || !v.Secret) || v.Name == "MODE" && v.Value != "production" {
			t.Errorf("shown %+v", v)
		}
	}
	js, _ := json.Marshal(site)
	if bytes.Contains(js, []byte(acmeSecret)) {
		t.Fatalf("the answer holds the secret: %s", js)
	}
	// Stored sealed; the round trip gives it back under its purpose only.
	row, err := svc.store.AppEnv(ctx, "acme")
	if err != nil || len(row.Variables) == 0 || bytes.Contains(row.Variables, []byte(acmeSecret)) || bytes.Contains(row.Variables, []byte("production")) {
		t.Fatalf("stored in the clear: %v", err)
	}
	if _, err := svc.secrets.Open(row.Variables, buildVariablesPurpose); err == nil {
		t.Error("opened under another purpose")
	}
	env, err := svc.appEnvOf(row)
	if err != nil || len(env.Vars) != 2 {
		t.Fatalf("%v %v", env, err)
	}
	// The live version runs with them: secret values as secrets, so the
	// app service blanks them out of the app's log.
	inst := appInstanceName(v1, 1)
	spec := runner.spec("acme", inst)
	if spec.Secrets["API_KEY"] != acmeSecret || spec.Env["MODE"] != "production" || spec.Env["API_KEY"] != "" {
		t.Fatalf("spec %v env %v", spec, spec.Env)
	}
	if !runner.running("acme", inst) {
		t.Fatal("not running with the new variables")
	}
	// Activity entries name variables, never values.
	acts, _ := svc.store.Activities(ctx, 50)
	found := false
	for _, a := range acts {
		if strings.Contains(a.Detail, acmeSecret) || strings.Contains(a.Detail, "production") {
			t.Errorf("activity holds a value: %+v", a)
		}
		if a.Action == "site.app-settings" && strings.Contains(a.Detail, "secret variables API_KEY") {
			found = true
		}
	}
	if !found {
		t.Errorf("no activity entry: %+v", acts)
	}
	// A secret cannot be made plain without its value: that would show
	// the stored one.
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "API_KEY"}}); KindOf(err) != Invalid || strings.Contains(err.Error(), acmeSecret) {
		t.Fatalf("secret made plain without a value: %v", err)
	}
	if got, _ := svc.Site(ctx, admin, "acme"); strings.Contains(asJSON(t, got), acmeSecret) {
		t.Fatal("secret shown after making it plain")
	}
	if _, err := cleanAppVariables([]AppVariableInput{{Name: "API_KEY"}}, []appVar{{Name: "API_KEY", Value: acmeSecret, Secret: true}}); KindOf(err) != Invalid {
		t.Fatalf("cleanAppVariables: %v", err)
	}
	// Saving again without the secret's value keeps it, and with the same
	// values restarts nothing.
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{
		{Name: "API_KEY", Secret: true}, {Name: "MODE", Value: ptr("production")},
	}); err != nil {
		t.Fatal(err)
	}
	if runner.spec("acme", appInstanceName(v1, 2)).Image != "" {
		t.Error("restarted for unchanged variables")
	}
	// A new key: what the old one sealed cannot be read. The site still
	// shows, without variables, and they can be entered again (the secret
	// needs its value then).
	withSecretKey(t, svc)
	got, err := svc.Site(ctx, admin, "acme")
	if err != nil || len(got.App.Variables) != 0 {
		t.Fatalf("%+v %v", got.App, err)
	}
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "API_KEY", Secret: true}}); KindOf(err) != Invalid {
		t.Fatalf("kept a value it cannot read: %v", err)
	}
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "API_KEY", Value: ptr(acmeSecret), Secret: true}}); err != nil {
		t.Fatal(err)
	}
}

func TestAppSettingsPermissions(t *testing.T) {
	svc, _, _, _ := appSettingsService(t)
	ctx := context.Background()
	addUser(t, svc, "bob", store.RoleMember)
	vars := []AppVariableInput{{Name: "A", Value: ptr("x")}}
	if _, err := svc.SetSiteAppVariables(ctx, bob, "acme", vars); KindOf(err) != NotFound {
		t.Errorf("other user: %v", err)
	}
	if _, err := svc.SetSiteAppVariables(ctx, Actor{UserID: "1", Name: "admin", Via: ViaToken, ReadOnly: true}, "acme", vars); KindOf(err) != Forbidden {
		t.Errorf("read-only token: %v", err)
	}
	if _, err := svc.SetSiteAppVariables(ctx, Actor{UserID: "1", Name: "admin", Via: ViaToken, Sites: []string{"other"}}, "acme", vars); KindOf(err) != NotFound {
		t.Errorf("token for other sites: %v", err)
	}
	if _, err := svc.SetSiteAppSettings(ctx, bob, "acme", AppSettingsInput{Port: portOf(4000)}); KindOf(err) != NotFound {
		t.Errorf("other user, port: %v", err)
	}
	if _, err := svc.SaveSite(ctx, admin, "blog", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetSiteAppVariables(ctx, admin, "blog", vars); KindOf(err) != NotFound {
		t.Errorf("static site: %v", err)
	}
	if _, err := svc.SetSiteAppVariables(ctx, admin, "missing", vars); KindOf(err) != NotFound {
		t.Errorf("missing site: %v", err)
	}
	for _, p := range []int{-1, 65536} {
		if _, err := svc.SetSiteAppSettings(ctx, admin, "acme", AppSettingsInput{Port: portOf(p)}); KindOf(err) != Invalid {
			t.Errorf("port %d: %v", p, err)
		}
	}
}

// Changing a setting starts the live version again next to the old one;
// visitors move only once it answers, and the old one drains.
func TestAppSettingsRestartWithoutDowntime(t *testing.T) {
	svc, runner, web, v1 := appSettingsService(t)
	ctx := context.Background()
	appDrain = 200 * time.Millisecond
	old, _ := svc.store.AppVersion(ctx, "acme", v1)
	loaded := web.count()

	site, err := svc.SetSiteAppSettings(ctx, admin, "acme", AppSettingsInput{HealthPath: "/", HealthTimeoutSeconds: 5, Port: portOf(4000)})
	if err != nil {
		t.Fatal(err)
	}
	if site.App.Port != 4000 || svc.deploys.Current("acme") != v1 {
		t.Fatalf("%+v", site.App)
	}
	inst := appInstanceName(v1, 1)
	spec := runner.spec("acme", inst)
	if spec.Port != 4000 || spec.Env["PORT"] != "4000" || spec.Image != old.Image {
		t.Fatalf("spec %v %v", spec, spec.Env)
	}
	row, _ := svc.store.AppVersion(ctx, "acme", v1)
	if row.Upstream == old.Upstream || !strings.Contains(appConfig(web), `"dial":"`+row.Upstream+`"`) {
		t.Fatalf("web server not switched: %s", row.Upstream)
	}
	web.mu.Lock()
	for _, cfg := range web.cfgs[loaded-1:] {
		if !strings.Contains(cfg, old.Upstream) && !strings.Contains(cfg, row.Upstream) {
			t.Errorf("a config without the app: %s", cfg)
		}
	}
	web.mu.Unlock()
	if got, _ := svc.appLiveInstance(ctx, "acme"); got != inst {
		t.Fatalf("live instance %q", got)
	}
	// A change that leaves the port out keeps it, and restarts nothing.
	site, err = svc.SetSiteAppSettings(ctx, admin, "acme", AppSettingsInput{HealthPath: "/", HealthTimeoutSeconds: 6})
	if err != nil || site.App.Port != 4000 {
		t.Fatalf("port left out: %+v %v", site.App, err)
	}
	if runner.spec("acme", appInstanceName(v1, 2)).Image != "" {
		t.Fatal("restarted for a change that kept the port")
	}
	// The old one drains, then goes; its image stays for going back.
	if !runner.running("acme", v1) {
		t.Fatal("the old one stopped before it drained")
	}
	if svc.letGo(ctx, runner, "acme", inst) {
		t.Fatal("letGo stopped what serves the site")
	}
	waitFor(t, func() bool { return !runner.running("acme", v1) })
	if !runner.keeps("acme", v1) || !runner.running("acme", inst) {
		t.Fatal("image lost or new instance stopped")
	}
	// The status shows the instance as the live version.
	app, err := svc.SiteApp(ctx, admin, "acme")
	if err != nil || len(app.Versions) != 1 || !app.Versions[0].Live || app.Versions[0].Release != v1 {
		t.Fatalf("%+v %v", app, err)
	}
	// The reconcile loop leaves it as it is, also after a restart of the
	// panel (nothing kept in memory).
	svc.appSites.mu.Lock()
	svc.appSites.previews, svc.appSites.draining = map[string]*appPreview{}, map[string]time.Time{}
	svc.appSites.started = time.Now()
	svc.appSites.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if !runner.running("acme", inst) {
		t.Fatal("reconcile stopped the live instance")
	}
	// The app service lost it: it runs again under its name, with the
	// settings.
	runner.mu.Lock()
	delete(runner.instances, "acme/"+inst)
	runner.mu.Unlock()
	runner.smu.Lock()
	delete(runner.specs, "acme/"+inst)
	runner.smu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if !runner.running("acme", inst) || runner.spec("acme", inst).Port != 4000 {
		t.Fatal("not run again with its settings")
	}

	// A second change: the next name, the first instance drains.
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "MODE", Value: ptr("x")}}); err != nil {
		t.Fatal(err)
	}
	inst2 := appInstanceName(v1, 2)
	if runner.spec("acme", inst2).Env["MODE"] != "x" || runner.spec("acme", inst2).Port != 4000 {
		t.Fatalf("%v", runner.spec("acme", inst2))
	}
	waitFor(t, func() bool { return !runner.running("acme", inst) })

	// A new version goes live with the settings, runs under its own
	// name, and the instance drains.
	v2, err := buildApp(t, svc, true)
	if err != nil {
		t.Fatal(err)
	}
	if runner.spec("acme", v2).Env["MODE"] != "x" || runner.spec("acme", v2).Port != 4000 {
		t.Fatalf("%v", runner.spec("acme", v2))
	}
	if got, _ := svc.appLiveInstance(ctx, "acme"); got != v2 {
		t.Fatalf("live instance %q", got)
	}
	waitFor(t, func() bool { return !runner.running("acme", inst2) })
	// Going back to v1 runs it under its own name with the settings.
	if _, err := svc.MakeLive(ctx, admin, "acme", v1); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.appLiveInstance(ctx, "acme"); got != v1 || runner.spec("acme", v1).Env["MODE"] != "x" {
		t.Fatalf("live instance %q", got)
	}
}

// A setting the app does not start with changes nothing: the old one keeps
// serving with the old settings, and the answer says why.
func TestAppSettingsFailedStart(t *testing.T) {
	svc, runner, web, v1 := appSettingsService(t)
	ctx := context.Background()
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "API_KEY", Value: ptr(acmeSecret), Secret: true}}); err != nil {
		t.Fatal(err)
	}
	inst := appInstanceName(v1, 1)
	before, _ := svc.store.AppEnv(ctx, "acme")
	row, _ := svc.store.AppVersion(ctx, "acme", v1)
	for i, behave := range []string{"unhealthy", "crash"} {
		bad := appInstanceName(v1, 2+i)
		runner.behave[bad] = behave
		n := web.count()
		_, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{
			{Name: "API_KEY", Value: ptr(acmeSecret + "-new"), Secret: true},
		})
		var pe *Error
		if KindOf(err) != Conflict || !errors.As(err, &pe) || pe.Code != CodeAppUnhealthy || !strings.Contains(err.Error(), "previous settings") || !strings.Contains(err.Error(), "the app with the new settings") {
			t.Fatalf("%s: %v", behave, err)
		}
		if strings.Contains(err.Error(), acmeSecret) {
			t.Fatalf("the error holds the secret: %v", err)
		}
		if runner.running("acme", bad) || !runner.running("acme", inst) {
			t.Fatalf("%s: the failed one runs or the old one stopped", behave)
		}
		after, _ := svc.store.AppEnv(ctx, "acme")
		if !bytes.Equal(after.Variables, before.Variables) || after.Instance != inst {
			t.Fatalf("%s: settings changed", behave)
		}
		if web.count() != n {
			t.Fatalf("%s: the web server was changed", behave)
		}
		if got, _ := svc.store.AppVersion(ctx, "acme", v1); got.Upstream != row.Upstream || got.State != store.AppVersionReady {
			t.Fatalf("%s: %+v", behave, got)
		}
	}
	acts, _ := svc.store.Activities(ctx, 50)
	failed := false
	for _, a := range acts {
		if strings.Contains(a.Detail, acmeSecret) {
			t.Errorf("activity holds the secret: %+v", a)
		}
		failed = failed || a.Action == "site.app-settings-failed"
	}
	if !failed {
		t.Error("no activity entry for the failure")
	}
	// The web server refusing the switch puts everything back.
	fw := &failOnceWeb{failNext: true}
	svc.web = fw
	if _, err := svc.SetSiteAppSettings(ctx, admin, "acme", AppSettingsInput{Port: portOf(5000)}); KindOf(err) != Unavailable {
		t.Fatalf("web server refused: %v", err)
	}
	after, _ := svc.store.AppEnv(ctx, "acme")
	if after.Port != 0 || after.Instance != inst || !bytes.Equal(after.Variables, before.Variables) {
		t.Fatalf("not put back: %+v", after)
	}
	if got, _ := svc.store.AppVersion(ctx, "acme", v1); got.Upstream != row.Upstream {
		t.Fatalf("address not put back: %+v", got)
	}
	if !runner.running("acme", inst) {
		t.Fatal("the old instance stopped")
	}
}

// A live version stopped on purpose is not started by a change; starting
// it again uses the new settings.
func TestAppSettingsWhileStopped(t *testing.T) {
	svc, runner, _, v1 := appSettingsService(t)
	ctx := context.Background()
	if _, err := svc.StopApp(ctx, admin, "acme", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "MODE", Value: ptr("x")}}); err != nil {
		t.Fatal(err)
	}
	if runner.running("acme", v1) || runner.spec("acme", appInstanceName(v1, 1)).Image != "" {
		t.Fatal("started by a change of settings")
	}
	if _, err := svc.RestartApp(ctx, admin, "acme", ""); err != nil {
		t.Fatal(err)
	}
	if !runner.running("acme", v1) || runner.spec("acme", v1).Env["MODE"] != "x" {
		t.Fatalf("started without the settings: %v", runner.spec("acme", v1))
	}
}

// Without a live version, settings are only stored; the first version to
// go live runs with them. Previews run with them too.
func TestAppSettingsBeforeFirstVersion(t *testing.T) {
	svc, runner, _ := appSiteService(t)
	withSecretKey(t, svc)
	sr := &specRunner{fakeRunner: runner, specs: map[string]apps.Spec{}}
	svc.apps = sr
	ctx := context.Background()
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "API_KEY", Value: ptr(acmeSecret), Secret: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetSiteAppSettings(ctx, admin, "acme", AppSettingsInput{Port: portOf(3001)}); err != nil {
		t.Fatal(err)
	}
	v1, err := buildApp(t, svc, true)
	if err != nil {
		t.Fatal(err)
	}
	if s := sr.spec("acme", v1); s.Secrets["API_KEY"] != acmeSecret || s.Port != 3001 {
		t.Fatalf("%v", s)
	}
	v2, _ := buildApp(t, svc, false)
	svc.appSites.mu.Lock()
	svc.appSites.init()
	svc.appSites.previews["acme/"+v2] = &appPreview{starting: true, lastSeen: time.Now()}
	svc.appSites.mu.Unlock()
	svc.startPreview("acme", v2)
	if s := sr.spec("acme", v2); s.Secrets["API_KEY"] != acmeSecret {
		t.Fatalf("preview %v", s)
	}
	// Creating an app site with a port.
	site, err := svc.CreateAppSite(ctx, admin, "shop", nil, AppSettings{Port: 3002})
	if err != nil || site.App.Port != 3002 {
		t.Fatalf("%+v %v", site.App, err)
	}
}

func TestAppInstanceNames(t *testing.T) {
	v := "20261129T101010.000Z-a1b2c3"
	for in, want := range map[string]string{
		appInstanceName(v, 1):  v,
		appInstanceName(v, 12): v,
		v:                      v,
		v + "-s":               v + "-s",
		v + "-sx":              v + "-sx",
		"-s1":                  "-s1",
	} {
		if got := appReleaseOf(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
	if liveInstanceOf(v, appInstanceName("other", 1)) != v || liveInstanceOf(v, appInstanceName(v, 3)) != appInstanceName(v, 3) || liveInstanceOf("", "x") != "" {
		t.Error("liveInstanceOf")
	}
	if !apps.ValidVersion(appInstanceName(v, 99999)) {
		t.Error("not a valid name in the app service")
	}
}

// Changes of settings, switches, previews and the reconcile loop at once
// never leave the site without a running live version that the web server
// reaches.
func TestAppSettingsRaces(t *testing.T) {
	svc, runner, web, v1 := appSettingsService(t)
	ctx := context.Background()
	v2, _ := buildApp(t, svc, false)
	svc.appSites.mu.Lock()
	svc.appSites.started = time.Now().Add(-time.Hour)
	svc.appSites.mu.Unlock()
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(4)
		go func() {
			defer wg.Done()
			_, _ = svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "N", Value: ptr(strings.Repeat("x", i+1))}})
		}()
		go func() {
			defer wg.Done()
			_, _ = svc.MakeLive(ctx, admin, "acme", []string{v1, v2}[i%2])
		}()
		go func() {
			defer wg.Done()
			_ = svc.reconcileApps(ctx)
		}()
		go func() {
			defer wg.Done()
			ver := []string{v2, v1}[i%2]
			svc.appSites.mu.Lock()
			svc.appSites.previews["acme/"+ver] = &appPreview{starting: true, lastSeen: time.Now()}
			svc.appSites.mu.Unlock()
			svc.startPreview("acme", ver)
		}()
	}
	wg.Wait()
	check := func() {
		t.Helper()
		inst, err := svc.appLiveInstance(ctx, "acme")
		if err != nil || inst == "" || !runner.running("acme", inst) {
			t.Fatalf("live instance %q not running (%v)", inst, err)
		}
		row, _ := svc.store.AppVersion(ctx, "acme", svc.deploys.Current("acme"))
		in, _ := runner.Get(ctx, "acme", inst)
		if row.Upstream != in.Upstream || !strings.Contains(appConfig(web), `"dial":"`+row.Upstream+`"`) {
			t.Fatalf("stored %s, runs at %s", row.Upstream, in.Upstream)
		}
	}
	check()
	time.Sleep(3 * appDrain)
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	check()
	// A name left from a change that a restart interrupted goes at once.
	left := appInstanceName(v1, 99)
	runner.Run(ctx, "acme", left, apps.Spec{})
	svc.appSites.mu.Lock()
	svc.appSites.previews, svc.appSites.started = map[string]*appPreview{}, time.Now()
	svc.appSites.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if runner.running("acme", left) {
		t.Fatal("a leftover instance was kept")
	}
	check()
}

// The reconcile loop lists the app service before it takes a site's lock.
// When the live version was let go and run again at another address in
// between, the stored address stays the one it runs at (#231).
func TestReconcileAppAfterStaleList(t *testing.T) {
	svc, runner, web, v1 := appSettingsService(t)
	ctx := context.Background()
	list, err := runner.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stale := map[string]apps.Instance{}
	for _, in := range list {
		if in.App == "acme" {
			stale[in.Version] = in
		}
	}
	// Meanwhile, under the site's lock: let go and run again under the same
	// name, as going back to a version that was let go does.
	unlock := svc.appLock("acme")
	_ = runner.Forget(ctx, "acme", v1)
	in, err := runner.Run(ctx, "acme", v1, apps.Spec{})
	if err != nil || in.Upstream == stale[v1].Upstream {
		t.Fatalf("%+v %v", in, err)
	}
	svc.markApp(ctx, "acme", v1, store.AppVersionReady, "", in.Upstream)
	unlock()
	set, err := svc.store.SiteApp(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	changed, err := svc.reconcileApp(ctx, runner, "acme", set, stale, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		if err := svc.syncSaved(ctx); err != nil {
			t.Fatal(err)
		}
	}
	row, _ := svc.store.AppVersion(ctx, "acme", v1)
	if row.Upstream != in.Upstream {
		t.Fatalf("stored %s, runs at %s", row.Upstream, in.Upstream)
	}
	if strings.Contains(appConfig(web), `"dial":"`+stale[v1].Upstream+`"`) {
		t.Fatal("the web server dials the old address")
	}
}

// Variables that cannot be read (the secret key changed) are never
// replaced by nothing, the port stays, and the live version is never
// changed in place; other changes, new versions and previews wait until
// they are entered again.
func TestAppSettingsWithUnreadableVariables(t *testing.T) {
	svc, runner, _, v1 := appSettingsService(t)
	ctx := context.Background()
	// The copies the two changes below replace drain. With the short drain
	// of appSiteService, letting one go (a call to the app service) could
	// fall between counting the calls and checking them; here they keep
	// draining.
	appDrain = time.Hour
	if _, err := svc.SetSiteAppSettings(ctx, admin, "acme", AppSettingsInput{HealthPath: "/", HealthTimeoutSeconds: 5, Port: portOf(4000)}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "API_KEY", Value: ptr(acmeSecret), Secret: true}}); err != nil {
		t.Fatal(err)
	}
	live, _ := svc.appLiveInstance(ctx, "acme")
	before, _ := svc.store.AppEnv(ctx, "acme")
	v2, _ := buildApp(t, svc, false)
	withSecretKey(t, svc) // a new key: the stored variables cannot be read

	site, err := svc.Site(ctx, admin, "acme")
	if err != nil || site.App.Port != 4000 || !site.App.VariablesUnreadable || len(site.App.Variables) != 0 {
		t.Fatalf("%+v %v", site.App, err)
	}
	calls := func() int {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		return len(runner.calls)
	}
	n := calls()
	// A change of the health check alone is refused; nothing runs, nothing
	// is stored.
	if _, err := svc.SetSiteAppSettings(ctx, admin, "acme", AppSettingsInput{HealthPath: "/ready", HealthTimeoutSeconds: 5, Port: portOf(4000)}); KindOf(err) != Conflict || !strings.Contains(err.Error(), "enter them again") {
		t.Fatalf("health check change: %v", err)
	}
	if after, _ := svc.store.AppEnv(ctx, "acme"); !bytes.Equal(after.Variables, before.Variables) || after.Port != 4000 {
		t.Fatal("the stored variables or the port changed")
	}
	if set, _ := svc.store.SiteApp(ctx, "acme"); set.HealthPath != "/" {
		t.Fatalf("settings changed: %+v", set)
	}
	if calls() != n {
		t.Fatal("the app service was asked to run something")
	}
	// New versions and previews wait too; the live one keeps serving.
	if _, err := svc.MakeLive(ctx, admin, "acme", v2); KindOf(err) != Conflict {
		t.Fatalf("make live: %v", err)
	}
	if !runner.running("acme", live) || svc.deploys.Current("acme") != v1 {
		t.Fatal("the live version changed")
	}
	// Entering the variables again, even none, starts a new copy next to
	// the live one (what that runs with is not known) and keeps the port.
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", nil); err != nil {
		t.Fatal(err)
	}
	now, _ := svc.appLiveInstance(ctx, "acme")
	if now == live || runner.spec("acme", now).Port != 4000 || len(runner.spec("acme", now).Secrets) != 0 {
		t.Fatalf("not started next to the old one: %s %v", now, runner.spec("acme", now))
	}
	runner.mu.Lock()
	inPlace := 0
	for _, c := range runner.calls[n:] {
		if c == "run acme/"+live {
			inPlace++
		}
	}
	runner.mu.Unlock()
	if inPlace != 0 {
		t.Fatal("the live copy was run again in place")
	}
	if got, _ := svc.Site(ctx, admin, "acme"); got.App.VariablesUnreadable || got.App.Port != 4000 {
		t.Fatalf("%+v", got.App)
	}
}

// A restart reads the settings before it stops anything: when they cannot
// be used, the app keeps running. A restart of a copy that stopped being
// live meanwhile changes nothing.
func TestRestartReadsSettingsFirst(t *testing.T) {
	svc, runner, _, v1 := appSettingsService(t)
	ctx := context.Background()
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "API_KEY", Value: ptr(acmeSecret), Secret: true}}); err != nil {
		t.Fatal(err)
	}
	live, _ := svc.appLiveInstance(ctx, "acme")
	withSecretKey(t, svc)
	if _, err := svc.RestartApp(ctx, admin, "acme", ""); KindOf(err) != Conflict || !strings.Contains(err.Error(), "left as it is") {
		t.Fatalf("restart with unreadable variables: %v", err)
	}
	if !runner.running("acme", live) {
		t.Fatal("the app was stopped")
	}
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "API_KEY", Value: ptr(acmeSecret), Secret: true}}); err != nil {
		t.Fatal(err)
	}
	// The copy that served before is not live any more.
	view := AppVersion{Version: live, Live: true}
	if _, stopped, err := svc.restartLive(ctx, admin, "acme", view, apps.Spec{}); KindOf(err) != Conflict || stopped {
		t.Fatalf("restart of a copy that is not live: stopped %v, %v", stopped, err)
	}
	now, _ := svc.appLiveInstance(ctx, "acme")
	if !runner.running("acme", now) {
		t.Fatal("the live copy stopped")
	}
	// A normal restart runs the live copy with its settings.
	if _, err := svc.RestartApp(ctx, admin, "acme", ""); err != nil {
		t.Fatal(err)
	}
	if !runner.running("acme", now) || runner.spec("acme", now).Secrets["API_KEY"] != acmeSecret || svc.deploys.Current("acme") != v1 {
		t.Fatal("not running with its settings after a restart")
	}
}

// A change of settings makes room for its copy: previews go first, then
// copies that still drain after an earlier change; the live one stays.
func TestAppSettingsMakeRoomForTheirCopy(t *testing.T) {
	svc, runner, _, v1 := appSettingsService(t)
	ctx := context.Background()
	appDrain = time.Hour
	v2, _ := buildApp(t, svc, false)
	v3, _ := buildApp(t, svc, false)
	for _, v := range []string{v2, v3} {
		svc.appSites.mu.Lock()
		svc.appSites.previews["acme/"+v] = &appPreview{starting: true, lastSeen: time.Now()}
		svc.appSites.mu.Unlock()
		svc.startPreview("acme", v)
	}
	// Live, two previews and a copy that drains after the first change.
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "A", Value: ptr("1")}}); err != nil {
		t.Fatal(err)
	}
	if !runner.running("acme", v1) || !runner.running("acme", v2) || !runner.running("acme", v3) {
		t.Fatal("setup: a copy is missing")
	}
	// Two quick changes more: each needs room.
	for i := 2; i <= 3; i++ {
		if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "A", Value: ptr(strings.Repeat("x", i))}}); err != nil {
			t.Fatalf("change %d: %v", i, err)
		}
		live, _ := svc.appLiveInstance(ctx, "acme")
		if live != appInstanceName(v1, i) || !runner.running("acme", live) {
			t.Fatalf("change %d: live %s", i, live)
		}
	}
	list, _ := runner.List(ctx)
	if len(list) > apps.MaxVersionsPerApp {
		t.Fatalf("%d copies", len(list))
	}
	// When nothing can go, the answer says so plainly and nothing changes.
	runner.mu.Lock()
	for i := range 3 {
		k := "acme/busy" + strconv.Itoa(i)
		runner.instances[k] = &apps.Instance{App: "acme", Version: "busy" + strconv.Itoa(i), State: apps.StateRunning, Desired: apps.DesiredRunning}
	}
	runner.mu.Unlock()
	svc.appSites.mu.Lock()
	for i := range 3 {
		svc.appSites.inFlight["acme/busy"+strconv.Itoa(i)] = true
	}
	svc.appSites.mu.Unlock()
	_, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "A", Value: ptr("y")}})
	if KindOf(err) != Conflict || !strings.Contains(err.Error(), "the most it may") || !strings.Contains(err.Error(), "try again in a few seconds") {
		t.Fatalf("no room: %v", err)
	}
}

// Versions stopped by hand are not let go to make room: the answer names
// them and does not ask to try again, which would not help.
func TestAppSettingsNameStoppedCopies(t *testing.T) {
	svc, runner, _, v1 := appSettingsService(t)
	ctx := context.Background()
	var stopped []string
	for range 3 {
		v, err := buildApp(t, svc, false)
		if err != nil {
			t.Fatal(err)
		}
		stopped = append(stopped, v)
	}
	// As after a restart of the panel: known to the app service, stopped,
	// not used lately.
	runner.mu.Lock()
	for _, v := range stopped {
		runner.instances["acme/"+v] = &apps.Instance{App: "acme", Version: v, State: apps.StateStopped, Desired: apps.DesiredStopped}
	}
	runner.mu.Unlock()
	svc.appSites.mu.Lock()
	for _, v := range stopped {
		svc.appSites.previews["acme/"+v] = &appPreview{lastSeen: time.Now()}
	}
	svc.appSites.mu.Unlock()

	_, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "A", Value: ptr("1")}})
	if KindOf(err) != Conflict {
		t.Fatalf("not refused: %v", err)
	}
	msg := err.Error()
	for _, v := range stopped {
		if !strings.Contains(msg, v) {
			t.Errorf("%s not named: %s", v, msg)
		}
	}
	if !strings.Contains(msg, "stopped by hand") || strings.Contains(msg, "try again") {
		t.Fatalf("message: %s", msg)
	}
	// Nothing was let go and nothing changed.
	if !runner.running("acme", v1) {
		t.Fatal("the live version was touched")
	}
	runner.mu.Lock()
	for _, v := range stopped {
		if runner.instances["acme/"+v] == nil {
			t.Errorf("%s was let go", v)
		}
	}
	runner.mu.Unlock()
	if got, _ := svc.appLiveInstance(ctx, "acme"); got != v1 {
		t.Fatalf("live instance %q", got)
	}
	if row, _ := svc.store.AppEnv(ctx, "acme"); len(row.Variables) != 0 {
		t.Fatalf("variables stored: %+v", row.Variables)
	}
}

// Going live after quick changes of settings makes room as a change does:
// the copies that drain go, the live one stays until the switch.
func TestMakeLiveMakesRoomForItsCopy(t *testing.T) {
	svc, runner, _, v1 := appSettingsService(t)
	ctx := context.Background()
	appDrain = time.Hour
	v2, _ := buildApp(t, svc, false)
	v3, _ := buildApp(t, svc, false)
	svc.appSites.mu.Lock()
	svc.appSites.previews["acme/"+v2] = &appPreview{starting: true, lastSeen: time.Now()}
	svc.appSites.mu.Unlock()
	svc.startPreview("acme", v2)
	for i := 1; i <= 2; i++ {
		if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "A", Value: ptr(strconv.Itoa(i))}}); err != nil {
			t.Fatal(err)
		}
	}
	live := appInstanceName(v1, 2)
	if got, _ := svc.appLiveInstance(ctx, "acme"); got != live {
		t.Fatalf("live instance %q", got)
	}
	list, _ := runner.List(ctx)
	if len(list) != apps.MaxVersionsPerApp || !runner.running("acme", v1) || !runner.running("acme", appInstanceName(v1, 1)) || !runner.running("acme", v2) {
		t.Fatalf("setup: %d copies", len(list))
	}
	// letGo is the one place of the rule: what serves is never stopped.
	if svc.letGo(ctx, runner, "acme", live) {
		t.Fatal("letGo stopped the live copy")
	}

	if _, err := svc.MakeLive(ctx, admin, "acme", v3); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.appLiveInstance(ctx, "acme"); got != v3 || !runner.running("acme", v3) {
		t.Fatalf("live instance %q", got)
	}
	// The oldest copy that drained made room; the one live before drains
	// now and the preview stays.
	if runner.running("acme", v1) {
		t.Fatal("the oldest draining copy is still there")
	}
	if !runner.running("acme", live) || !runner.running("acme", v2) {
		t.Fatal("the copy live before or the preview was let go")
	}
	if list, _ := runner.List(ctx); len(list) > apps.MaxVersionsPerApp {
		t.Fatalf("%d copies", len(list))
	}
}

// A switch interrupted between moving "current" and forgetting the old
// copy's name leaves nothing wrong: the stored name belongs to another
// release and is ignored, so the new version serves and the old copy goes.
func TestInterruptedSwitchLeavesNoStaleName(t *testing.T) {
	svc, runner, web, v1 := appSettingsService(t)
	ctx := context.Background()
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "A", Value: ptr("1")}}); err != nil {
		t.Fatal(err)
	}
	old, _ := svc.appLiveInstance(ctx, "acme")
	v2, _ := buildApp(t, svc, false)
	// What makeAppLive did before it was interrupted.
	row, _ := svc.store.AppVersion(ctx, "acme", v2)
	set, _ := svc.store.SiteApp(ctx, "acme")
	_, env, _ := svc.loadAppEnv(ctx, "acme")
	in, err := runner.Run(ctx, "acme", v2, appSpec(set, row, env))
	if err != nil {
		t.Fatal(err)
	}
	svc.markApp(ctx, "acme", v2, store.AppVersionReady, "", in.Upstream)
	if _, err := svc.deploys.Rollback("acme", v2); err != nil {
		t.Fatal(err)
	}
	// The panel restarts.
	svc.appSites.mu.Lock()
	svc.appSites.previews, svc.appSites.draining, svc.appSites.started = map[string]*appPreview{}, map[string]time.Time{}, time.Now()
	svc.appSites.mu.Unlock()
	if got, _ := svc.appLiveInstance(ctx, "acme"); got != v2 {
		t.Fatalf("live %s", got)
	}
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.Sync(ctx, System); err != nil { // as at the start of the panel
		t.Fatal(err)
	}
	if !runner.running("acme", v2) || runner.running("acme", old) || !strings.Contains(appConfig(web), in.Upstream) {
		t.Fatalf("v2 %v, old copy %v", runner.running("acme", v2), runner.running("acme", old))
	}
	// Going back to v1 runs it under its own name.
	if _, err := svc.MakeLive(ctx, admin, "acme", v1); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.appLiveInstance(ctx, "acme"); got != v1 || !runner.running("acme", v1) {
		t.Fatalf("live %s", got)
	}
}

func TestWarnOnce(t *testing.T) {
	svc, _, _ := newService(t)
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	for range 3 {
		svc.warnOnce("acme", "unreadable variables", "cannot run")
	}
	svc.warnOnce("acme", "", "")
	svc.warnOnce("acme", "unreadable variables", "cannot run")
	if n := strings.Count(buf.String(), "cannot run"); n != 2 {
		t.Fatalf("logged %d times: %s", n, buf.String())
	}
}
