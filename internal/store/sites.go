package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/danielgtmn/ablage"
)

// Site is one hosted static site.
type Site struct {
	Name    string
	Domains []string
	OwnerID string // "" while nobody owns it (imported before the first admin)
	Owner   string // the owner's user name, "" if none
	// CreatedAt is when the site was created (whole seconds); zero if not
	// known.
	CreatedAt time.Time
	// BackupExcluded: the site's files are left out of every backup.
	BackupExcluded bool
	// Kind is "" for a site of files and SiteKindApp for one that runs as
	// an app (#143).
	Kind string
}

// SiteKindApp is the Kind of a site that runs as an app.
const SiteKindApp = "app"

var errSiteNotFound = notFoundf("site not found")

// Sites returns all sites sorted by name.
func (s *Store) Sites(ctx context.Context) ([]Site, error) {
	return querySites(ctx, s.r, ablage.All)
}

// Site returns one site.
func (s *Store) Site(ctx context.Context, name string) (Site, error) {
	return siteIn(ctx, s.r, name)
}

func siteIn(ctx context.Context, r repos, name string) (Site, error) {
	list, err := querySites(ctx, r, ablage.Eq("id", name))
	if err != nil {
		return Site{}, err
	}
	if len(list) == 0 {
		return Site{}, errSiteNotFound
	}
	return list[0], nil
}

// querySites lists the sites matching where, with their domains and owner
// names (one query each).
func querySites(ctx context.Context, r repos, where ablage.Cond) ([]Site, error) {
	rows, err := r.sites.Find(ctx, ablage.Query{Where: where})
	if err != nil {
		return nil, err
	}
	out := make([]Site, len(rows))
	index := map[string]int{}
	names := make([]string, len(rows))
	owners := make([]string, 0, len(rows))
	for i, row := range rows {
		out[i] = Site{Name: row.ID, Domains: []string{}, OwnerID: deref(row.OwnerID), CreatedAt: row.CreatedAt, BackupExcluded: row.BackupExcluded, Kind: row.Kind}
		index[row.ID] = i
		names[i] = row.ID
		owners = append(owners, out[i].OwnerID)
	}
	if len(rows) == 0 {
		return out, nil
	}
	users, err := userNames(ctx, r, owners)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Owner = users[out[i].OwnerID]
	}
	domains, err := r.siteDomains.Find(ctx, ablage.Query{Where: ablage.In("site_name", names...)})
	if err != nil {
		return nil, err
	}
	for _, d := range domains {
		i := index[d.SiteName]
		out[i].Domains = append(out[i].Domains, d.ID)
	}
	return out, nil
}

// CreateSite adds a site owned by ownerID ("" for nobody). Domains are
// normalized and must not belong to another site.
func (s *Store) CreateSite(ctx context.Context, name string, domains []string, ownerID string) (Site, error) {
	return s.createSite(ctx, name, domains, ownerID, nil, 0)
}

// CreateAppSite adds a site that runs as an app (#143), with its settings
// and the port it listens on (0: its image's, #144), like CreateSite.
func (s *Store) CreateAppSite(ctx context.Context, name string, domains []string, ownerID string, app SiteApp, port int) (Site, error) {
	return s.createSite(ctx, name, domains, ownerID, &app, port)
}

func (s *Store) createSite(ctx context.Context, name string, domains []string, ownerID string, app *SiteApp, port int) (Site, error) {
	if err := ValidateName(name); err != nil {
		return Site{}, err
	}
	clean, err := NormalizeDomains(domains)
	if err != nil {
		return Site{}, err
	}
	var site Site
	err = s.tx(ctx, func(r repos) error {
		row := &siteRow{ID: name, OwnerID: optional(ownerID), CreatedAt: s.now()}
		if app != nil {
			row.Kind = SiteKindApp
		}
		// Databases share the namespace of sites (#241).
		if n, err := r.databases.Count(ctx, ablage.Eq("name", name)); err != nil {
			return err
		} else if n > 0 {
			return conflictf("the name %q is already taken by a database", name)
		}
		if err := r.sites.Create(ctx, row); err != nil {
			if errors.Is(err, ablage.ErrReference) {
				return errUserNotFound
			}
			return dup(err, conflictf("the site name %q is already taken", name))
		}
		if err := replaceDomains(ctx, r, name, clean); err != nil {
			return err
		}
		if app != nil {
			if err := r.siteApps.Create(ctx, &siteAppRow{SiteName: name, HealthPath: app.HealthPath,
				HealthTimeoutSeconds: app.HealthTimeoutSeconds, Preset: app.Preset, Dockerfile: app.Dockerfile, Image: app.Image, UpdatedAt: s.now(), CreatedAt: s.now(),
				User: app.User, MemoryBytes: app.MemoryBytes}); err != nil {
				return err
			}
			if port != 0 {
				if err := s.putAppEnv(ctx, r, name, func(row *appEnvRow) {
					row.Port, row.UpdatedBy, row.UpdatedAt = port, optional(ownerID), s.now()
				}); err != nil {
					return err
				}
			}
		}
		site, err = siteIn(ctx, r, name)
		return err
	})
	return site, err
}

