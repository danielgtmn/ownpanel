package panel

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/store"
)

// Changing the kind of a site between files and app (#216).
//
// Files → app: the kind changes at once, with app settings from the
// defaults, and a build of the linked source starts. The live version of
// files keeps being served from its files (caddyApp) until the first
// version of the app answers its health check; that switch is makeAppLive,
// so a version that never becomes healthy leaves the files online.
//
// App → files: under the site's app lock the kind changes, the newest
// version of files becomes live (or none: the site answers like one
// without content) and the web server is loaded; if that fails, all of it
// is put back and the app keeps serving. Only then are the app's versions
// stopped and removed with their images, and its data, settings and
// variables deleted.
//
// Versions of the other kind stay listed but cannot be made live
// (errOtherKind). The change is refused while a build of the site runs, a
// version is being made live, or the app's data is restored, so nothing of
// the old kind is half done; recording an app version re-checks the kind
// under the lock (errServesFiles) for a build that starts right after the
// check.

// CodeSiteKind is the code of errors about versions of the other kind.
const CodeSiteKind = "site_kind"

// errServesFiles: an app version of a build that ended after the site
// became a site of files.
var errServesFiles = &Error{Kind: Conflict, Code: CodeSiteKind, Msg: "the site serves files now"}

// errRunsAsApp: files are published to a site that runs as an app (also
// the output of a build that ended after the site became an app).
var errRunsAsApp = &Error{Kind: Conflict, Code: CodeSiteKind, Msg: "this site runs as an app: its versions are built from its source, not uploaded as files"}

// errOtherKind refuses to make a version of the other kind live.
func errOtherKind(version string, siteIsApp bool) error {
	msg := "version " + version + " is a version of an app, and this site serves files now; change the site's kind to app to make it live"
	if siteIsApp {
		msg = "version " + version + " holds files, and this site runs as an app now; change the site's kind to files to make it live"
	}
	return &Error{Kind: Conflict, Code: CodeSiteKind, Msg: msg}
}

// SiteKindInput changes the kind of a site (ChangeSiteKind).
type SiteKindInput struct {
	// Kind is "static" (files) or "app".
	Kind string `json:"kind"`
	// DeleteData confirms that changing an app to files deletes the data
	// the app keeps; without it that change is refused.
	DeleteData bool `json:"delete_data"`
}

// SiteKindChange is the site after its kind changed.
type SiteKindChange struct {
	Site Site `json:"site"`
	// Build is the build of the linked source started for a site that
	// became an app; nil when none was started (BuildError says why).
	Build      *Run   `json:"build,omitempty"`
	BuildError string `json:"build_error,omitempty"`
}

// ChangeSiteKind changes a site from files to an app or back (see the top
// of this file). Anyone who may change the site may change its kind.
func (s *Service) ChangeSiteKind(ctx context.Context, a Actor, name string, in SiteKindInput) (SiteKindChange, error) {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return SiteKindChange{}, err
	}
	if err := needWrite(a); err != nil {
		return SiteKindChange{}, err
	}
	var toApp bool
	switch strings.TrimSpace(in.Kind) {
	case "app":
		toApp = true
	case "static", "files":
	default:
		return SiteKindChange{}, errorf(Invalid, `the kind must be "static" (files) or "app"`)
	}
	if toApp == (site.Kind == store.SiteKindApp) {
		if toApp {
			return SiteKindChange{}, errorf(Conflict, "this site runs as an app already")
		}
		return SiteKindChange{}, errorf(Conflict, "this site serves files already")
	}
	if err := s.kindChangeBusy(site.Name); err != nil {
		return SiteKindChange{}, err
	}
	// Not left half done when the caller goes away.
	ctx = context.WithoutCancel(ctx)
	if toApp {
		return s.makeSiteApp(ctx, a, site)
	}
	if !in.DeleteData {
		return SiteKindChange{}, errorf(Invalid, "changing an app to files deletes the data the app keeps; confirm that the data may be deleted")
	}
	return s.makeSiteFiles(ctx, a, site)
}

// kindChangeBusy refuses a change of the kind while work of the old kind
// runs for the site.
func (s *Service) kindChangeBusy(site string) error {
	building := s.build.line.siteBuilding(site)
	if s.runner != nil {
		s.runner.mu.Lock()
		building = building || s.runner.sites[site]
		s.runner.mu.Unlock()
	}
	if building {
		return errorf(Conflict, "a build of this site is running; change the kind when it is done, or cancel it")
	}
	s.appSites.mu.Lock()
	s.appSites.init()
	switching := s.appSites.switching[site] != ""
	s.appSites.mu.Unlock()
	if switching {
		return errorf(Conflict, "a version of this site is being made live; change the kind when that is done")
	}
	return nil
}

// makeSiteApp turns a site of files into an app and starts a build.
func (s *Service) makeSiteApp(ctx context.Context, a Actor, site store.Site) (SiteKindChange, error) {
	if !s.appsOffered(ctx) {
		return SiteKindChange{}, errorf(Unavailable, "this server cannot run apps right now")
	}
	if _, err := s.store.SiteSource(ctx, site.Name); errors.Is(err, store.ErrNotFound) {
		return SiteKindChange{}, errorf(Conflict, "an app is built from its source: link a repository to the site first")
	} else if err != nil {
		return SiteKindChange{}, storeError(err)
	}
	unlock := s.appLock(site.Name)
	_, err := s.store.MakeAppSite(ctx, site.Name, store.SiteApp{HealthPath: DefaultAppHealthPath,
		HealthTimeoutSeconds: DefaultAppHealthTimeout})
	unlock()
	if err != nil {
		return SiteKindChange{}, storeError(err)
	}
	s.record(ctx, a, "site.kind", site.Name, "app")
	s.forgetAppPreviews(site.Name)
	// The live version of files stays as it is; a site without one now
	// says that its app does not run yet.
	syncErr := s.syncSaved(ctx)
	out := SiteKindChange{}
	if run, err := s.StartSiteBuild(ctx, a, site.Name); err != nil {
		out.BuildError = errorMessage(err)
	} else {
		out.Build = &run
	}
	view, err := s.Site(ctx, a, site.Name)
	if err != nil {
		return SiteKindChange{}, err
	}
	out.Site = view
	return out, syncErr
}

