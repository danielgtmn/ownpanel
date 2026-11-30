package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/danielgtmn/ablage"
)

// Databases (#241): a database runs in the app service like an app (an
// engine of internal/dbengine instead of a built image), but it is not a
// site: no domain, no versions, no previews. Names of databases and sites
// share one namespace (both are app names in the app service), so each
// side refuses a name the other has, in the same transaction that takes
// it. A link gives an app site the connection to a database (its socket
// folder and secret variables); links go with either side.

// States of a database (Database.State).
const (
	// DatabaseCreating: its image is being fetched or it starts for the
	// first time.
	DatabaseCreating = "creating"
	// DatabaseReady: it was created; whether it runs right now is the
	// app service's to say.
	DatabaseReady = "ready"
	// DatabaseFailed: creating it failed (Message says why); it can be
	// deleted or created again.
	DatabaseFailed = "failed"
)

// Database is a database as stored.
type Database struct {
	// ID is the row's own id, new for every database (also one with the
	// name of a deleted one): the key of its data in the app service.
	ID   string
	Name string
	// OwnerID is the user it belongs to ("" if none), OwnerName that
	// user's name.
	OwnerID   string
	OwnerName string
	// Engine and Major name the engine and its major version
	// (dbengine.Get, Engine.Image).
	Engine string
	Major  string
	// Version is the name its version has in the app service; Image the
	// ID of the image the app service holds for it ("" until fetched).
	Version string
	Image   string
	// Password is the superuser's password, sealed by the panel
	// (internal/panel/databases.go names the purpose).
	Password []byte
	// MemoryBytes is its memory limit (0: the app service's default);
	// DataBytes the limit of its data asked for when it was created (0:
	// the default). The data limit in force is the app service's.
	MemoryBytes int64
	DataBytes   int64
	State       string
	Message     string
	// PublicPort is the port of the server it is reachable on from outside
	// (#240; 0: only over its socket), PublicAllow the networks that may
	// connect (canonical prefixes; empty: everyone). TLS is its server
	// certificate and key, sealed by the panel (internal/panel names the
	// purpose); nil when it is not exposed.
	PublicPort  int
	PublicAllow []string
	TLS         []byte
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// String keeps the sealed password out of logs.
func (d Database) String() string { return "database " + d.Name }

// GoString is String.
func (d Database) GoString() string { return d.String() }

// DatabaseLink links a database to an app site.
type DatabaseLink struct {
	Database   string
	DatabaseID string
	Site       string
	// Vars maps variable names of the app to fields of the connection
	// ("url", "host", "port", "user", "password", "database").
	Vars      map[string]string
	CreatedAt time.Time
}

// AppLink is a link as an app site runs with it (AppEnv.Links): the
// database's engine and sealed password come along, so the panel can make
// the variables without asking again.
type AppLink struct {
	Database string
	Engine   string
	Major    string
	Vars     map[string]string
	Password []byte
	// Runs: the database was created (it has an image); a link to one
	// that was not is not given to the app.
	Runs bool
	// Exposed: the database is reachable from outside (some engines then
	// want TLS on the socket too, so the URL differs).
	Exposed bool
}

// databaseRow is Database as stored. A user who owns databases cannot be
// deleted (restrict).
type databaseRow struct {
	ID          string
	Name        string  `db:",unique"`
	OwnerID     *string `db:",ref=users,index"`
	Engine      string
	Major       string
	Version     string
	Image       string
	Password    []byte
	MemoryBytes int64
	DataBytes   int64
	State       string
	Message     string
	// PublicPort, PublicAllow (comma-separated prefixes) and TLS (sealed):
	// Database.
	PublicPort  int
	PublicAllow string
	TLS         []byte
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// databaseCARow is the certificate authority that signs the certificates
// of exposed databases (one row, id databaseCAID): its certificate (PEM,
// public) and its key, sealed by the panel. Next and NextKey are the one
// that follows it, made ahead of its end; ChangedAt when the one that
// signs was last replaced (zero: never).
type databaseCARow struct {
	ID        string
	Cert      string
	Key       []byte
	Next      string
	NextKey   []byte
	ChangedAt time.Time
	CreatedAt time.Time
}

const databaseCAID = "ca"

// databaseLinkRow: the id is "<database id>/<site>", so a site is linked
// to a database at most once. Vars is the JSON object of DatabaseLink.Vars.
type databaseLinkRow struct {
	ID         string
	DatabaseID string `db:",ref=databases,cascade,index"`
	SiteName   string `db:",ref=sites,cascade,index"`
	Vars       string
	CreatedAt  time.Time
}

var errNoDatabase = notFoundf("database not found")

func databaseLinkID(dbID, site string) string { return dbID + "/" + site }

// nameTaken refuses a name a site or a database has.
func nameTaken(ctx context.Context, r repos, name string) error {
	if ok, err := r.sites.Exists(ctx, name); err != nil {
		return err
	} else if ok {
		return conflictf("the name %q is already taken by a site", name)
	}
	if n, err := r.databases.Count(ctx, ablage.Eq("name", name)); err != nil {
		return err
	} else if n > 0 {
		return conflictf("the name %q is already taken by a database", name)
	}
	return nil
}

// CreateDatabase stores a new database (state DatabaseCreating unless d
// says otherwise). ErrConflict when a site or database has the name.
func (s *Store) CreateDatabase(ctx context.Context, d Database) (Database, error) {
	if err := ValidateName(d.Name); err != nil {
		return Database{}, err
	}
	if d.State == "" {
		d.State = DatabaseCreating
	}
	now := s.now()
	var out Database
	err := s.tx(ctx, func(r repos) error {
		if err := nameTaken(ctx, r, d.Name); err != nil {
			return err
		}
		row := &databaseRow{Name: d.Name, OwnerID: optional(d.OwnerID), Engine: d.Engine, Major: d.Major, Version: d.Version,
			Image: d.Image, Password: d.Password, MemoryBytes: d.MemoryBytes, DataBytes: d.DataBytes, State: d.State,
			Message: d.Message, CreatedAt: now, UpdatedAt: now}
		if err := r.databases.Create(ctx, row); err != nil {
			if errors.Is(err, ablage.ErrReference) {
				return errUserNotFound
			}
			return dup(err, conflictf("the name %q is already taken by a database", d.Name))
		}
		got, err := databasesOf(ctx, r, []databaseRow{*row})
		if err != nil {
			return err
		}
		out = got[0]
		return nil
	})
	return out, err
}

// Databases returns every database, by name.
func (s *Store) Databases(ctx context.Context) ([]Database, error) {
	rows, err := s.r.databases.Find(ctx, ablage.Query{Where: ablage.All, OrderBy: []ablage.Order{ablage.Asc("name")}})
	if err != nil {
		return nil, err
	}
	return databasesOf(ctx, s.r, rows)
}

// Database returns one database by name.
func (s *Store) Database(ctx context.Context, name string) (Database, error) {
	row, err := s.r.databases.First(ctx, ablage.Query{Where: ablage.Eq("name", name)})
	if err != nil {
		return Database{}, missing(err, errNoDatabase)
	}
	out, err := databasesOf(ctx, s.r, []databaseRow{row})
	if err != nil {
		return Database{}, err
	}
	return out[0], nil
}

// DatabaseNames tells which of names are databases.
func (s *Store) DatabaseNames(ctx context.Context) (map[string]bool, error) {
	rows, err := s.r.databases.Find(ctx, ablage.Query{Where: ablage.All})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, row := range rows {
		out[row.Name] = true
	}
	return out, nil
}

func databasesOf(ctx context.Context, r repos, rows []databaseRow) ([]Database, error) {
	var owners []string
	for _, row := range rows {
		owners = append(owners, deref(row.OwnerID))
	}
	names, err := userNames(ctx, r, owners)
	if err != nil {
		return nil, err
	}
	out := make([]Database, len(rows))
	for i, row := range rows {
		out[i] = Database{ID: row.ID, Name: row.Name, OwnerID: deref(row.OwnerID), OwnerName: names[deref(row.OwnerID)],
			Engine: row.Engine, Major: row.Major, Version: row.Version, Image: row.Image, Password: row.Password,
			MemoryBytes: row.MemoryBytes, DataBytes: row.DataBytes, State: row.State, Message: row.Message,
			PublicPort: row.PublicPort, PublicAllow: splitAllow(row.PublicAllow), TLS: row.TLS,
			CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	}
	return out, nil
}

// DatabaseChange is what UpdateDatabase may change; nil fields stay.
type DatabaseChange struct {
	// ID, when set, changes the database only while the name still names
	// that one: another made with the same name after it was deleted is
	// "not found".
	ID          string
	Image       *string
	Password    []byte
	MemoryBytes *int64
	State       *string
	Message     *string
	// Public, when set, replaces the exposure: the port (0: not exposed),
	// the allowed networks and the sealed TLS files.
	Public *DatabasePublic
}

// DatabasePublic is the exposure of a database (DatabaseChange.Public).
type DatabasePublic struct {
	Port  int
	Allow []string
	TLS   []byte
}

func splitAllow(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// UpdateDatabase changes a database. The id, name, owner and engine never
// change.
func (s *Store) UpdateDatabase(ctx context.Context, name string, c DatabaseChange) (Database, error) {
	var out Database
	err := s.tx(ctx, func(r repos) error {
		row, err := r.databases.First(ctx, ablage.Query{Where: ablage.Eq("name", name)})
		if err != nil {
			return missing(err, errNoDatabase)
		}
		if c.ID != "" && row.ID != c.ID {
			return errNoDatabase
		}
		if c.Image != nil {
			row.Image = *c.Image
		}
		if c.Password != nil {
			row.Password = c.Password
		}
		if c.MemoryBytes != nil {
			row.MemoryBytes = *c.MemoryBytes
		}
		if c.State != nil {
			row.State = *c.State
		}
		if c.Message != nil {
			row.Message = *c.Message
		}
		if p := c.Public; p != nil {
			row.PublicPort, row.PublicAllow, row.TLS = p.Port, strings.Join(p.Allow, ","), p.TLS
			if p.Port == 0 {
				row.PublicAllow, row.TLS = "", nil
			}
		}
		row.UpdatedAt = s.now()
		if err := r.databases.Replace(ctx, &row); err != nil {
			return err
		}
		got, err := databasesOf(ctx, r, []databaseRow{row})
		if err != nil {
			return err
		}
		out = got[0]
		return nil
	})
	return out, err
}

// DeleteDatabase removes a database; ErrConflict while apps are linked to
// it (they are unlinked first, so none keeps using it). It is dropped from
// the lists of access tokens like a site of the name.
func (s *Store) DeleteDatabase(ctx context.Context, name string) error {
	return s.tx(ctx, func(r repos) error {
		row, err := r.databases.First(ctx, ablage.Query{Where: ablage.Eq("name", name)})
		if err != nil {
			return missing(err, errNoDatabase)
		}
		n, err := r.dbLinks.Count(ctx, ablage.Eq("database_id", row.ID))
		if err != nil {
			return err
		}
		if n > 0 {
			return conflictf("apps are linked to the database %s; unlink them first", name)
		}
		if err := r.databases.Delete(ctx, row.ID); err != nil {
			return err
		}
		return dropSiteFromTokens(ctx, r, name)
	})
}

// DatabaseLinksOf returns the links of the given databases, by database
// name (names without links are left out).
func (s *Store) DatabaseLinksOf(ctx context.Context, names ...string) (map[string][]DatabaseLink, error) {
	out := map[string][]DatabaseLink{}
	if len(names) == 0 {
		return out, nil
	}
	dbs, err := s.r.databases.Find(ctx, ablage.Query{Where: ablage.In("name", names...)})
	if err != nil {
		return nil, err
	}
	byID := map[string]databaseRow{}
	var ids []string
	for _, d := range dbs {
		byID[d.ID] = d
		ids = append(ids, d.ID)
	}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.r.dbLinks.Find(ctx, ablage.Query{Where: ablage.In("database_id", ids...), OrderBy: []ablage.Order{ablage.Asc("site_name")}})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		d := byID[row.DatabaseID]
		out[d.Name] = append(out[d.Name], linkOf(row, d.Name))
	}
	return out, nil
}

// SiteDatabaseLinks returns the links of the given sites, by site.
func (s *Store) SiteDatabaseLinks(ctx context.Context, sites ...string) (map[string][]DatabaseLink, error) {
	out := map[string][]DatabaseLink{}
	links, _, err := siteLinks(ctx, s.r, sites)
	if err != nil {
		return nil, err
	}
	for site, list := range links {
		for _, l := range list {
			out[site] = append(out[site], l.DatabaseLink)
		}
	}
	return out, nil
}

type siteLink struct {
	DatabaseLink
	db databaseRow
}

// siteLinks loads the links of sites with their databases (two queries).
func siteLinks(ctx context.Context, r repos, sites []string) (map[string][]siteLink, int, error) {
	out := map[string][]siteLink{}
	if len(sites) == 0 {
		return out, 0, nil
	}
	rows, err := r.dbLinks.Find(ctx, ablage.Query{Where: ablage.In("site_name", sites...)})
	if err != nil {
		return nil, 0, err
	}
	var ids []string
	for _, row := range rows {
		ids = append(ids, row.DatabaseID)
	}
	ids = unique(ids)
	byID := map[string]databaseRow{}
	if len(ids) > 0 {
		dbs, err := r.databases.Find(ctx, ablage.Query{Where: ablage.In("id", ids...)})
		if err != nil {
			return nil, 0, err
		}
		for _, d := range dbs {
			byID[d.ID] = d
		}
	}
	for _, row := range rows {
		d := byID[row.DatabaseID]
		out[row.SiteName] = append(out[row.SiteName], siteLink{linkOf(row, d.Name), d})
	}
	for site := range out {
		slices.SortFunc(out[site], func(a, b siteLink) int {
			switch {
			case a.Database < b.Database:
				return -1
			case a.Database > b.Database:
				return 1
			}
			return 0
		})
	}
	return out, len(rows), nil
}

func linkOf(row databaseLinkRow, name string) DatabaseLink {
	vars := map[string]string{}
	_ = json.Unmarshal([]byte(row.Vars), &vars)
	return DatabaseLink{Database: name, DatabaseID: row.DatabaseID, Site: row.SiteName, Vars: vars, CreatedAt: row.CreatedAt}
}

// DatabaseLinkChange adds or removes the link of one database to the site
// of a CommitAppSettings, in its transaction.
type DatabaseLinkChange struct {
	// Database is the database's name.
	Database string
	// Vars are the link's variables when it is added (or replaced); nil
	// removes the link.
	Vars map[string]string
}

func applyLinkChange(ctx context.Context, r repos, now time.Time, site string, c DatabaseLinkChange) error {
	d, err := r.databases.First(ctx, ablage.Query{Where: ablage.Eq("name", c.Database)})
	if err != nil {
		return missing(err, errNoDatabase)
	}
	id := databaseLinkID(d.ID, site)
	if c.Vars == nil {
		if err := r.dbLinks.Delete(ctx, id); err != nil && !errors.Is(err, ablage.ErrNotFound) {
			return err
		}
		return nil
	}
	raw, err := json.Marshal(maps.Clone(c.Vars))
	if err != nil {
		return err
	}
	row := databaseLinkRow{ID: id, DatabaseID: d.ID, SiteName: site, Vars: string(raw), CreatedAt: now}
	have, err := r.dbLinks.Get(ctx, id)
	switch {
	case err == nil:
		row.CreatedAt = have.CreatedAt
		return r.dbLinks.Replace(ctx, &row)
	case errors.Is(err, ablage.ErrNotFound):
		if err := r.dbLinks.Create(ctx, &row); errors.Is(err, ablage.ErrReference) {
			return errSiteNotFound
		} else if err != nil {
			return err
		}
		return nil
	}
	return err
}

// DatabaseCA is the certificate authority of exposed databases: the
// certificate (PEM) and sealed key of the one that signs, of the one that
// follows it (empty until it is made ahead of the end of the first), and
// when the one that signs was last replaced (zero: never).
type DatabaseCA struct {
	Cert      string
	Key       []byte
	Next      string
	NextKey   []byte
	ChangedAt time.Time
}

// DatabaseCA returns the certificate authority of exposed databases.
// ErrNotFound when there is none yet.
func (s *Store) DatabaseCA(ctx context.Context) (DatabaseCA, error) {
	row, err := s.r.databaseCA.Get(ctx, databaseCAID)
	if err != nil {
		return DatabaseCA{}, missing(err, notFoundf("no certificate authority for databases yet"))
	}
	return DatabaseCA{Cert: row.Cert, Key: row.Key, Next: row.Next, NextKey: row.NextKey, ChangedAt: row.ChangedAt}, nil
}

// PutDatabaseCA stores the certificate authority of exposed databases,
// unless there is one: then it answers ErrConflict and the stored one
// stays.
func (s *Store) PutDatabaseCA(ctx context.Context, ca DatabaseCA) error {
	row := databaseCARow{ID: databaseCAID, Cert: ca.Cert, Key: ca.Key, Next: ca.Next, NextKey: ca.NextKey, ChangedAt: ca.ChangedAt, CreatedAt: s.now()}
	return dup(s.r.databaseCA.Create(ctx, &row), conflictf("there is a certificate authority for databases already"))
}

// ReplaceDatabaseCA stores ca instead of the authority whose certificate
// is was. ErrConflict when another one was stored meanwhile, ErrNotFound
// when there is none.
func (s *Store) ReplaceDatabaseCA(ctx context.Context, was string, ca DatabaseCA) error {
	_, err := s.r.databaseCA.Update(ctx, databaseCAID, func(row *databaseCARow) error {
		if row.Cert != was {
			return conflictf("the certificate authority for databases was changed meanwhile")
		}
		row.Cert, row.Key, row.Next, row.NextKey, row.ChangedAt = ca.Cert, ca.Key, ca.Next, ca.NextKey, ca.ChangedAt
		return nil
	})
	return missing(err, notFoundf("no certificate authority for databases yet"))
}