// SetDomains replaces the domains of an existing site.
func (s *Store) SetDomains(ctx context.Context, name string, domains []string) (Site, error) {
	clean, err := NormalizeDomains(domains)
	if err != nil {
		return Site{}, err
	}
	var site Site
	err = s.tx(ctx, func(r repos) error {
		if _, err := siteIn(ctx, r, name); err != nil {
			return err
		}
		if err := replaceDomains(ctx, r, name, clean); err != nil {
			return err
		}
		site, err = siteIn(ctx, r, name)
		return err
	})
	return site, err
}

func replaceDomains(ctx context.Context, r repos, name string, domains []string) error {
	taken, err := r.siteDomains.Find(ctx, ablage.Query{Where: ablage.And(ablage.In("id", domains...), ablage.Ne("site_name", name))})
	if err != nil {
		return err
	}
	if len(taken) > 0 {
		// The first in the list, as the domains are sorted.
		return &DomainTakenError{Domain: taken[0].ID, Site: taken[0].SiteName}
	}
	if err := domainRedirects(ctx, r, domains); err != nil {
		return err
	}
	if _, err := r.siteDomains.DeleteWhere(ctx, ablage.Eq("site_name", name)); err != nil {
		return err
	}
	for _, d := range domains {
		if err := r.siteDomains.Create(ctx, &siteDomainRow{ID: d, SiteName: name}); err != nil {
			return err
		}
	}
	return dropStrayPathRedirects(ctx, r, name, domains)
}

// DeleteSite removes a site and its domains, and drops it from the site
// lists of access tokens, so a later site with the same name is not covered
// by an old token.
func (s *Store) DeleteSite(ctx context.Context, name string) error {
	return s.tx(ctx, func(r repos) error {
		if err := r.sites.Delete(ctx, name); err != nil {
			return missing(err, errSiteNotFound)
		}
		return dropSiteFromTokens(ctx, r, name)
	})
}

// MakeAppSite turns a site of files into one that runs as an app (#216),
// with new settings. The settings row is new, so its id (the key of the
// app's data, #147) and creation time never match data of an app the site
// was before. ErrConflict when the site runs as an app already.
func (s *Store) MakeAppSite(ctx context.Context, name string, app SiteApp) (Site, error) {
	var site Site
	err := s.tx(ctx, func(r repos) error {
		if _, err := r.sites.Update(ctx, name, func(row *siteRow) error {
			if row.Kind == SiteKindApp {
				return conflictf("the site runs as an app already")
			}
			row.Kind = SiteKindApp
			return nil
		}); err != nil {
			return missing(err, errSiteNotFound)
		}
		// Rows a site of files cannot have; none are left by MakeFilesSite.
		if err := dropAppRows(ctx, r, name); err != nil {
			return err
		}
		if err := r.siteApps.Create(ctx, &siteAppRow{SiteName: name, HealthPath: app.HealthPath,
			HealthTimeoutSeconds: app.HealthTimeoutSeconds, Preset: app.Preset, Dockerfile: app.Dockerfile, Image: app.Image, UpdatedAt: s.now(), CreatedAt: s.now(),
			User: app.User, MemoryBytes: app.MemoryBytes}); err != nil {
			return err
		}
		var err error
		site, err = siteIn(ctx, r, name)
		return err
	})
	return site, err
}

// MakeFilesSite turns a site that runs as an app into a site of files
// (#216). Only the kind changes: RevertFilesSite undoes it while the app's
// rows are still there, DropAppRows removes them once the change is done.
// ErrConflict when it is a site of files already.
func (s *Store) MakeFilesSite(ctx context.Context, name string) (Site, error) {
	return s.setSiteKind(ctx, name, SiteKindApp, "")
}

// RevertFilesSite turns a site back into an app after MakeFilesSite, when
// the rest of the change failed.
func (s *Store) RevertFilesSite(ctx context.Context, name string) (Site, error) {
	return s.setSiteKind(ctx, name, "", SiteKindApp)
}

func (s *Store) setSiteKind(ctx context.Context, name, from, to string) (Site, error) {
	var site Site
	err := s.tx(ctx, func(r repos) error {
		if _, err := r.sites.Update(ctx, name, func(row *siteRow) error {
			if row.Kind != from {
				return conflictf("the kind of the site changed meanwhile")
			}
			row.Kind = to
			return nil
		}); err != nil {
			return missing(err, errSiteNotFound)
		}
		var err error
		site, err = siteIn(ctx, r, name)
		return err
	})
	return site, err
}