// makeSiteFiles turns an app into a site of files and deletes the app.
func (s *Service) makeSiteFiles(ctx context.Context, a Actor, site store.Site) (SiteKindChange, error) {
	// A restore of the app's data must not write into data being removed.
	if !s.siteJobs.start("restore data " + site.Name) {
		return SiteKindChange{}, errorf(Conflict, "the data of this app is being restored from a backup; change the kind when that is done")
	}
	defer s.siteJobs.done("restore data " + site.Name)
	unlock := s.appLock(site.Name)
	if err := s.switchToFiles(ctx, site.Name); err != nil {
		unlock()
		return SiteKindChange{}, err
	}
	unlock()
	s.record(ctx, a, "site.kind", site.Name, "files; the app and its data were deleted")
	s.forgetAppPreviews(site.Name)
	s.removeAppOf(ctx, site.Name)
	s.removeAppDataOf(ctx, site.Name)
	view, err := s.Site(ctx, a, site.Name)
	if err != nil {
		return SiteKindChange{}, err
	}
	return SiteKindChange{Site: view}, nil
}

// switchToFiles changes the kind and the live version and loads the web
// server, all or nothing; then the app's rows go. The caller holds the
// site's app lock.
func (s *Service) switchToFiles(ctx context.Context, site string) error {
	if st, err := s.store.Site(ctx, site); err != nil {
		return storeError(err)
	} else if st.Kind != store.SiteKindApp {
		return errorf(Conflict, "this site serves files already")
	}
	if err := s.kindChangeBusy(site); err != nil {
		return err
	}
	old := s.deploys.Current(site)
	target := s.filesVersionToShow(site)
	// Making the target live drops its markers ("not live yet", the pull
	// request it previews); they come back if the change is undone.
	pending, tag := s.deploys.Pending(site, target), s.deploys.Tag(site, target)
	s.syncMu.Lock()
	if _, err := s.store.MakeFilesSite(ctx, site); err != nil {
		s.syncMu.Unlock()
		return storeError(err)
	}
	var moveErr error
	switch {
	case target != "" && target != old:
		_, moveErr = s.deploys.Rollback(site, target)
	case target == "" && old != "":
		moveErr = s.deploys.ClearCurrent(site, old)
	}
	err := moveErr
	if err == nil {
		err = s.syncLocked(ctx)
	}
	if err != nil {
		// Put everything back: the app keeps serving.
		if old != "" && s.deploys.Current(site) != old {
			if _, rerr := s.deploys.Rollback(site, old); rerr != nil {
				slog.Error("putting back the live version of an app", "site", site, "version", old, "err", rerr)
			}
		}
		if target != "" && target != old && s.deploys.Current(site) != target {
			if rerr := s.deploys.RestoreMarkers(site, target, pending, tag); rerr != nil {
				slog.Error("putting back the state of a version", "site", site, "version", target, "err", rerr)
			}
		}
		if _, rerr := s.store.RevertFilesSite(ctx, site); rerr != nil {
			slog.Error("putting back the kind of a site", "site", site, "err", rerr)
		}
		s.syncMu.Unlock()
		if moveErr != nil {
			return newError(Internal, moveErr)
		}
		slog.Error("switching the web server from an app to files failed", "site", site, "err", err)
		return &Error{Kind: Unavailable, Msg: "the web server could not be switched to the site's files; the app keeps running, nothing was changed", Err: err}
	}
	s.syncMu.Unlock()
	if err := s.store.DropAppRows(ctx, site); err != nil {
		// The rows of a site of files are never read; a later change to
		// an app removes them.
		slog.Error("removing the settings of an app that became a site of files", "site", site, "err", err)
	}
	return nil
}

// filesVersionToShow is the version of files a site that stops being an
// app goes live with: the live one when it is files (the app never went
// live), else the newest version of files that was live before (not
// pending), else the newest one that is not the preview of a pull request
// (one published or restored without going live). "" when there is none.
func (s *Service) filesVersionToShow(site string) string {
	if cur := s.deploys.Current(site); cur != "" && !s.deploys.IsApp(site, cur) {
		return cur
	}
	fallback := ""
	for _, r := range slices.Backward(s.deploys.Releases(site)) {
		if s.deploys.IsApp(site, r) || s.deploys.Tag(site, r) != "" {
			continue
		}
		if !s.deploys.Pending(site, r) {
			return r
		}
		if fallback == "" {
			fallback = r
		}
	}
	return fallback
}

// forgetAppPreviews forgets what the panel knows about running previews
// of a site's app, so an address of an app that is gone is never handed to
// the web server again.
func (s *Service) forgetAppPreviews(site string) {
	s.appSites.mu.Lock()
	defer s.appSites.mu.Unlock()
	s.appSites.init()
	for k := range s.appSites.previews {
		if app, _, _ := strings.Cut(k, "/"); app == site {
			delete(s.appSites.previews, k)
		}
	}
	s.appSites.labelsAt = time.Time{}
}
