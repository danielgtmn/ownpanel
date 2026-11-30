package panel

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/ownpanel/templates"
)

// App templates (#243): installing one creates, in one step, an app site
// that runs the template's ready-made image (#238) with its port, health
// check, memory, user and variables, the databases it needs (#241) named
// "<site>-<name>", the links between them, and starts the first build.
// Afterwards they are ordinary resources.
//
// Installing is all or nothing up to the first build: when a step fails,
// what was created (the site, its databases and so their links) is
// removed again. The answer comes once the site and its databases exist;
// the databases start, are linked and the first build starts afterwards
// (#260, templateinstalls.go), and the site's page shows how far it got
// or, when it failed, why. The build itself runs like every build.
//
// Who may create a site and a database may install a template: not a
// read-only token, not one limited to sites. Values of variables, inputs
// and passwords never appear in activity entries, logs or errors.

// AppTemplate is a template as shown.
type AppTemplate struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Summary  string `json:"summary"`
	Category string `json:"category"`
	Website  string `json:"website"`
	License  string `json:"license"`
	// Image is the ready-made image the app runs, Port where it listens.
	Image string `json:"image"`
	Port  int    `json:"port"`
	// User is "UID:GID" it starts as ("" for its image's user).
	User string `json:"user,omitempty"`
	// MemoryMB is its memory limit (0 for the default).
	MemoryMB  int                `json:"memory_mb,omitempty"`
	Databases []TemplateDatabase `json:"databases"`
	Inputs    []TemplateInput    `json:"inputs"`
	// NeedsDomain: the app uses its address, so installing needs a
	// domain.
	NeedsDomain bool `json:"needs_domain"`
	// IconURL is where its icon is (an SVG image).
	IconURL string `json:"icon_url"`
	// Readme is what it is and the first steps after installing
	// (Markdown).
	Readme string `json:"readme"`
}

// TemplateDatabase is a database a template creates.
type TemplateDatabase struct {
	// Name is local to the template: installing creates "<site>-<name>".
	Name        string `json:"name"`
	Engine      string `json:"engine"`
	EngineLabel string `json:"engine_label"`
	Major       string `json:"major"`
}

// TemplateInput is a value asked for when installing.
type TemplateInput struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Help     string `json:"help,omitempty"`
	Kind     string `json:"kind"` // text, email or password
	Required bool   `json:"required"`
	Default  string `json:"default,omitempty"`
}

// InstallRequest installs a template (InstallTemplate).
type InstallRequest struct {
	// Site is the name of the new site; its databases are named after it.
	Site string `json:"site"`
	// Domain is the site's address; required when the template needs one
	// (AppTemplate.NeedsDomain), else optional.
	Domain string `json:"domain"`
	// Inputs are the values of the template's inputs, by name.
	Inputs map[string]string `json:"inputs"`
}

// String keeps the inputs (passwords among them) out of logs.
func (r InstallRequest) String() string { return "install " + r.Site }

// GoString is String.
func (r InstallRequest) GoString() string { return r.String() }

// TemplateInstall is what installing created.
type TemplateInstall struct {
	Site Site `json:"site"`
	// Databases are the names of the databases created for it.
	Databases []string `json:"databases"`
}

func (s *Service) catalog() []templates.Template {
	if s.templates != nil {
		return s.templates
	}
	return templates.All()
}

func (s *Service) findTemplate(id string) (templates.Template, error) {
	for _, t := range s.catalog() {
		if t.ID == id {
			return t, nil
		}
	}
	return templates.Template{}, errorf(NotFound, "template not found")
}

func templateView(t templates.Template) AppTemplate {
	v := AppTemplate{ID: t.ID, Name: t.Name, Summary: t.Summary, Category: t.Category, Website: t.Website, License: t.License,
		Image: t.Image, Port: t.Port, User: t.User, MemoryMB: t.MemoryMB, NeedsDomain: t.NeedsDomain(),
		IconURL: "/api/templates/" + t.ID + "/icon.svg", Readme: t.Readme,
		Databases: []TemplateDatabase{}, Inputs: []TemplateInput{}}
	for _, d := range t.Databases {
		v.Databases = append(v.Databases, TemplateDatabase{Name: d.Name, Engine: d.Engine, EngineLabel: databaseEngineLabel(d.Engine), Major: d.Major})
	}
	for _, in := range t.Inputs {
		kind := in.Kind
		if kind == "" {
			kind = templates.InputText
		}
		v.Inputs = append(v.Inputs, TemplateInput{Name: in.Name, Label: in.Label, Help: in.Help, Kind: kind, Required: in.Required, Default: in.Default})
	}
	return v
}

