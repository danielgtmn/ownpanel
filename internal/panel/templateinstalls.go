package panel

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/danielgtmn/ownpanel/internal/store"
)

// Installs of app templates that go on after the answer (#260). Starting
// a database can take long (its image is fetched first), longer than the
// web server waits for an answer, so InstallTemplate answers once the site
// and its databases exist and continueInstall does the rest: it waits
// until the databases run, links them and starts the first build. The
// store keeps how far it got (store.TemplateInstall), which the site's
// page shows. When a step fails, what the install created is removed and
// the row keeps why (for failedInstallKept), so the person still learns
// it after the site is gone. A restart of the panel goes on where it
// stopped (resumeTemplateInstalls), or undoes an install that stopped
// before its answer.

// Steps of an install (TemplateInstallState.Step).
const (
	// InstallStepSite: the site and its databases are being created
	// (before the answer).
	InstallStepSite = "site"
	// InstallStepDatabases: the databases are being started.
	InstallStepDatabases = "databases"
	// InstallStepLinks: the app is being connected to its databases.
	InstallStepLinks = "links"
	// InstallStepBuild: its first build is being started.
	InstallStepBuild = "build"
)

const (
	// failedInstallKept is how long the reason of a failed install is
	// kept after it was undone.
	failedInstallKept = 24 * time.Hour
	// installDatabaseWait bounds waiting for a database to start (fetching
	// its image and starting it have their own, shorter limits).
	installDatabaseWait = 45 * time.Minute
	// installPollEvery is how often the state of a database is read while
	// no creation runs in this panel (after a restart, until the
	// reconcile loop starts it again).
	installPollEvery = 2 * time.Second
	// InstallWaitMost bounds how long a caller may wait for an install
	// (WaitTemplateInstall): well below the time limits of the web server.
	InstallWaitMost = 3 * time.Minute
)

// TemplateInstallState is how far an install got, or why it failed.
type TemplateInstallState struct {
	Site     string `json:"site"`
	Template string `json:"template"`
	// TemplateName is the template's name ("" if it is no longer offered).
	TemplateName string `json:"template_name"`
	// State is "installing" or "failed" (then everything it created was
	// removed and Message says why).
	State string `json:"state"`
	// Step is "site", "databases", "links" or "build".
	Step      string            `json:"step"`
	Message   string            `json:"message,omitempty"`
	Databases []InstallDatabase `json:"databases"`
	StartedAt time.Time         `json:"started_at"`
	UpdatedAt time.Time         `json:"updated_at"`
}

// InstallDatabase is a database of an install and its state.
type InstallDatabase struct {
	Name string `json:"name"`
	// State is the database's (creating, ready, failed), "" once it is
	// gone.
	State   string `json:"state,omitempty"`
	Message string `json:"message,omitempty"`
}

// installWork tracks the installs that run in this panel, so a name is
// installed once at a time.
type installWork struct {
	mu   sync.Mutex
	done map[string]chan struct{}
}

func (w *installWork) start(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done == nil {
		w.done = map[string]chan struct{}{}
	}
	if w.done[name] != nil {
		return false
	}
	w.done[name] = make(chan struct{})
	return true
}

func (w *installWork) end(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if ch := w.done[name]; ch != nil {
		close(ch)
		delete(w.done, name)
	}
}

// wait waits until the install of name ends (or none runs), at most d.
func (w *installWork) wait(ctx context.Context, name string, d time.Duration) {
	w.mu.Lock()
	ch := w.done[name]
	w.mu.Unlock()
	if ch == nil {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ch:
	case <-t.C:
	case <-ctx.Done():
	}
}

// CodeInstalling: the name is being installed from a template; the
// site's page shows how far it got.
const CodeInstalling = "installing"

func errInstalling(name string) error {
	return &Error{Kind: Conflict, Code: CodeInstalling, Msg: "the site " + name + " is being installed; its page shows how far it got"}
}

func installFailed(template string, cause error) error {
	kind := KindOf(cause)
	if kind == NotSynced {
		kind = Unavailable
	}
	return errorf(kind, "%s could not be installed, so nothing of it was kept: %s", template, errorMessage(cause))
}

func (s *Service) setInstallStep(ctx context.Context, site, step string) (store.TemplateInstall, error) {
	rec, err := s.store.UpdateTemplateInstall(ctx, site, store.TemplateInstallChange{Step: &step})
	if err != nil {
		return store.TemplateInstall{}, storeError(err)
	}
	return rec, nil
}

// continueInstall does the steps of an install after the answer, as the
// actor who started it (System after a restart), and undoes it when one
// fails.
func (s *Service) continueInstall(a Actor, rec store.TemplateInstall) {
	defer s.installs.end(rec.Site)
	ctx := context.Background()
	if err := s.installSteps(ctx, a, rec); err != nil {
		s.undoInstall(ctx, a, rec, err)
	}
}

