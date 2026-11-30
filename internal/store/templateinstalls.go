package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/danielgtmn/ablage"
)

// Installs of app templates (#260): installing answers once the site and
// its databases exist; the rest (the databases start, the links, the first
// build) goes on in the panel. The row says how far it got, so the site's
// page can show it and a restart of the panel finishes or undoes it. It
// outlives the site when the install failed and was undone, so the person
// can still read why; the panel removes such rows after a while.

// States of an install (TemplateInstall.State).
const (
	// TemplateInstalling: it goes on (Step says where).
	TemplateInstalling = "installing"
	// TemplateInstallFailed: it failed and what it created was removed
	// (Message says why).
	TemplateInstallFailed = "failed"
)

// TemplateInstall is an install of an app template as stored.
type TemplateInstall struct {
	// Site is the name of the site it creates (the row's id).
	Site     string
	Template string
	// OwnerID is the user who installs it ("" if the user is gone).
	OwnerID string
	// Databases are the names of the databases it creates.
	Databases []string
	// SiteCreatedAt and DatabaseIDs say which site and databases the
	// install created (Site.CreatedAt, Database.ID; DatabaseIDs in the
	// order of Databases), once it answered: a site or database of the
	// same name made by someone else is not one of them. Zero and nil
	// before.
	SiteCreatedAt time.Time
	DatabaseIDs   []string
	State         string
	// Step is the step it is at (internal/panel names them).
	Step      string
	Message   string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// templateInstallRow is TemplateInstall as stored; Databases is
// comma-separated. The user's installs go with the user.
type templateInstallRow struct {
	ID        string
	OwnerID   *string `db:",ref=users,cascade,index"`
	Template  string
	Databases string
	State     string
	Step      string
	Message   string
	CreatedAt time.Time
	UpdatedAt time.Time
	// SiteCreatedAt and DatabaseIDs (comma-separated): TemplateInstall.
	SiteCreatedAt time.Time
	DatabaseIDs   string
}

var errNoTemplateInstall = notFoundf("no install of a template for this site")

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func templateInstallOf(row templateInstallRow) TemplateInstall {
	return TemplateInstall{Site: row.ID, Template: row.Template, OwnerID: deref(row.OwnerID), Databases: splitList(row.Databases),
		State: row.State, Step: row.Step, Message: row.Message, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		SiteCreatedAt: row.SiteCreatedAt, DatabaseIDs: splitList(row.DatabaseIDs)}
}

// TemplateInstall returns the install of the site name; ErrNotFound if
// there is none.
func (s *Store) TemplateInstall(ctx context.Context, site string) (TemplateInstall, error) {
	row, err := s.r.templateInstalls.Get(ctx, site)
	if err != nil {
		return TemplateInstall{}, missing(err, errNoTemplateInstall)
	}
	return templateInstallOf(row), nil
}

// TemplateInstalls returns every install, oldest first.
func (s *Store) TemplateInstalls(ctx context.Context) ([]TemplateInstall, error) {
	rows, err := s.r.templateInstalls.Find(ctx, ablage.Query{OrderBy: []ablage.Order{ablage.Asc("created_at")}})
	if err != nil {
		return nil, err
	}
	out := make([]TemplateInstall, 0, len(rows))
	for _, row := range rows {
		out = append(out, templateInstallOf(row))
	}
	return out, nil
}

// StartTemplateInstall records an install that starts, in state
// TemplateInstalling. It replaces a failed install of the same site;
// ErrConflict while one of that site is still installing.
func (s *Store) StartTemplateInstall(ctx context.Context, in TemplateInstall) (TemplateInstall, error) {
	now := s.now()
	row := templateInstallRow{ID: in.Site, OwnerID: optional(in.OwnerID), Template: in.Template,
		Databases: strings.Join(in.Databases, ","), State: TemplateInstalling, Step: in.Step, CreatedAt: now, UpdatedAt: now}
	err := s.tx(ctx, func(r repos) error {
		have, err := r.templateInstalls.Get(ctx, in.Site)
		switch {
		case errors.Is(err, ablage.ErrNotFound):
		case err != nil:
			return err
		case have.State == TemplateInstalling:
			return conflictf("%s is being installed", in.Site)
		default:
			if err := r.templateInstalls.Delete(ctx, in.Site); err != nil {
				return err
			}
		}
		err = r.templateInstalls.Create(ctx, &row)
		if errors.Is(err, ablage.ErrReference) {
			return notFoundf("the user is gone")
		}
		return err
	})
	if err != nil {
		return TemplateInstall{}, err
	}
	return templateInstallOf(row), nil
}

// TemplateInstallChange changes an install; nil fields stay.
type TemplateInstallChange struct {
	State   *string
	Step    *string
	Message *string
	// SiteCreatedAt and DatabaseIDs (when not nil) record what the
	// install created.
	SiteCreatedAt *time.Time
	DatabaseIDs   []string
}

// UpdateTemplateInstall changes the install of site.
func (s *Store) UpdateTemplateInstall(ctx context.Context, site string, c TemplateInstallChange) (TemplateInstall, error) {
	row, err := s.r.templateInstalls.Update(ctx, site, func(row *templateInstallRow) error {
		if c.State != nil {
			row.State = *c.State
		}
		if c.Step != nil {
			row.Step = *c.Step
		}
		if c.Message != nil {
			row.Message = *c.Message
		}
		if c.SiteCreatedAt != nil {
			row.SiteCreatedAt = *c.SiteCreatedAt
		}
		if c.DatabaseIDs != nil {
			row.DatabaseIDs = strings.Join(c.DatabaseIDs, ",")
		}
		row.UpdatedAt = s.now()
		return nil
	})
	if err != nil {
		return TemplateInstall{}, missing(err, errNoTemplateInstall)
	}
	return templateInstallOf(row), nil
}

// DeleteTemplateInstall removes the install of site (none is no error).
func (s *Store) DeleteTemplateInstall(ctx context.Context, site string) error {
	if err := s.r.templateInstalls.Delete(ctx, site); err != nil && !errors.Is(err, ablage.ErrNotFound) {
		return err
	}
	return nil
}
