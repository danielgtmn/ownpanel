package panel

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/ownpanel/templates"
)

// failingDBRunner is a dbRunner whose databases fail to start while
// failDB is set, and wait for hold to be closed while it is set.
type failingDBRunner struct {
	*dbRunner
	failDB atomic.Bool
	hold   atomic.Pointer[chan struct{}]
}

// holdDatabases keeps databases from starting until the returned function
// is called.
func (r *failingDBRunner) holdDatabases() func() {
	ch := make(chan struct{})
	r.hold.Store(&ch)
	var once sync.Once
	return func() { once.Do(func() { r.hold.Store(nil); close(ch) }) }
}

func (r *failingDBRunner) Run(ctx context.Context, app, version string, spec apps.Spec) (apps.Instance, error) {
	if h := r.hold.Load(); spec.Engine != "" && h != nil {
		select {
		case <-*h:
		case <-ctx.Done():
			return apps.Instance{}, ctx.Err()
		}
	}
	if spec.Engine != "" && r.failDB.Load() {
		return apps.Instance{}, &apps.Error{Status: 400, Message: "no room for it"}
	}
	return r.dbRunner.Run(ctx, app, version, spec)
}

// notesTemplate is a template of the tests: a database, an input, a
// generated secret, the site's address, a user and memory.
func notesTemplate() templates.Template {
	return templates.Template{
		ID: "notes", Name: "Notes", Summary: "Notes", Category: "productivity", Website: "https://example.com", License: "MIT",
		Image: "docker.io/acme/notes:1.2", Port: 3000, User: "10001:10001", MemoryMB: 256,
		Health:    templates.Health{Path: "/health", StartSeconds: 30},
		Databases: []templates.Database{{Name: "db", Engine: "postgres", Major: "17"}},
		Env: map[string]templates.Var{
			"APP_SECRET":     {Generate: 32, Secret: true},
			"BASE_URL":       {Value: "{{site.url}}"},
			"ADMIN_PASSWORD": {Value: "{{input.ADMIN_PASSWORD}}", Secret: true},
			"ADMIN_USER":     {Value: "{{input.ADMIN_USER}}"},
		},
		Links: map[string]map[string]string{"db": {"PGHOST": "host", "PGPASSWORD": "password"}},
		Inputs: []templates.Input{
			{Name: "ADMIN_USER", Label: "Admin user name", Kind: templates.InputText, Default: "admin"},
			{Name: "ADMIN_PASSWORD", Label: "Admin password", Kind: templates.InputPassword, Required: true},
		},
		Icon: []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"/>`), Readme: "# Notes\n",
	}
}

// templateService is a panel that runs builds, apps and databases, with
// the notes template and a member bob.
func templateService(t *testing.T) (*Service, *failingDBRunner) {
	t.Helper()
	svc, r := dbService(t)
	fr := &failingDBRunner{dbRunner: r}
	svc.apps = fr
	svc.templates = []templates.Template{notesTemplate()}
	addUser(t, svc, "bob", store.RoleMember)
	svc.runner.poll = time.Hour // runs must wake the runner
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); svc.RunBuilds(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return svc, fr
}

// waitInstall waits until the install of site ended.
func waitInstall(t *testing.T, svc *Service, site string) {
	t.Helper()
	svc.installs.wait(context.Background(), site, 30*time.Second)
	if !svc.installs.start(site) {
		t.Fatalf("the install of %s did not end", site)
	}
	svc.installs.end(site)
}

// notesPassword is made when the tests run, so the repository holds no
// text that looks like a password.
var notesPassword = strings.Join([]string{"correct", "horse", "battery"}, " ")