func (s *Service) installSteps(ctx context.Context, a Actor, rec store.TemplateInstall) error {
	t, err := s.findTemplate(rec.Template)
	if err != nil {
		return errorf(Unavailable, "the template is no longer offered")
	}
	if rec.Step == InstallStepSite {
		return errorf(Unavailable, "the panel stopped while the site was being created")
	}
	name := rec.Site
	for _, db := range rec.Databases {
		if err := s.waitInstallDatabase(ctx, db); err != nil {
			return err
		}
	}
	if _, err := s.setInstallStep(ctx, name, InstallStepLinks); err != nil {
		return err
	}
	if _, err := s.store.Site(ctx, name); errors.Is(err, store.ErrNotFound) {
		return errorf(NotFound, "the site was deleted while it was being installed")
	} else if err != nil {
		return storeError(err)
	}
	links, err := s.store.SiteDatabaseLinks(ctx, name)
	if err != nil {
		return storeError(err)
	}
	for _, d := range t.Databases {
		db := templateDatabaseName(name, d.Name)
		if linkedTo(links[name], db) {
			continue // linked before a restart
		}
		if _, err := s.LinkDatabase(ctx, a, db, name, t.Links[d.Name]); err != nil {
			return err
		}
	}
	if _, err := s.setInstallStep(ctx, name, InstallStepBuild); err != nil {
		return err
	}
	runs, err := s.store.SiteRuns(ctx, name, 1)
	if err != nil {
		return storeError(err)
	}
	if len(runs) == 0 {
		set, err := s.store.SiteApp(ctx, name)
		if err != nil {
			return storeError(err)
		}
		if _, err := s.startImageBuild(ctx, a, name, set.Image); err != nil {
			return err
		}
	}
	detail := t.ID
	if len(rec.Databases) > 0 {
		detail += ", databases " + strings.Join(rec.Databases, " ")
	}
	s.record(ctx, a, "template.install", name, detail)
	if err := s.store.DeleteTemplateInstall(ctx, name); err != nil {
		slog.Error("forgetting a finished template install", "site", name, "err", err)
	}
	return nil
}

func linkedTo(links []store.DatabaseLink, db string) bool {
	for _, l := range links {
		if l.Database == db {
			return true
		}
	}
	return false
}