// Templates lists the app templates. Anyone signed in may see them.
func (s *Service) Templates(ctx context.Context, a Actor) ([]AppTemplate, error) {
	if err := needAuth(a); err != nil {
		return nil, err
	}
	out := []AppTemplate{}
	for _, t := range s.catalog() {
		out = append(out, templateView(t))
	}
	return out, nil
}

// Template returns one app template.
func (s *Service) Template(ctx context.Context, a Actor, id string) (AppTemplate, error) {
	if err := needAuth(a); err != nil {
		return AppTemplate{}, err
	}
	t, err := s.findTemplate(id)
	if err != nil {
		return AppTemplate{}, err
	}
	return templateView(t), nil
}

// TemplateIcon returns the icon of a template (a checked SVG).
func (s *Service) TemplateIcon(ctx context.Context, a Actor, id string) ([]byte, error) {
	if err := needAuth(a); err != nil {
		return nil, err
	}
	t, err := s.findTemplate(id)
	if err != nil {
		return nil, err
	}
	return t.Icon, nil
}

// templateDatabaseName is the name of a template's database for a site.
func templateDatabaseName(site, local string) string { return site + "-" + local }

// InstallTemplate installs the template id as a new site owned by the
// actor (see the top of this file and templateinstalls.go). It answers
// once the site and its databases exist; the rest goes on in the panel.
func (s *Service) InstallTemplate(ctx context.Context, a Actor, id string, in InstallRequest) (TemplateInstall, error) {
	if err := needAuth(a); err != nil {
		return TemplateInstall{}, err
	}
	if err := needWrite(a); err != nil {
		return TemplateInstall{}, err
	}
	if a.Sites != nil {
		return TemplateInstall{}, errorf(Forbidden, "this access token is limited to certain sites and cannot install templates")
	}
	if a.Via == ViaSystem {
		return TemplateInstall{}, errorf(Forbidden, "templates must be installed by a user")
	}
	t, err := s.findTemplate(id)
	if err != nil {
		return TemplateInstall{}, err
	}

	// Everything that can be checked before anything is created.
	name := strings.TrimSpace(in.Site)
	if store.ValidateName(name) != nil || !apps.ValidApp(name) {
		return TemplateInstall{}, errorf(Invalid, "a site's name uses lower-case letters, digits and -, and starts with a letter or digit")
	}
	var dbNames []string
	for _, d := range t.Databases {
		n := templateDatabaseName(name, d.Name)
		if store.ValidateName(n) != nil || !apps.ValidApp(n) {
			return TemplateInstall{}, errorf(Invalid, "the site's name is too long for the name of its database %s; choose a shorter one", n)
		}
		dbNames = append(dbNames, n)
	}
	domain := strings.TrimSpace(in.Domain)
	if domain != "" {
		if domain, err = store.NormalizeDomain(domain); err != nil {
			return TemplateInstall{}, storeError(err)
		}
	}
	if domain == "" && t.NeedsDomain() {
		return TemplateInstall{}, errorf(Invalid, "%s needs a domain: it uses its own address", t.Name)
	}
	rendered, err := t.Render(in.Inputs, templates.Site{Domain: domain})
	if err != nil {
		return TemplateInstall{}, errorf(Invalid, "%v", err)
	}
	var vars []AppVariableInput
	for _, m := range []struct {
		vals   map[string]string
		secret bool
	}{{rendered.Env, false}, {rendered.Secrets, true}} {
		for _, k := range slices.Sorted(maps.Keys(m.vals)) {
			v := m.vals[k]
			vars = append(vars, AppVariableInput{Name: k, Value: &v, Secret: m.secret})
		}
	}
	appVars, err := cleanAppVariables(vars, nil)
	if err != nil {
		return TemplateInstall{}, err
	}
	timeout := t.Health.StartSeconds
	if timeout == 0 {
		timeout = DefaultAppHealthTimeout
	}
	settings, err := cleanAppSettings(AppSettings{
		HealthPath: t.Health.Path, HealthTimeoutSeconds: max(timeout, MinAppHealthTimeout),
		Port: t.Port, Image: t.Image, User: t.User, MemoryBytes: int64(t.MemoryMB) << 20,
	})
	if err != nil {
		return TemplateInstall{}, err
	}
	// One install per name at a time: a second one (a retry after the
	// first answer got lost) hears that it is being installed.
	if !s.installs.start(name) {
		return TemplateInstall{}, errInstalling(name)
	}
	running := false
	defer func() {
		if !running {
			s.installs.end(name)
		}
	}()
	if rec, err := s.store.TemplateInstall(ctx, name); err == nil && rec.State == store.TemplateInstalling {
		return TemplateInstall{}, errInstalling(name)
	}
	for _, n := range append([]string{name}, dbNames...) {
		if _, err := s.store.Site(ctx, n); err == nil {
			return TemplateInstall{}, errorf(Conflict, "the name %q is already taken by a site", n)
		}
		if _, err := s.store.Database(ctx, n); err == nil {
			return TemplateInstall{}, errorf(Conflict, "the name %q is already taken by a database", n)
		}
	}
	if !s.appsOffered(ctx) || !s.PublishingAvailable() {
		return TemplateInstall{}, errorf(Unavailable, "this server cannot run apps right now")
	}

	// Not left half done when the caller goes away.
	ctx = context.WithoutCancel(ctx)
	s.forgetOldInstalls(ctx)
	rec, err := s.store.StartTemplateInstall(ctx, store.TemplateInstall{Site: name, Template: t.ID, OwnerID: a.UserID,
		Databases: dbNames, Step: InstallStepSite})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return TemplateInstall{}, errInstalling(name)
		}
		return TemplateInstall{}, storeError(err)
	}
	var siteMade bool
	var made []string
	undo := func(cause error) (TemplateInstall, error) {
		// The site first: its links go with it.
		if siteMade {
			if err := s.deleteSite(ctx, a, name, true); err != nil && KindOf(err) != NotSynced {
				slog.Error("removing the site of a template that could not be installed", "site", name, "err", err)
			}
		}
		for _, db := range made {
			if err := s.deleteInstallDatabase(ctx, a, db); err != nil {
				slog.Error("removing a database of a template that could not be installed", "database", db, "err", err)
			}
		}
		// The answer says why; nothing is left to show on the site's page.
		if err := s.store.DeleteTemplateInstall(ctx, name); err != nil {
			slog.Error("forgetting a template install", "site", name, "err", err)
		}
		s.record(ctx, a, "template.install-failed", name, installFailedDetail(t.ID, InstallStepSite))
		return TemplateInstall{}, installFailed(t.Name, cause)
	}

	var domains []string
	if domain != "" {
		domains = []string{domain}
	}
	// The site, without starting its build: that comes once its
	// databases are linked.
	_, notSynced := s.saveSite(ctx, a, name, domains, &settings)
	if notSynced != nil && KindOf(notSynced) != NotSynced {
		if err := s.store.DeleteTemplateInstall(ctx, name); err != nil {
			slog.Error("forgetting a template install", "site", name, "err", err)
		}
		return TemplateInstall{}, notSynced
	}
	siteMade = true
	// What the install created is recorded as it goes: the steps after
	// the answer, and its undo, act only on these (installStillOurs).
	if err := s.recordInstallSite(ctx, name); err != nil {
		return undo(err)
	}
	if len(appVars) > 0 {
		sealed, err := s.sealAppVars(appVars)
		if err != nil {
			return undo(err)
		}
		if err := s.store.CommitAppSettings(ctx, name, store.AppSettingsChange{Port: settings.Port, Variables: sealed, By: a.UserID}); err != nil {
			return undo(storeError(err))
		}
	}
	// The databases are made side by side, in the background.
	for i, d := range t.Databases {
		if _, err := s.CreateDatabase(ctx, a, DatabaseInput{Name: dbNames[i], Engine: d.Engine, Major: d.Major}); err != nil {
			return undo(err)
		}
		made = append(made, dbNames[i])
		if err := s.recordInstallDatabases(ctx, name, made); err != nil {
			return undo(err)
		}
	}
	if rec, err = s.setInstallStep(ctx, name, InstallStepDatabases); err != nil {
		return undo(err)
	}
	running = true
	go s.continueInstall(s.runContext(), a, rec)
	view, err := s.Site(ctx, a, name)
	if err != nil {
		return TemplateInstall{}, err
	}
	out := TemplateInstall{Site: view, Databases: append([]string{}, made...)}
	if notSynced != nil {
		return out, notSynced
	}
	return out, nil
}
