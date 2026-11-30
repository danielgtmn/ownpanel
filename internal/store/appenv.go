package store

import (
	"context"
	"errors"
	"time"

	"github.com/danielgtmn/ablage"
)

// What a site that runs as an app gets from the panel while it runs (#144):
// the port it listens on and its environment variables, next to the
// settings of site_apps. The variables are sealed by the panel as a whole;
// the store never sees a value in the clear.

// AppEnv is how the versions of an app site run.
type AppEnv struct {
	Site string
	// Port is the port the app listens on in its container; 0 takes the
	// one its image declares.
	Port int
	// Variables are the environment variables, sealed by the panel; nil
	// for none.
	Variables []byte
	// Instance is the name the live version runs under in the app service
	// when that is not the version's own id (it was started again with new
	// settings next to the old one); "" or a name of another version means
	// the version's own id. Runs counts those names, so none comes twice.
	Instance string
	Runs     int
	// UpdatedBy is the user name of who changed them last ("" if the user
	// was removed or nobody did).
	UpdatedBy string
	UpdatedAt time.Time
	// Links are the databases linked to the site (#241), by database
	// name: their variables and socket folders are part of how it runs.
	Links []AppLink
}

// appEnvRow is AppEnv as stored; the id is the site's name.
type appEnvRow struct {
	ID        string
	SiteName  string `db:",ref=sites,cascade,unique"`
	Port      int
	Variables []byte
	Instance  string
	Runs      int
	UpdatedBy *string `db:",ref=users,setnull,index"`
	UpdatedAt time.Time
}

// AppEnv returns how an app site's versions run; the zero AppEnv (with
// Site set) when nothing was set.
func (s *Store) AppEnv(ctx context.Context, site string) (AppEnv, error) {
	all, err := s.AppEnvs(ctx, []string{site})
	if err != nil {
		return AppEnv{}, err
	}
	return all[site], nil
}

// AppEnvs is AppEnv for several sites (one query); every name asked for
// is in the answer.
func (s *Store) AppEnvs(ctx context.Context, sites []string) (map[string]AppEnv, error) {
	out := map[string]AppEnv{}
	if len(sites) == 0 {
		return out, nil
	}
	rows, err := s.r.appEnvs.Find(ctx, ablage.Query{Where: ablage.In("site_name", sites...)})
	if err != nil {
		return nil, err
	}
	var by []string
	for _, row := range rows {
		by = append(by, deref(row.UpdatedBy))
	}
	names, err := userNames(ctx, s.r, by)
	if err != nil {
		return nil, err
	}
	links, _, err := siteLinks(ctx, s.r, sites)
	if err != nil {
		return nil, err
	}
	for _, site := range sites {
		out[site] = AppEnv{Site: site}
	}
	for _, row := range rows {
		out[row.SiteName] = AppEnv{Site: row.SiteName, Port: row.Port, Variables: row.Variables, Instance: row.Instance,
			Runs: row.Runs, UpdatedBy: names[deref(row.UpdatedBy)], UpdatedAt: row.UpdatedAt}
	}
	for site, list := range links {
		env := out[site]
		for _, l := range list {
			env.Links = append(env.Links, AppLink{Database: l.Database, Engine: l.db.Engine, Major: l.db.Major, Vars: l.Vars,
				Password: l.db.Password, Runs: l.db.Image != "" && l.db.State == DatabaseReady, Exposed: l.db.PublicPort != 0})
		}
		out[site] = env
	}
	return out, nil
}

// putAppEnv creates or changes the row of env.Site in a transaction: change
// gets what is stored (the zero row when there is none).
func (s *Store) putAppEnv(ctx context.Context, r repos, site string, change func(*appEnvRow)) error {
	if ok, err := r.sites.Exists(ctx, site); err != nil {
		return err
	} else if !ok {
		return errSiteNotFound
	}
	row, err := r.appEnvs.Get(ctx, site)
	create := errors.Is(err, ablage.ErrNotFound)
	if err != nil && !create {
		return err
	}
	if create {
		row = appEnvRow{ID: site, SiteName: site}
	}
	change(&row)
	if create {
		err = r.appEnvs.Create(ctx, &row)
	} else {
		err = r.appEnvs.Replace(ctx, &row)
	}
	if errors.Is(err, ablage.ErrReference) {
		return notFoundf("the user is gone")
	}
	return err
}

// AppSettingsChange is what CommitAppSettings stores at once.
type AppSettingsChange struct {
	// App replaces the settings in site_apps when not nil.
	App *SiteApp
	// Port and Variables replace those of AppEnv.
	Port      int
	Variables []byte
	// By is the id of the user who changes them ("" for none).
	By string
	// Live, when not empty, is the live version that now runs as Instance
	// at Upstream (it was started again with these settings).
	Live     string
	Instance string
	Upstream string
	// Links add or remove links of databases to the site (#241) in the
	// same transaction, in order (moving a link removes one and adds
	// another).
	Links []DatabaseLinkChange
}

// CommitAppSettings stores new settings of an app site in one
// transaction: the settings, the port and variables, and, after a restart
// with them, the name and address the live version runs under now.
func (s *Store) CommitAppSettings(ctx context.Context, site string, c AppSettingsChange) error {
	now := s.now()
	return s.tx(ctx, func(r repos) error {
		if c.App != nil {
			have, err := r.siteApps.First(ctx, ablage.Query{Where: ablage.Eq("site_name", site)})
			if err != nil {
				return missing(err, errNoSiteApp)
			}
			have.HealthPath, have.HealthTimeoutSeconds, have.Preset, have.UpdatedAt = c.App.HealthPath, c.App.HealthTimeoutSeconds, c.App.Preset, now
			have.Dockerfile = c.App.Dockerfile
			if err := r.siteApps.Replace(ctx, &have); err != nil {
				return err
			}
		}
		for _, l := range c.Links {
			if err := applyLinkChange(ctx, r, now, site, l); err != nil {
				return err
			}
		}
		if err := s.putAppEnv(ctx, r, site, func(row *appEnvRow) {
			row.Port, row.Variables, row.UpdatedBy, row.UpdatedAt = c.Port, c.Variables, optional(c.By), now
			if c.Live != "" {
				row.Instance = c.Instance
			}
		}); err != nil {
			return err
		}
		if c.Live == "" {
			return nil
		}
		v, err := r.appVersions.Get(ctx, appVersionID(site, c.Live))
		if err != nil {
			return missing(err, errNoAppVersion)
		}
		v.Upstream, v.UpdatedAt = c.Upstream, now
		return r.appVersions.Replace(ctx, &v)
	})
}

// SetAppInstance records the name the live version of an app site runs
// under in the app service ("" for its own id).
func (s *Store) SetAppInstance(ctx context.Context, site, instance string) error {
	return s.tx(ctx, func(r repos) error {
		return s.putAppEnv(ctx, r, site, func(row *appEnvRow) { row.Instance = instance })
	})
}

// NextAppRun counts one more name for running a version of an app site
// again and returns it (1 for the first).
func (s *Store) NextAppRun(ctx context.Context, site string) (int, error) {
	var n int
	err := s.tx(ctx, func(r repos) error {
		return s.putAppEnv(ctx, r, site, func(row *appEnvRow) {
			row.Runs++
			n = row.Runs
		})
	})
	return n, err
}
