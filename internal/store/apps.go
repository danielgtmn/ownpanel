package store

import (
	"context"
	"errors"
	"time"

	"github.com/danielgtmn/ablage"
)

// Sites that run as an app (#143): their settings (SiteApp) and their
// versions (AppVersion). The files of a version are a release of
// internal/deploy with the same id, which holds nothing but a marker; what
// the app service needs to run it is here.

// SiteApp is the settings of an app site.
type SiteApp struct {
	// ID is the row's own id, new for every app site (also one with the
	// name of a deleted one): the key of the app's data (#147).
	ID   string
	Site string
	// HealthPath is asked for to see whether a version answers;
	// HealthTimeoutSeconds is how long going live waits for that.
	HealthPath           string
	HealthTimeoutSeconds int
	// Preset is how a source without a Dockerfile is built ("" to
	// recognise it).
	Preset string
	// Dockerfile is the path in the repository of the Dockerfile the app
	// is built from ("" to look in the site's folder, then at the root).
	Dockerfile string
	// Image is the ready-made image the app runs (#238), "" when it is
	// built from its source.
	Image     string
	UpdatedAt time.Time
	// CreatedAt is when the app site was made; zero if not known.
	CreatedAt time.Time
	// User is "UID:GID" the app starts as, "" for its image's user;
	// MemoryBytes its memory limit, 0 for the default. Set when the site
	// is created (app templates, #243) and kept by every other change.
	User        string
	MemoryBytes int64
}

// States of an app version (AppVersion.State).
const (
	// AppVersionReady: it can go live.
	AppVersionReady = "ready"
	// AppVersionSwitching: it is being made live.
	AppVersionSwitching = "switching"
	// AppVersionFailed: making it live failed (Message says why); it can
	// be tried again.
	AppVersionFailed = "failed"
)

// AppVersion is one version of an app site.
type AppVersion struct {
	Site    string
	Version string
	// Image is the ID of its image in the app service, Port the port the
	// app listens on in its container, Recipe how it was built.
	Image  string
	Port   int
	Recipe string
	// Upstream is the address it was last reached on while it was live
	// ("127.0.0.1:port"), "" if none.
	Upstream string
	State    string
	Message  string
	// ImageGone: its image was removed to make room; it needs a new
	// build to go live.
	ImageGone bool
	CreatedAt time.Time
	UpdatedAt time.Time
	// From and FromDigest: the ready-made image it was fetched from and
	// the digest the registry gave (#238); "" when built from a source.
	From       string
	FromDigest string
}

var errNoSiteApp = notFoundf("the site does not run as an app")
var errNoAppVersion = notFoundf("no such version of the app")

func appVersionID(site, version string) string { return site + "/" + version }

// SiteApp returns the settings of an app site; ErrNotFound for other
// sites.
func (s *Store) SiteApp(ctx context.Context, site string) (SiteApp, error) {
	row, err := s.r.siteApps.First(ctx, ablage.Query{Where: ablage.Eq("site_name", site)})
	if err != nil {
		return SiteApp{}, missing(err, errNoSiteApp)
	}
	return siteAppOf(row), nil
}

// SiteApps returns the settings of the given app sites, by site (one
// query; names that are no app site are left out).
func (s *Store) SiteApps(ctx context.Context, sites []string) (map[string]SiteApp, error) {
	out := map[string]SiteApp{}
	if len(sites) == 0 {
		return out, nil
	}
	rows, err := s.r.siteApps.Find(ctx, ablage.Query{Where: ablage.In("site_name", sites...)})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.SiteName] = siteAppOf(row)
	}
	return out, nil
}

func siteAppOf(row siteAppRow) SiteApp {
	return SiteApp{ID: row.ID, Site: row.SiteName, HealthPath: row.HealthPath, HealthTimeoutSeconds: row.HealthTimeoutSeconds,
		Preset: row.Preset, Dockerfile: row.Dockerfile, Image: row.Image, UpdatedAt: row.UpdatedAt, CreatedAt: row.CreatedAt,
		User: row.User, MemoryBytes: row.MemoryBytes}
}