// waitInstallDatabase waits until the database name runs; an error says
// why it does not.
func (s *Service) waitInstallDatabase(ctx context.Context, name string) error {
	poll := s.installPoll
	if poll == 0 {
		poll = installPollEvery
	}
	deadline := time.Now().Add(installDatabaseWait)
	for {
		s.dbWork.waitCreated(ctx, name)
		d, err := s.store.Database(ctx, name)
		if errors.Is(err, store.ErrNotFound) {
			return errorf(NotFound, "the database %s was deleted while it was being installed", name)
		}
		if err != nil {
			return storeError(err)
		}
		switch d.State {
		case store.DatabaseReady:
			return nil
		case store.DatabaseFailed:
			return errorf(Unavailable, "the database %s could not be created: %s", name, orDefault(d.Message, "it did not start"))
		}
		if time.Now().After(deadline) {
			return errorf(Unavailable, "the database %s did not start in time", name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// undoInstall removes what the install created and keeps why it failed.
// Only what it made is removed: a site or database of the name that
// belongs to someone else, or is older than the install, stays.
func (s *Service) undoInstall(ctx context.Context, a Actor, rec store.TemplateInstall, cause error) {
	name := rec.Site
	ours := func(owner string, created time.Time) bool {
		return owner == rec.OwnerID && !created.Before(rec.CreatedAt)
	}
	if st, err := s.store.Site(ctx, name); err == nil && ours(st.OwnerID, st.CreatedAt) {
		if err := s.DeleteSite(ctx, a, name); err != nil && KindOf(err) != NotSynced && KindOf(err) != NotFound {
			slog.Error("removing the site of a template that could not be installed", "site", name, "err", err)
		}
	}
	for _, db := range rec.Databases {
		d, err := s.store.Database(ctx, db)
		if err != nil || !ours(d.OwnerID, d.CreatedAt) {
			continue
		}
		s.dbWork.waitCreated(ctx, db)
		if err := s.DeleteDatabase(ctx, a, db, DeleteDatabaseInput{DeleteData: true, Unlink: true}); err != nil && KindOf(err) != NotFound {
			slog.Error("removing a database of a template that could not be installed", "database", db, "err", err)
		}
	}
	template := rec.Template
	if t, err := s.findTemplate(rec.Template); err == nil {
		template = t.Name
	}
	msg := plainText(errorMessage(installFailed(template, cause)), 500)
	failed := store.TemplateInstallFailed
	if _, err := s.store.UpdateTemplateInstall(ctx, name, store.TemplateInstallChange{State: &failed, Message: &msg}); err != nil {
		slog.Error("recording a template install that failed", "site", name, "err", err)
	}
	s.record(ctx, a, "template.install-failed", name, rec.Template+": "+errorMessage(cause))
}

// resumeTemplateInstalls goes on with the installs a restart of the panel
// interrupted, and forgets old failed ones.
func (s *Service) resumeTemplateInstalls(ctx context.Context) {
	s.forgetOldInstalls(ctx)
	all, err := s.store.TemplateInstalls(ctx)
	if err != nil {
		slog.Error("reading template installs", "err", err)
		return
	}
	for _, rec := range all {
		if rec.State != store.TemplateInstalling || !s.installs.start(rec.Site) {
			continue
		}
		slog.Info("going on with the install of a template", "site", rec.Site, "template", rec.Template, "step", rec.Step)
		go s.continueInstall(System, rec)
	}
}

// forgetOldInstalls removes failed installs older than failedInstallKept.
func (s *Service) forgetOldInstalls(ctx context.Context) {
	all, err := s.store.TemplateInstalls(ctx)
	if err != nil {
		return
	}
	for _, rec := range all {
		if rec.State == store.TemplateInstallFailed && s.now().Sub(rec.UpdatedAt) > failedInstallKept {
			if err := s.store.DeleteTemplateInstall(ctx, rec.Site); err != nil {
				slog.Warn("forgetting a failed template install", "site", rec.Site, "err", err)
			}
		}
	}
}

// installView is rec as shown.
func (s *Service) installView(ctx context.Context, rec store.TemplateInstall) TemplateInstallState {
	v := TemplateInstallState{Site: rec.Site, Template: rec.Template, State: rec.State, Step: rec.Step, Message: rec.Message,
		Databases: []InstallDatabase{}, StartedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt}
	if t, err := s.findTemplate(rec.Template); err == nil {
		v.TemplateName = t.Name
	}
	for _, name := range rec.Databases {
		db := InstallDatabase{Name: name}
		if rec.State == store.TemplateInstalling {
			if d, err := s.store.Database(ctx, name); err == nil {
				db.State, db.Message = d.State, d.Message
			}
		}
		v.Databases = append(v.Databases, db)
	}
	return v
}

// TemplateInstallOf returns the install of the site name: how far it got
// while it runs, or why it failed (for a while after). Who may see the
// site may see it; NotFound when there is none.
func (s *Service) TemplateInstallOf(ctx context.Context, a Actor, name string) (TemplateInstallState, error) {
	if err := needAuth(a); err != nil {
		return TemplateInstallState{}, err
	}
	rec, err := s.store.TemplateInstall(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return TemplateInstallState{}, errorf(NotFound, "this site is not being installed")
	}
	if err != nil {
		return TemplateInstallState{}, storeError(err)
	}
	if !a.canSee(store.Site{Name: rec.Site, OwnerID: rec.OwnerID}) ||
		(rec.State == store.TemplateInstallFailed && s.now().Sub(rec.UpdatedAt) > failedInstallKept) {
		return TemplateInstallState{}, errorf(NotFound, "this site is not being installed")
	}
	return s.installView(ctx, rec), nil
}

// WaitTemplateInstall waits, at most d (up to InstallWaitMost), until the
// install of the site name ends, and returns its state: nil once it
// finished (the site exists and its first build was started). NotFound
// when there is neither an install nor a site of that name.
func (s *Service) WaitTemplateInstall(ctx context.Context, a Actor, name string, d time.Duration) (*TemplateInstallState, error) {
	if _, err := s.TemplateInstallOf(ctx, a, name); err == nil {
		s.installs.wait(ctx, name, min(d, InstallWaitMost))
	} else if KindOf(err) != NotFound {
		return nil, err
	}
	v, err := s.TemplateInstallOf(ctx, a, name)
	if KindOf(err) == NotFound {
		if _, err := s.visibleSite(ctx, a, name); err != nil {
			return nil, errorf(NotFound, "no site of this name is installed or being installed")
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// siteInstall is the install a site is in, nil for none.
func (s *Service) siteInstall(ctx context.Context, site store.Site) *TemplateInstallState {
	rec, err := s.store.TemplateInstall(ctx, site.Name)
	if err != nil || rec.State != store.TemplateInstalling || rec.OwnerID != site.OwnerID {
		return nil
	}
	v := s.installView(ctx, rec)
	return &v
}
