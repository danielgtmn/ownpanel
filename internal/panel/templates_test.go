package panel

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/ownpanel/templates"
)

// failingDBRunner is a dbRunner whose databases fail to start while
// failDB is set.
type failingDBRunner struct {
	*dbRunner
	failDB atomic.Bool
}

func (r *failingDBRunner) Run(ctx context.Context, app, version string, spec apps.Spec) (apps.Instance, error) {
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

// A step that fails removes what was created.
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

	// The database does not start.
	r.failDB.Store(true)
	_, err := svc.InstallTemplate(ctx, bob, "notes", in)
	if err == nil || !strings.Contains(err.Error(), "nothing of it was kept") || strings.Contains(err.Error(), notesPassword) {
		t.Fatalf("database fails: %v", err)
	}
	gone("database")
	r.failDB.Store(false)

	// The link is refused (more variables than a link may set).
	bad := notesTemplate()
	bad.Links = map[string]map[string]string{"db": {}}
	for i := range MaxDatabaseLinkVariables + 1 {
		bad.Links["db"]["V"+string(rune('A'+i))] = "host"
	}
	svc.templates = []templates.Template{bad}
	if _, err := svc.InstallTemplate(ctx, bob, "notes", in); err == nil {
		t.Fatal("link fails: installed")
	}
	gone("link")

	// The site's domain is taken: nothing is created at all.
	svc.templates = []templates.Template{notesTemplate()}
	if _, err := svc.SaveSite(ctx, admin, "taken", []string{"notes.example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.InstallTemplate(ctx, bob, "notes", in); KindOf(err) != Invalid {
		t.Errorf("domain taken: %v", err)
	}
	gone("domain")
	acts, _ := svc.store.Activities(ctx, 50)
	for _, a := range acts {
		if strings.Contains(a.Detail, notesPassword) {
			t.Errorf("the password in the activity: %+v", a)
		}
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