// DropAppRows removes the settings, port and variables and the rows of
// the versions of a site that no longer runs as an app (their releases
// stay). ErrConflict when it runs as an app.
func (s *Store) DropAppRows(ctx context.Context, name string) error {
	return s.tx(ctx, func(r repos) error {
		row, err := r.sites.Get(ctx, name)
		if err != nil {
			return missing(err, errSiteNotFound)
		}
		if row.Kind == SiteKindApp {
			return conflictf("the site runs as an app")
		}
		return dropAppRows(ctx, r, name)
	})
}

// dropAppRows removes what a site keeps while it runs as an app.
func dropAppRows(ctx context.Context, r repos, name string) error {
	if _, err := r.siteApps.DeleteWhere(ctx, ablage.Eq("site_name", name)); err != nil {
		return err
	}
	if _, err := r.appEnvs.DeleteWhere(ctx, ablage.Eq("site_name", name)); err != nil {
		return err
	}
	// A site of files is linked to no database (#241).
	if _, err := r.dbLinks.DeleteWhere(ctx, ablage.Eq("site_name", name)); err != nil {
		return err
	}
	_, err := r.appVersions.DeleteWhere(ctx, ablage.Eq("site_name", name))
	return err
}

// ImportStateFile moves the sites of the former JSON state file into the
// database, once: only if the database has no sites yet. The file is renamed
// to <file>.imported afterwards. Imported sites belong to the first admin, or
// to nobody until an admin exists. It reports how many sites were imported.
func (s *Store) ImportStateFile(ctx context.Context, file string) (int, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var list []struct {
		Name    string   `json:"name"`
		Domains []string `json:"domains"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return 0, fmt.Errorf("parse %s: %w", file, err)
	}
	n, err := s.r.sites.Count(ctx, ablage.All)
	if err != nil {
		return 0, err
	}
	if n > 0 {
		return 0, nil
	}
	err = s.tx(ctx, func(r repos) error {
		var owner *string
		admin, err := r.users.First(ctx, ablage.Query{Where: ablage.Eq("role", RoleAdmin), OrderBy: []ablage.Order{ablage.Asc("created_at")}})
		switch {
		case err == nil:
			owner = &admin.ID
		case !errors.Is(err, ablage.ErrNotFound):
			return err
		}
		for _, site := range list {
			if err := ValidateName(site.Name); err != nil {
				return err
			}
			clean, err := NormalizeDomains(site.Domains)
			if err != nil {
				return err
			}
			if err := r.sites.Create(ctx, &siteRow{ID: site.Name, OwnerID: owner, CreatedAt: s.now()}); err != nil {
				return err
			}
			if err := replaceDomains(ctx, r, site.Name, clean); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("import %s: %w", file, err)
	}
	return len(list), os.Rename(file, file+".imported")
}

// SetSiteBackupExcluded sets whether a site's files are left out of every
// backup.
func (s *Store) SetSiteBackupExcluded(ctx context.Context, name string, excluded bool) error {
	if name == "" {
		return errSiteNotFound
	}
	return missing(s.r.sites.Patch(ctx, name, ablage.Row{"backup_excluded": excluded}), errSiteNotFound)
}

// BackupExclusionCounts returns how many sites and mailboxes are left out
// of every backup.
func (s *Store) BackupExclusionCounts(ctx context.Context) (sites, mailboxes int, err error) {
	ns, err := s.r.sites.Count(ctx, ablage.Eq("backup_excluded", true))
	if err != nil {
		return 0, 0, err
	}
	nm, err := s.r.mailboxes.Count(ctx, ablage.Eq("backup_excluded", true))
	if err != nil {
		return 0, 0, err
	}
	return int(ns), int(nm), nil
}

// BackupExclusions returns the names of the sites and the storage ids of
// the mailboxes left out of every backup, sorted.
func (s *Store) BackupExclusions(ctx context.Context) (sites, mailboxes []string, err error) {
	srows, err := s.r.sites.Find(ctx, ablage.Query{Where: ablage.Eq("backup_excluded", true), OrderBy: []ablage.Order{ablage.Asc("id")}})
	if err != nil {
		return nil, nil, err
	}
	mrows, err := s.r.mailboxes.Find(ctx, ablage.Query{Where: ablage.Eq("backup_excluded", true), OrderBy: []ablage.Order{ablage.Asc("storage_id")}})
	if err != nil {
		return nil, nil, err
	}
	sites, mailboxes = []string{}, []string{}
	for _, r := range srows {
		sites = append(sites, r.ID)
	}
	for _, r := range mrows {
		mailboxes = append(mailboxes, r.StorageID)
	}
	return sites, mailboxes, nil
}