// SetSiteAppImage sets the ready-made image of an app site ("" to build it
// from its source again); ErrNotFound for sites that are no app,
// ErrConflict while a source is linked (an app site has one or the other).
func (s *Store) SetSiteAppImage(ctx context.Context, site, image string) (SiteApp, error) {
	err := s.tx(ctx, func(r repos) error {
		have, err := r.siteApps.First(ctx, ablage.Query{Where: ablage.Eq("site_name", site)})
		if err != nil {
			return missing(err, errNoSiteApp)
		}
		if image != "" {
			if _, err := sourceRowOf(ctx, r, site); err == nil {
				return conflictf("the site is built from its linked repository; unlink it before running a ready-made image")
			} else if !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		if have.Image != image {
			// The user and memory a template chose belong to its image:
			// another image (or a build of the site's source) starts
			// with its own (#243).
			have.User, have.MemoryBytes = "", 0
		}
		have.Image, have.UpdatedAt = image, s.now()
		return r.siteApps.Replace(ctx, &have)
	})
	if err != nil {
		return SiteApp{}, err
	}
	return s.SiteApp(ctx, site)
}

// PutSiteApp replaces the settings of an app site.
func (s *Store) PutSiteApp(ctx context.Context, app SiteApp) (SiteApp, error) {
	err := s.tx(ctx, func(r repos) error {
		have, err := r.siteApps.First(ctx, ablage.Query{Where: ablage.Eq("site_name", app.Site)})
		if err != nil {
			return missing(err, errNoSiteApp)
		}
		have.HealthPath, have.HealthTimeoutSeconds, have.Preset, have.UpdatedAt = app.HealthPath, app.HealthTimeoutSeconds, app.Preset, s.now()
		have.Dockerfile = app.Dockerfile
		return r.siteApps.Replace(ctx, &have)
	})
	if err != nil {
		return SiteApp{}, err
	}
	return s.SiteApp(ctx, app.Site)
}

// AppVersions returns the versions of the given app sites, by site and
// version (one query).
func (s *Store) AppVersions(ctx context.Context, sites ...string) (map[string]map[string]AppVersion, error) {
	out := map[string]map[string]AppVersion{}
	if len(sites) == 0 {
		return out, nil
	}
	rows, err := s.r.appVersions.Find(ctx, ablage.Query{Where: ablage.In("site_name", sites...)})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if out[row.SiteName] == nil {
			out[row.SiteName] = map[string]AppVersion{}
		}
		out[row.SiteName][row.Version] = appVersionOf(row)
	}
	return out, nil
}

// AllAppVersions returns every version of every app site.
func (s *Store) AllAppVersions(ctx context.Context) ([]AppVersion, error) {
	rows, err := s.r.appVersions.Find(ctx, ablage.Query{Where: ablage.All})
	if err != nil {
		return nil, err
	}
	out := make([]AppVersion, len(rows))
	for i, row := range rows {
		out[i] = appVersionOf(row)
	}
	return out, nil
}

// AppVersion returns one version.
func (s *Store) AppVersion(ctx context.Context, site, version string) (AppVersion, error) {
	row, err := s.r.appVersions.Get(ctx, appVersionID(site, version))
	if err != nil {
		return AppVersion{}, missing(err, errNoAppVersion)
	}
	return appVersionOf(row), nil
}

func appVersionOf(row appVersionRow) AppVersion {
	return AppVersion{Site: row.SiteName, Version: row.Version, Image: row.Image, Port: row.Port, Recipe: row.Recipe,
		Upstream: row.Upstream, State: row.State, Message: row.Message, ImageGone: row.ImageGone,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, From: row.From, FromDigest: row.FromDigest}
}

// AddAppVersion records a new version of an app site.
func (s *Store) AddAppVersion(ctx context.Context, v AppVersion) error {
	now := s.now()
	err := s.r.appVersions.Create(ctx, &appVersionRow{ID: appVersionID(v.Site, v.Version), SiteName: v.Site, Version: v.Version,
		Image: v.Image, Port: v.Port, Recipe: v.Recipe, Upstream: v.Upstream, State: v.State, Message: v.Message,
		ImageGone: v.ImageGone, CreatedAt: now, UpdatedAt: now, From: v.From, FromDigest: v.FromDigest})
	if errors.Is(err, ablage.ErrReference) {
		return errSiteNotFound
	}
	return dup(err, conflictf("the version %q exists already", v.Version))
}

// UpdateAppVersion changes a version with change, in a transaction, and
// returns it as stored.
func (s *Store) UpdateAppVersion(ctx context.Context, site, version string, change func(*AppVersion)) (AppVersion, error) {
	var out AppVersion
	err := s.tx(ctx, func(r repos) error {
		row, err := r.appVersions.Get(ctx, appVersionID(site, version))
		if err != nil {
			return missing(err, errNoAppVersion)
		}
		v := appVersionOf(row)
		change(&v)
		row.Upstream, row.State, row.Message, row.ImageGone, row.UpdatedAt = v.Upstream, v.State, v.Message, v.ImageGone, s.now()
		out = appVersionOf(row)
		return r.appVersions.Replace(ctx, &row)
	})
	return out, err
}

// DeleteAppVersion forgets a version; unknown ones are fine.
func (s *Store) DeleteAppVersion(ctx context.Context, site, version string) error {
	err := s.r.appVersions.Delete(ctx, appVersionID(site, version))
	if errors.Is(err, ablage.ErrNotFound) {
		return nil
	}
	return err
}