func TestInstallTemplate(t *testing.T) {
	svc, r := templateService(t)
	ctx := context.Background()

	list, err := svc.Templates(ctx, bob)
	if err != nil || len(list) != 1 || list[0].ID != "notes" || !list[0].NeedsDomain || list[0].IconURL != "/api/templates/notes/icon.svg" ||
		len(list[0].Inputs) != 2 || list[0].Databases[0].EngineLabel != "PostgreSQL" {
		t.Fatalf("templates: %+v %v", list, err)
	}
	if _, err := svc.Templates(ctx, Actor{}); KindOf(err) != Unauthenticated {
		t.Errorf("anonymous: %v", err)
	}
	if _, err := svc.Template(ctx, bob, "nope"); KindOf(err) != NotFound {
		t.Errorf("unknown: %v", err)
	}

	got, err := svc.InstallTemplate(ctx, bob, "notes", InstallRequest{Site: "notes", Domain: "Notes.Example.com",
		Inputs: map[string]string{"ADMIN_PASSWORD": notesPassword}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Site.Name != "notes" || len(got.Databases) != 1 || got.Databases[0] != "notes-db" || got.Site.App == nil ||
		got.Site.App.User != "10001:10001" || got.Site.App.MemoryBytes != 256<<20 || got.Site.App.HealthTimeoutSeconds != 30 {
		t.Fatalf("installed: %+v", got)
	}
	waitInstall(t, svc, "notes")
	if _, err := svc.store.TemplateInstall(ctx, "notes"); err == nil {
		t.Error("the finished install is still recorded")
	}
	v := waitVersions(t, svc, bob, "notes", 1)
	if v.Owner != "bob" {
		t.Errorf("owner %q", v.Owner)
	}
	spec := liveSpec(t, svc, r.dbRunner, "notes")
	if spec.User != "10001:10001" || spec.Limits.MemoryBytes != 256<<20 || spec.Port != 3000 || spec.Health == nil || spec.Health.Path != "/health" {
		t.Errorf("spec %+v", spec)
	}
	if spec.Env["BASE_URL"] != "https://notes.example.com" || spec.Env["ADMIN_USER"] != "admin" || spec.Env["PGHOST"] != "/run/ownpanel/db/notes-db" ||
		spec.Secrets["ADMIN_PASSWORD"] != notesPassword || len(spec.Secrets["APP_SECRET"]) != 43 || len(spec.Secrets["PGPASSWORD"]) != 43 ||
		len(spec.Uses) != 1 || spec.Uses[0] != "notes-db" {
		t.Errorf("variables: env %v, uses %v, secrets %d", spec.Env, spec.Uses, len(spec.Secrets))
	}
	db, err := svc.Database(ctx, bob, "notes-db")
	if err != nil || db.State != store.DatabaseReady || len(db.Links) != 1 {
		t.Fatalf("database %+v %v", db, err)
	}
	acts, _ := svc.store.Activities(ctx, 50)
	var installed bool
	for _, a := range acts {
		if strings.Contains(a.Detail, notesPassword) || strings.Contains(a.Detail, spec.Secrets["APP_SECRET"]) || strings.Contains(a.Detail, spec.Secrets["PGPASSWORD"]) {
			t.Errorf("a secret in the activity: %+v", a)
		}
		if a.Action == "template.install" && a.Target == "notes" && a.Detail == "notes, databases notes-db" {
			installed = true
		}
	}
	if !installed {
		t.Errorf("no activity entry: %+v", acts)
	}

	// Changing the app's settings keeps its user and memory.
	port := 3000
	if _, err := svc.SetSiteAppSettings(ctx, bob, "notes", AppSettingsInput{HealthPath: "/health", HealthTimeoutSeconds: 30, Port: &port}); err != nil {
		t.Fatal(err)
	}
	if set, _ := svc.store.SiteApp(ctx, "notes"); set.User != "10001:10001" || set.MemoryBytes != 256<<20 {
		t.Errorf("settings after a change: %+v", set)
	}

	// Taken names: the site, and the database of another site's name.
	if _, err := svc.InstallTemplate(ctx, bob, "notes", InstallRequest{Site: "notes", Domain: "n2.example.com",
		Inputs: map[string]string{"ADMIN_PASSWORD": notesPassword}}); KindOf(err) != Conflict {
		t.Errorf("taken: %v", err)
	}
	if _, err := svc.SaveSite(ctx, bob, "other-db", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.InstallTemplate(ctx, bob, "notes", InstallRequest{Site: "other", Domain: "other.example.com",
		Inputs: map[string]string{"ADMIN_PASSWORD": notesPassword}}); KindOf(err) != Conflict {
		t.Errorf("database name taken: %v", err)
	}
	if _, err := svc.store.Site(ctx, "other"); err == nil {
		t.Error("a site was created although its database name is taken")
	}
}

// Inputs and names are checked before anything is created.
func TestInstallTemplateInvalid(t *testing.T) {
	svc, _ := templateService(t)
	ctx := context.Background()
	pw := map[string]string{"ADMIN_PASSWORD": notesPassword}
	for _, c := range []struct {
		why string
		in  InstallRequest
	}{
		{"no password", InstallRequest{Site: "a", Domain: "a.example.com"}},
		{"short password", InstallRequest{Site: "a", Domain: "a.example.com", Inputs: map[string]string{"ADMIN_PASSWORD": "short"}}},
		{"unknown input", InstallRequest{Site: "a", Domain: "a.example.com", Inputs: map[string]string{"ADMIN_PASSWORD": notesPassword, "X": "1"}}},
		{"no domain", InstallRequest{Site: "a", Inputs: pw}},
		{"bad domain", InstallRequest{Site: "a", Domain: "not a domain", Inputs: pw}},
		{"bad name", InstallRequest{Site: "A b", Domain: "a.example.com", Inputs: pw}},
		{"name too long for its database", InstallRequest{Site: strings.Repeat("a", 61), Domain: "a.example.com", Inputs: pw}},
	} {
		_, err := svc.InstallTemplate(ctx, bob, "notes", c.in)
		if KindOf(err) != Invalid {
			t.Errorf("%s: %v", c.why, err)
		}
		if err != nil && strings.Contains(err.Error(), notesPassword) {
			t.Errorf("%s: the password in the error", c.why)
		}
	}
	if sites, _ := svc.store.Sites(ctx); len(sites) != 1 { // acme of the fixture
		t.Errorf("sites: %+v", sites)
	}
	if dbs, _ := svc.store.Databases(ctx); len(dbs) != 0 {
		t.Errorf("databases: %+v", dbs)
	}
}

// Who may create a site and a database may install a template.
func TestInstallTemplatePermissions(t *testing.T) {
	svc, _ := templateService(t)
	ctx := context.Background()
	in := InstallRequest{Site: "x", Domain: "x.example.com", Inputs: map[string]string{"ADMIN_PASSWORD": notesPassword}}
	for _, c := range []struct {
		a    Actor
		want Kind
	}{
		{Actor{}, Unauthenticated},
		{Actor{UserID: bob.UserID, Name: "bob", Via: ViaToken, ReadOnly: true}, Forbidden},
		{Actor{UserID: bob.UserID, Name: "bob", Via: ViaToken, Sites: []string{"x"}}, Forbidden},
		{System, Forbidden},
	} {
		if _, err := svc.InstallTemplate(ctx, c.a, "notes", in); KindOf(err) != c.want {
			t.Errorf("%+v: %v, want %v", c.a, err, c.want)
		}
	}
	if _, err := svc.InstallTemplate(ctx, bob, "nope", in); KindOf(err) != NotFound {
		t.Errorf("unknown template: %v", err)
	}
	if _, err := svc.store.Site(ctx, "x"); err == nil {
		t.Error("a site was created")
	}
}

// A step that fails, before or after the answer, removes what was
// created, and the install keeps why.
func TestInstallTemplateRollback(t *testing.T) {
	svc, r := templateService(t)
	ctx := context.Background()
	in := InstallRequest{Site: "notes", Domain: "notes.example.com", Inputs: map[string]string{"ADMIN_PASSWORD": notesPassword}}
	gone := func(step string) {
		t.Helper()
		if _, err := svc.store.Site(ctx, "notes"); err == nil {
			t.Errorf("%s: the site is still there", step)
		}
		if _, err := svc.store.Database(ctx, "notes-db"); err == nil {
			t.Errorf("%s: the database is still there", step)
		}
		if runs, _ := svc.store.SiteRuns(ctx, "notes", 10); len(runs) != 0 {
			t.Errorf("%s: a build was started: %+v", step, runs)
		}
	}
	// failedAfter installs, expects the answer, then the failure.
	carol := addUser(t, svc, "carol", store.RoleMember)
	other := Actor{UserID: carol.ID, Name: "carol", Via: ViaSession}
	failedAfter := func(step, why string) {
		t.Helper()
		if _, err := svc.InstallTemplate(ctx, bob, "notes", in); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		waitInstall(t, svc, "notes")
		gone(step)
		st, err := svc.TemplateInstallOf(ctx, bob, "notes")
		if err != nil || st.State != store.TemplateInstallFailed || st.TemplateName != "Notes" ||
			!strings.Contains(st.Message, "nothing of it was kept") || !strings.Contains(st.Message, why) ||
			strings.Contains(st.Message, notesPassword) {
			t.Errorf("%s: %+v %v", step, st, err)
		}
		if _, err := svc.TemplateInstallOf(ctx, other, "notes"); KindOf(err) != NotFound {
			t.Errorf("%s: someone else sees the install: %v", step, err)
		}
	}

	// The database does not start.
	r.failDB.Store(true)
	failedAfter("database", "could not be created")
	r.failDB.Store(false)

	// The link is refused (more variables than a link may set).
	bad := notesTemplate()
	bad.Links = map[string]map[string]string{"db": {}}
	for i := range MaxDatabaseLinkVariables + 1 {
		bad.Links["db"]["V"+string(rune('A'+i))] = "host"
	}
	svc.templates = []templates.Template{bad}
	failedAfter("link", "variables")
	svc.templates = []templates.Template{notesTemplate()}

	// Neither the site nor its database can be deleted while it is being
	// installed: the install would go on with, or undo, another of the
	// same name made meanwhile (TestInstallTemplateReplaced).
	release := r.holdDatabases()
	if _, err := svc.InstallTemplate(ctx, bob, "notes", in); err != nil {
		t.Fatal(err)
	}
	for what, err := range map[string]error{
		"site":           svc.DeleteSite(ctx, bob, "notes"),
		"site by admin":  svc.DeleteSite(ctx, admin, "notes"),
		"site with data": svc.DeleteSiteWith(ctx, bob, "notes", DeleteSiteInput{}),
		"database":       svc.DeleteDatabase(ctx, bob, "notes-db", DeleteDatabaseInput{DeleteData: true, Unlink: true}),
	} {
		if KindOf(err) != Conflict || CodeOf(err) != CodeInstalling || !strings.Contains(err.Error(), "wait until that is done") {
			t.Errorf("deleting the %s while it is installed: %v", what, err)
		}
	}
	release()
	waitInstall(t, svc, "notes")
	if _, err := svc.store.Site(ctx, "notes"); err != nil {
		t.Fatalf("the install did not finish: %v", err)
	}
	if err := svc.DeleteSiteWith(ctx, bob, "notes", DeleteSiteInput{Databases: []string{"notes-db"}, DeleteData: true}); err != nil {
		t.Fatalf("deleting after the install: %v", err)
	}

	// Installing again replaces the failed install.
	if _, err := svc.InstallTemplate(ctx, bob, "notes", in); err != nil {
		t.Fatal(err)
	}
	waitInstall(t, svc, "notes")
	if _, err := svc.TemplateInstallOf(ctx, bob, "notes"); KindOf(err) != NotFound {
		t.Errorf("after a good install: %v", err)
	}
	if err := svc.DeleteSiteWith(ctx, bob, "notes", DeleteSiteInput{Databases: []string{"notes-db"}, DeleteData: true}); err != nil {
		t.Fatal(err)
	}

	// The site's domain is taken: nothing is created at all.
	if _, err := svc.SaveSite(ctx, admin, "taken", []string{"notes.example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.InstallTemplate(ctx, bob, "notes", in); KindOf(err) != Invalid {
		t.Errorf("domain taken: %v", err)
	}
	gone("domain")
	if _, err := svc.store.TemplateInstall(ctx, "notes"); err == nil {
		t.Error("domain: an install was recorded")
	}
	acts, _ := svc.store.Activities(ctx, 50)
	var failed int
	for _, a := range acts {
		if strings.Contains(a.Detail, notesPassword) {
			t.Errorf("the password in the activity: %+v", a)
		}
		if a.Action == "template.install-failed" {
			failed++
			// Short, like the failure before the answer: the template and
			// the step.
			if a.Detail != "notes, step databases" && a.Detail != "notes, step links" {
				t.Errorf("the failure's detail: %q", a.Detail)
			}
		}
	}
	if failed != 2 {
		t.Errorf("%d failed installs in the activity: %+v", failed, acts)
	}
}

// The answer comes before the database runs; the site's page shows how
// far it got, and a retry hears that it is being installed.
func TestInstallTemplateInBackground(t *testing.T) {
	svc, r := templateService(t)
	ctx := context.Background()
	in := InstallRequest{Site: "notes", Domain: "notes.example.com", Inputs: map[string]string{"ADMIN_PASSWORD": notesPassword}}
	release := r.holdDatabases()
	defer release()
	got, err := svc.InstallTemplate(ctx, bob, "notes", in)
	if err != nil {
		t.Fatal(err)
	}
	st := got.Site.Install
	if st == nil || st.State != store.TemplateInstalling || st.Step != InstallStepDatabases || st.Template != "notes" ||
		len(st.Databases) != 1 || st.Databases[0].Name != "notes-db" || st.Databases[0].State != store.DatabaseCreating {
		t.Fatalf("answer: %+v", st)
	}
	if _, err := svc.InstallTemplate(ctx, bob, "notes", in); KindOf(err) != Conflict || CodeOf(err) != CodeInstalling || !strings.Contains(err.Error(), "being installed") {
		t.Errorf("retry: %v", err)
	}
	if v, err := svc.TemplateInstallOf(ctx, bob, "notes"); err != nil || v.State != store.TemplateInstalling {
		t.Errorf("install: %+v %v", v, err)
	}
	if v, err := svc.WaitTemplateInstall(ctx, bob, "notes", 10*time.Millisecond); err != nil || v == nil || v.State != store.TemplateInstalling {
		t.Errorf("wait while held: %+v %v", v, err)
	}
	if v, _ := svc.Site(ctx, admin, "notes"); v.Install == nil {
		t.Error("an administrator does not see the install")
	}
	if v, _ := svc.Site(ctx, admin, "acme"); v.Install != nil {
		t.Errorf("another site shows an install: %+v", v.Install)
	}
	release()
	if v, err := svc.WaitTemplateInstall(ctx, bob, "notes", time.Minute); err != nil || v != nil {
		t.Errorf("wait: %+v %v", v, err)
	}
	v := waitVersions(t, svc, bob, "notes", 1)
	if v.Install != nil {
		t.Errorf("still installing: %+v", v.Install)
	}
	if db, err := svc.Database(ctx, bob, "notes-db"); err != nil || len(db.Links) != 1 {
		t.Errorf("database %+v %v", db, err)
	}
}

// A restart of the panel goes on with an install after its answer, and
// undoes one that stopped before it.
func TestInstallTemplateResume(t *testing.T) {
	svc, _ := templateService(t)
	svc.installPoll = 10 * time.Millisecond
	ctx := context.Background()
	tpl := notesTemplate()
	settings := AppSettings{HealthPath: "/health", HealthTimeoutSeconds: 30, Port: 3000, Image: tpl.Image}
	// What a panel stopped after the answer left: the install, the site
	// and its database, which the reconcile loop starts again.
	if _, err := svc.store.StartTemplateInstall(ctx, store.TemplateInstall{Site: "notes", Template: "notes", OwnerID: bob.UserID,
		Databases: []string{"notes-db"}, Step: InstallStepDatabases}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveSite(ctx, bob, "notes", []string{"notes.example.com"}, &settings); err != nil && KindOf(err) != NotSynced {
		t.Fatal(err)
	}
	sealed, err := svc.sealDatabasePassword(generateDatabasePassword())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.CreateDatabase(ctx, store.Database{Name: "notes-db", OwnerID: bob.UserID, Engine: "postgres", Major: "17",
		Version: "v17", Password: sealed}); err != nil {
		t.Fatal(err)
	}
	if err := svc.recordInstallSite(ctx, "notes"); err != nil {
		t.Fatal(err)
	}
	if err := svc.recordInstallDatabases(ctx, "notes", []string{"notes-db"}); err != nil {
		t.Fatal(err)
	}
	svc.resumeTemplateInstalls(ctx)
	if _, err := svc.InstallTemplate(ctx, bob, "notes", InstallRequest{Site: "notes", Domain: "n.example.com",
		Inputs: map[string]string{"ADMIN_PASSWORD": notesPassword}}); KindOf(err) != Conflict || !strings.Contains(err.Error(), "being installed") {
		t.Errorf("retry while it goes on: %v", err)
	}
	svc.startCreating("notes-db") // what reconcileDatabases does
	waitInstall(t, svc, "notes")
	waitVersions(t, svc, bob, "notes", 1)
	if db, err := svc.Database(ctx, bob, "notes-db"); err != nil || len(db.Links) != 1 {
		t.Errorf("database %+v %v", db, err)
	}
	if _, err := svc.store.TemplateInstall(ctx, "notes"); err == nil {
		t.Error("the finished install is still recorded")
	}

	// Stopped before the answer: undone, except what is not its own.
	if _, err := svc.SaveSite(ctx, admin, "half-db", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.StartTemplateInstall(ctx, store.TemplateInstall{Site: "half", Template: "notes", OwnerID: bob.UserID,
		Databases: []string{"half-db"}, Step: InstallStepSite}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveSite(ctx, bob, "half", nil, &settings); err != nil && KindOf(err) != NotSynced {
		t.Fatal(err)
	}
	svc.resumeTemplateInstalls(ctx)
	waitInstall(t, svc, "half")
	if _, err := svc.store.Site(ctx, "half"); err == nil {
		t.Error("the half-made site is still there")
	}
	if _, err := svc.store.Site(ctx, "half-db"); err != nil {
		t.Error("a site the install did not make was removed")
	}
	if st, err := svc.TemplateInstallOf(ctx, bob, "half"); err != nil || st.State != store.TemplateInstallFailed || !strings.Contains(st.Message, "panel stopped") {
		t.Errorf("half: %+v %v", st, err)
	}

	// Failed installs are forgotten after a while.
	svc.now = func() time.Time { return time.Now().Add(failedInstallKept + time.Hour) }
	if _, err := svc.TemplateInstallOf(ctx, bob, "half"); KindOf(err) != NotFound {
		t.Errorf("an old failure: %v", err)
	}
	svc.resumeTemplateInstalls(ctx)
	if _, err := svc.store.TemplateInstall(ctx, "half"); err == nil {
		t.Error("an old failure is kept")
	}
}

// The install goes on with, and undoes, only the site and databases it
// created: when one was replaced by another of the same name (which the
// panel refuses while it runs, so here behind its back), it fails and
// leaves the other alone.
func TestInstallTemplateReplaced(t *testing.T) {
	svc, r := templateService(t)
	ctx := context.Background()
	in := InstallRequest{Site: "notes", Domain: "notes.example.com", Inputs: map[string]string{"ADMIN_PASSWORD": notesPassword}}
	tpl := notesTemplate()
	settings := AppSettings{HealthPath: "/health", HealthTimeoutSeconds: 30, Port: 3000, Image: tpl.Image}
	carol := addUser(t, svc, "carol", store.RoleMember)
	carolA := Actor{UserID: carol.ID, Name: "carol", Via: ViaSession}
	// replaceSite deletes the site behind the panel's back and makes
	// another of the name, as owner, an app (CreatedAt differs: whole
	// seconds).
	replaceSite := func(owner Actor) store.Site {
		t.Helper()
		old, err := svc.store.Site(ctx, "notes")
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.store.DeleteSite(ctx, "notes"); err != nil {
			t.Fatal(err)
		}
		for time.Now().Unix() <= old.CreatedAt.Unix() {
			time.Sleep(20 * time.Millisecond)
		}
		if _, err := svc.saveSite(ctx, owner, "notes", nil, &settings); err != nil && KindOf(err) != NotSynced {
			t.Fatal(err)
		}
		st, err := svc.store.Site(ctx, "notes")
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	// untouched checks that the other site is still there, not linked and
	// not built.
	untouched := func(step string, want store.Site) {
		t.Helper()
		st, err := svc.store.Site(ctx, "notes")
		if err != nil || st.OwnerID != want.OwnerID || !st.CreatedAt.Equal(want.CreatedAt) {
			t.Errorf("%s: the other site: %+v %v", step, st, err)
		}
		if links, _ := svc.store.SiteDatabaseLinks(ctx, "notes"); len(links["notes"]) != 0 {
			t.Errorf("%s: the other site was linked: %+v", step, links)
		}
		if runs, _ := svc.store.SiteRuns(ctx, "notes", 10); len(runs) != 0 {
			t.Errorf("%s: the other site was built: %+v", step, runs)
		}
	}
	failedWith := func(step string, a Actor, why string) {
		t.Helper()
		st, err := svc.TemplateInstallOf(ctx, a, "notes")
		if err != nil || st.State != store.TemplateInstallFailed || !strings.Contains(st.Message, why) {
			t.Errorf("%s: %+v %v", step, st, err)
		}
	}

	// The owner replaces the site: the install's database goes, the new
	// site stays.
	release := r.holdDatabases()
	if _, err := svc.InstallTemplate(ctx, bob, "notes", in); err != nil {
		t.Fatal(err)
	}
	other := replaceSite(bob)
	release()
	waitInstall(t, svc, "notes")
	untouched("owner", other)
	failedWith("owner", bob, "replaced")
	if _, err := svc.store.Database(ctx, "notes-db"); err == nil {
		t.Error("owner: the install's database is still there")
	}
	if err := svc.DeleteSite(ctx, bob, "notes"); err != nil {
		t.Fatal(err)
	}

	// An administrator installs; another person's site takes the name.
	release = r.holdDatabases()
	if _, err := svc.InstallTemplate(ctx, admin, "notes", in); err != nil {
		t.Fatal(err)
	}
	other = replaceSite(carolA)
	release()
	waitInstall(t, svc, "notes")
	untouched("someone else", other)
	failedWith("someone else", admin, "replaced")
	if err := svc.DeleteSite(ctx, carolA, "notes"); err != nil {
		t.Fatal(err)
	}

	// The database is made again: the new one keeps its data, the
	// install's site goes.
	release = r.holdDatabases()
	if _, err := svc.InstallTemplate(ctx, bob, "notes", in); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.DeleteDatabase(ctx, "notes-db"); err != nil {
		t.Fatal(err)
	}
	sealed, err := svc.sealDatabasePassword(generateDatabasePassword())
	if err != nil {
		t.Fatal(err)
	}
	again, err := svc.store.CreateDatabase(ctx, store.Database{Name: "notes-db", OwnerID: bob.UserID, Engine: "postgres", Major: "17", Version: "v17", Password: sealed})
	if err != nil {
		t.Fatal(err)
	}
	release()
	waitInstall(t, svc, "notes")
	failedWith("database", bob, "replaced")
	if d, err := svc.store.Database(ctx, "notes-db"); err != nil || d.ID != again.ID {
		t.Errorf("database: the new one was deleted: %+v %v", d, err)
	}
	if _, err := svc.store.Site(ctx, "notes"); err == nil {
		t.Error("database: the install's site is still there")
	}
}

// Undoing an install after a restart never overlaps creating one of its
// databases, which the reconcile loop goes on with: it waits for the
// creation to end, then deletes it.
func TestInstallTemplateUndoWaitsForCreation(t *testing.T) {
	svc, r := templateService(t)
	ctx := context.Background()
	if _, err := svc.store.StartTemplateInstall(ctx, store.TemplateInstall{Site: "half", Template: "notes", OwnerID: bob.UserID,
		Databases: []string{"half-db"}, Step: InstallStepSite}); err != nil {
		t.Fatal(err)
	}
	sealed, err := svc.sealDatabasePassword(generateDatabasePassword())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.CreateDatabase(ctx, store.Database{Name: "half-db", OwnerID: bob.UserID, Engine: "postgres", Major: "17",
		Version: "v17", Password: sealed}); err != nil {
		t.Fatal(err)
	}
	release := r.holdDatabases()
	defer release()
	svc.startCreating("half-db") // what reconcileDatabases does
	svc.resumeTemplateInstalls(ctx)
	svc.installs.wait(ctx, "half", 100*time.Millisecond)
	if svc.installs.start("half") {
		t.Fatal("the undo did not wait for the creation")
	}
	if _, err := svc.store.Database(ctx, "half-db"); err != nil {
		t.Fatalf("deleted while it was created: %v", err)
	}
	release()
	waitInstall(t, svc, "half")
	if _, err := svc.store.Database(ctx, "half-db"); err == nil {
		t.Error("the database is still there")
	}
	list, err := r.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range list {
		if in.App == "half-db" {
			t.Errorf("the database still runs: %+v", in)
		}
	}
	// While the undo holds it, the reconcile loop does not start creating.
	release2 := svc.claimDatabase(ctx, "x")
	svc.startCreating("x")
	release2()
	if svc.dbWork.busy("x") {
		t.Error("a creation started while the database was claimed")
	}
}

// When the panel stops, an install after its answer is left as it is (not
// undone) and the next start goes on with it.
func TestInstallTemplateStopsWithThePanel(t *testing.T) {
	svc, r := templateService(t)
	svc.installPoll = 10 * time.Millisecond
	ctx := context.Background()
	runCtx, stop := context.WithCancel(ctx)
	svc.runCtx.Store(&runCtx)
	release := r.holdDatabases()
	defer release()
	if _, err := svc.InstallTemplate(ctx, bob, "notes", InstallRequest{Site: "notes", Domain: "notes.example.com",
		Inputs: map[string]string{"ADMIN_PASSWORD": notesPassword}}); err != nil {
		t.Fatal(err)
	}
	stop()
	waitInstall(t, svc, "notes")
	rec, err := svc.store.TemplateInstall(ctx, "notes")
	if err != nil || rec.State != store.TemplateInstalling {
		t.Fatalf("after the stop: %+v %v", rec, err)
	}
	if _, err := svc.store.Site(ctx, "notes"); err != nil {
		t.Fatalf("the site was removed: %v", err)
	}
	release()
	svc.resumeTemplateInstalls(ctx)
	waitInstall(t, svc, "notes")
	waitVersions(t, svc, bob, "notes", 1)
	if _, err := svc.store.TemplateInstall(ctx, "notes"); err == nil {
		t.Error("the finished install is still recorded")
	}
}

// Every template of the catalog installs through the panel.
func TestInstallBuiltinTemplates(t *testing.T) {
	svc, r := templateService(t)
	ctx := context.Background()
	svc.templates = nil
	for _, tpl := range templates.All() {
		inputs := map[string]string{}
		for _, in := range tpl.Inputs {
			switch in.Kind {
			case templates.InputPassword:
				inputs[in.Name] = notesPassword
			case templates.InputEmail:
				inputs[in.Name] = "admin@example.com"
			default:
				inputs[in.Name] = "admin"
			}
		}
		name := "t-" + tpl.ID
		got, err := svc.InstallTemplate(ctx, admin, tpl.ID, InstallRequest{Site: name, Domain: name + ".example.com", Inputs: inputs})
		if err != nil {
			t.Errorf("%s: %v", tpl.ID, err)
			continue
		}
		if len(got.Databases) != len(tpl.Databases) || got.Site.App.User != tpl.User {
			t.Errorf("%s: %+v", tpl.ID, got)
		}
		waitVersions(t, svc, admin, name, 1)
		if spec := liveSpec(t, svc, r.dbRunner, name); spec.User != tpl.User || spec.Limits.MemoryBytes != int64(tpl.MemoryMB)<<20 {
			t.Errorf("%s: user %q memory %d", tpl.ID, spec.User, spec.Limits.MemoryBytes)
		}
	}
}

// A link sets at most as many variables as the catalog allows.
func TestTemplateLinkLimit(t *testing.T) {
	if templates.MaxLinkVariables != MaxDatabaseLinkVariables {
		t.Errorf("templates allow %d variables per link, the panel %d", templates.MaxLinkVariables, MaxDatabaseLinkVariables)
	}
}
