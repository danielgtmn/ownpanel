package panel

import (
	"context"
	"errors"
	"log/slog"
	"slices"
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

// installHolds refuses (Conflict, CodeInstalling) to delete the site or
// database name while an install of a template that creates it runs: the
// install would otherwise go on with, or undo, another site or database
// of the same name made meanwhile. The install itself deletes them when
// it fails (byInstall).
func (s *Service) installHolds(ctx context.Context, name string) error {
	all, err := s.store.TemplateInstalls(ctx)
	if err != nil {
		return storeError(err)
	}
	for _, rec := range all {
		if rec.State != store.TemplateInstalling {
			continue
		}
		if rec.Site == name {
			return &Error{Kind: Conflict, Code: CodeInstalling, Msg: "the site " + name + " is being installed from a template; wait until that is done (its page shows how far it got)"}
		}
		if slices.Contains(rec.Databases, name) {
			return &Error{Kind: Conflict, Code: CodeInstalling, Msg: "the database " + name + " is being installed with the site " + rec.Site + "; wait until that is done (the site's page shows how far it got)"}
		}
	}
	return nil
}

// recordInstallSite records the site the install created (by when it was
// created: a site of the same name made later is another one).
func (s *Service) recordInstallSite(ctx context.Context, name string) error {
	st, err := s.store.Site(ctx, name)
	if err != nil {
		return storeError(err)
	}
	created := st.CreatedAt
	_, err = s.store.UpdateTemplateInstall(ctx, name, store.TemplateInstallChange{SiteCreatedAt: &created})
	return storeErrorOrNil(err)
}

// recordInstallDatabases records the databases the install created so
// far (by their ids), in the order of the install's databases.
func (s *Service) recordInstallDatabases(ctx context.Context, site string, made []string) error {
	ids := make([]string, 0, len(made))
	for _, n := range made {
		d, err := s.store.Database(ctx, n)
		if err != nil {
			return storeError(err)
		}
		ids = append(ids, d.ID)
	}
	_, err := s.store.UpdateTemplateInstall(ctx, site, store.TemplateInstallChange{DatabaseIDs: ids})
	return storeErrorOrNil(err)
}

// installSiteIs tells whether st is the site the install rec created.
func installSiteIs(rec store.TemplateInstall, st store.Site) bool {
	return !rec.SiteCreatedAt.IsZero() && st.OwnerID == rec.OwnerID && st.CreatedAt.Equal(rec.SiteCreatedAt)
}

// installDatabaseID is the id of the i-th database of rec as it was
// created, "" if that was not recorded.
func installDatabaseID(rec store.TemplateInstall, i int) string {
	if i < len(rec.DatabaseIDs) {
		return rec.DatabaseIDs[i]
	}
	return ""
}

// installStillOurs checks that the site and databases of the install rec
// are still the ones it created: one deleted, or replaced by another of
// the same name, ends the install (and its undo leaves the other alone).
func (s *Service) installStillOurs(ctx context.Context, rec store.TemplateInstall) error {
	st, err := s.store.Site(ctx, rec.Site)
	if errors.Is(err, store.ErrNotFound) {
		return errorf(NotFound, "the site was deleted while it was being installed")
	}
	if err != nil {
		return storeError(err)
	}
	if !installSiteIs(rec, st) {
		return errorf(Conflict, "the site %s was replaced by another one while it was being installed", rec.Site)
	}
	for i, n := range rec.Databases {
		d, err := s.store.Database(ctx, n)
		if errors.Is(err, store.ErrNotFound) {
			return errorf(NotFound, "the database %s was deleted while it was being installed", n)
		}
		if err != nil {
			return storeError(err)
		}
		if d.ID != installDatabaseID(rec, i) {
			return errorf(Conflict, "the database %s was replaced by another one while it was being installed", n)
		}
	}
	return nil
}

// runContext is the context of Run while it runs (Background before):
// installs that go on after their answer stop with it, and the next start
// of the panel goes on with them (resumeTemplateInstalls).
func (s *Service) runContext() context.Context {
	if ctx := s.runCtx.Load(); ctx != nil {
		return *ctx
	}
	return context.Background()
}

// continueInstall does the steps of an install after the answer, as the
// actor who started it (System after a restart), and undoes it when one
// fails. When the panel stops meanwhile, the install is left as it is
// and the next start goes on with it.
func (s *Service) continueInstall(ctx context.Context, a Actor, rec store.TemplateInstall) {
	defer s.installs.end(rec.Site)
	err := s.installSteps(ctx, a, rec)
	if err == nil {
		return
	}
	if ctx.Err() != nil {
		slog.Info("the panel stops; the install of a template goes on at the next start", "site", rec.Site)
		return
	}
	s.undoInstall(context.WithoutCancel(ctx), a, rec, err)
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
	if err := s.installStillOurs(ctx, rec); err != nil {
		return err
	}
	for i, db := range rec.Databases {
		if err := s.waitInstallDatabase(ctx, db, installDatabaseID(rec, i)); err != nil {
			return err
		}
	}
	if _, err := s.setInstallStep(ctx, name, InstallStepLinks); err != nil {
		return err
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
		if err := s.installStillOurs(ctx, rec); err != nil {
			return err
		}
		if _, err := s.LinkDatabase(ctx, a, db, name, t.Links[d.Name]); err != nil {
			return err
		}
	}
	if _, err := s.setInstallStep(ctx, name, InstallStepBuild); err != nil {
		return err
	}
	if err := s.installStillOurs(ctx, rec); err != nil {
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

// waitInstallDatabase waits until the database name (with the id the
// install created it with) runs; an error says why it does not.
func (s *Service) waitInstallDatabase(ctx context.Context, name, id string) error {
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
		if d.ID != id {
			return errorf(Conflict, "the database %s was replaced by another one while it was being installed", name)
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

// claimDatabase waits until no creation of the database name runs in this
// panel and keeps another from starting (the reconcile loop goes on with
// creations after a restart) until the returned function is called, so
// deleting it never overlaps creating it.
func (s *Service) claimDatabase(ctx context.Context, name string) func() {
	for !s.dbWork.start(name) {
		if ctx.Err() != nil {
			return func() {}
		}
		s.dbWork.waitCreated(ctx, name)
	}
	return func() { s.dbWork.end(name) }
}

// deleteInstallDatabase deletes a database an install created (it holds
// the name, see installHolds), never while it is being created.
func (s *Service) deleteInstallDatabase(ctx context.Context, a Actor, name string) error {
	release := s.claimDatabase(ctx, name)
	defer release()
	return s.DeleteDatabase(ctx, a, name, DeleteDatabaseInput{DeleteData: true, Unlink: true, byInstall: true})
}

// installFailedDetail is the activity's detail of an install that
// failed: the template and the step, not the reason (the install keeps
// that for a while).
func installFailedDetail(template, step string) string {
	return template + ", step " + step
}

// undoInstall removes what the install created and keeps why it failed.
// Only what it made is removed: a site or database of the name that is
// not the one it created (installStillOurs) stays. When the panel stopped
// before the install recorded what it made, a site or database counts as
// its own when it belongs to its owner and is not older than the install.
func (s *Service) undoInstall(ctx context.Context, a Actor, rec store.TemplateInstall, cause error) {
	name := rec.Site
	if cur, err := s.store.TemplateInstall(ctx, name); err == nil {
		rec = cur // the step it failed at, and what it recorded
	}
	ours := func(owner string, created time.Time) bool {
		return owner == rec.OwnerID && !created.Before(rec.CreatedAt)
	}
	if st, err := s.store.Site(ctx, name); err == nil &&
		(installSiteIs(rec, st) || (rec.SiteCreatedAt.IsZero() && ours(st.OwnerID, st.CreatedAt))) {
		if err := s.deleteSite(ctx, a, name, true); err != nil && KindOf(err) != NotSynced && KindOf(err) != NotFound {
			slog.Error("removing the site of a template that could not be installed", "site", name, "err", err)
		}
	}
	for i, db := range rec.Databases {
		d, err := s.store.Database(ctx, db)
		if err != nil {
			continue
		}
		if id := installDatabaseID(rec, i); id != d.ID && (id != "" || !ours(d.OwnerID, d.CreatedAt)) {
			continue
		}
		if err := s.deleteInstallDatabase(ctx, a, db); err != nil && KindOf(err) != NotFound {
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
	s.record(ctx, a, "template.install-failed", name, installFailedDetail(rec.Template, rec.Step))
}

// resumeTemplateInstalls goes on with the installs a restart of the panel
// interrupted (as part of ctx, the context of Run), and forgets old
// failed ones.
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
		go s.continueInstall(ctx, System, rec)
	}
}

// forgetOldInstalls removes failed installs older than failedInstallKept
// (at start, with every new install and with the hourly clean-up).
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
