package panel

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtmn/ownpanel/internal/appimage"
	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// Databases (#241). A database runs in the app service like an app, as an
// engine of internal/dbengine (apps.Spec.Engine) from the engine's pinned
// image, which the build service fetches like a ready-made image (#238).
// It is its own resource, not a site: no domain, versions or previews.
// Names of databases and sites share one namespace (store.CreateDatabase,
// store.createSite).
//
//   - Who sees it: its owner and administrators; an access token limited
//     to sites sees it when its name is in the token's list. Others get
//     "not found".
//   - Who changes it (links, password, restore, delete): who sees it, not
//     with a read-only token. Deleting needs the confirmation that its data
//     goes (delete_data), and a token limited to sites cannot delete.
//   - Limits (memory, data) are changed by administrators only, as the
//     data limit of apps.
//
// The superuser's password is generated (generateDatabasePassword), sealed
// with databasePasswordPurpose, and shown only in the answer that creates
// the database and the one that resets the password. It never appears in
// logs, activity entries or errors.
//
// A link gives an app site the database: the app service mounts the
// database's socket folder into the site's versions (apps.Spec.Uses) and
// the link's variables carry the connection (appLink, appsettings.go).
// Linking and unlinking restart the live version without downtime, like
// a change of its variables (applyAppSettings). Resetting the password
// changes it inside the database (the engine's fixed SetPassword command
// through the app service), runs the database with it, then restarts the
// linked apps with the new variables.
//
// A database can also be reached from outside on a public port of the
// server, with TLS (#240, databaseexpose.go): the connection then gets an
// outside address next to the inside one.

// databasePasswordPurpose is the purpose of a sealed database password.
// It is part of the stored format: never change it.
const databasePasswordPurpose = "ownpanel database password"

// Connection fields a link can give an app (DatabaseLink.Vars values).
const (
	DatabaseFieldURL      = "url"
	DatabaseFieldHost     = "host"
	DatabaseFieldPort     = "port"
	DatabaseFieldUser     = "user"
	DatabaseFieldPassword = "password"
	DatabaseFieldDatabase = "database"
)

// DatabaseFields lists the connection fields in the order they are shown.
var DatabaseFields = []string{DatabaseFieldURL, DatabaseFieldHost, DatabaseFieldPort, DatabaseFieldUser, DatabaseFieldPassword, DatabaseFieldDatabase}

// secretDatabaseField: the field holds the password, so its variable is
// secret (blanked out of the app's log, never shown again).
func secretDatabaseField(f string) bool { return f == DatabaseFieldURL || f == DatabaseFieldPassword }

const (
	// DefaultDatabaseVariable is the variable a link sets when it names
	// none: the connection URL.
	DefaultDatabaseVariable = "DATABASE_URL"
	// MaxDatabaseLinkVariables is how many variables one link may set.
	MaxDatabaseLinkVariables = 8
	// DatabaseCodeLinked: a database with links is deleted only when the
	// request confirms that they go (Error.Code).
	DatabaseCodeLinked = "database_linked"
	// DatabaseCodeAppNeedsIt: an app did not start without the database,
	// so it was not unlinked; it is when the request confirms that the app
	// is stopped (UnlinkInput.StopApp, DeleteDatabaseInput.StopApps).
	DatabaseCodeAppNeedsIt = "app_needs_database"
	// CodeSiteDeleted: the site was deleted, but not all that should go
	// with it (DeleteSiteWith); the message says what is left.
	CodeSiteDeleted = "site_deleted"
)

// Times of creating a database; variables so tests can lower them.
var (
	// databaseStartWait is how long a new database may take until it
	// accepts connections (the first start initialises its files).
	databaseStartWait = 4 * time.Minute
	// databaseBuildWait bounds fetching the engine's image.
	databaseBuildWait = 20 * time.Minute
)

// databasePort is the port of an engine's server: libpq names the socket
// file after it, and the app service gives every version a container port.
func databasePort(engine string) int {
	if e, ok := dbengine.Get(engine); ok && e.Port != 0 {
		return e.Port
	}
	return 5432
}

// databaseEngineLabel is the engine's product name as people know it.
func databaseEngineLabel(engine string) string {
	if e, ok := dbengine.Get(engine); ok && e.Label != "" {
		return e.Label
	}
	return engine
}

// DatabaseRunner is what the panel uses of the app service for databases
// beyond running them. *apps.Client satisfies it.
type DatabaseRunner interface {
	SetDatabasePassword(ctx context.Context, app, pw string) error
	Dump(ctx context.Context, app string) (io.ReadCloser, error)
	Restore(ctx context.Context, app string, r io.Reader) error
}

func (s *Service) databaseRunner() DatabaseRunner {
	if s.apps == nil {
		return nil
	}
	r, _ := s.apps.(DatabaseRunner)
	return r
}

// DatabaseInput creates a database (CreateDatabase).
type DatabaseInput struct {
	Name string `json:"name"`
	// Engine is a dbengine name ("" for postgres); Major one of its major
	// versions ("" for the newest).
	Engine string `json:"engine"`
	Major  string `json:"major"`
	// DataMB is how much data it may keep (0: the app service's default).
	// Above the default only administrators may ask.
	DataMB int64 `json:"data_mb"`
	// MemoryMB is its memory limit (0: the default); administrators only.
	MemoryMB int64 `json:"memory_mb"`
}

// Database is a database as shown.
type Database struct {
	Name        string `json:"name"`
	Engine      string `json:"engine"`
	EngineLabel string `json:"engine_label"`
	Major       string `json:"major"`
	Owner       string `json:"owner,omitempty"`
	// State is creating (its image is fetched or it starts the first
	// time), failed (Message says why) or ready (created).
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	// Status is how it runs in the app service; nil when that is not
	// known (no app service, it does not answer, or not created yet).
	Status *DatabaseStatus `json:"status,omitempty"`
	// Data is what its data uses and may hold; nil when not known.
	Data *DatabaseData `json:"data,omitempty"`
	// MemoryBytes is its memory limit in force (0 when not known).
	MemoryBytes int64          `json:"memory_bytes"`
	Links       []DatabaseLink `json:"links"`
	// Connection is how linked apps reach it, and while it is reachable
	// from outside also how others do (Connection.Outside), without the
	// password.
	Connection DatabaseConnection `json:"connection"`
	// PublicOffered: this server can make databases reachable from outside
	// (only known to who may change the database; false when unknown).
	PublicOffered bool `json:"public_offered"`
	// PublicUnknown: whether it can is not known right now (the service
	// that runs apps did not answer); only for who may change it.
	PublicUnknown bool `json:"public_unknown,omitempty"`
	// Password is the superuser's password: only in the answer that
	// created the database or reset the password, never again.
	Password string `json:"password,omitempty"`
	// Problems are things that did not work after the main change did
	// (a linked app that could not be restarted with a new password).
	Problems []string `json:"problems,omitempty"`
	// CanChange: the actor may link it, reset its password, restore and
	// delete it; CanSetLimits: the actor may change its limits.
	CanChange    bool      `json:"can_change"`
	CanSetLimits bool      `json:"can_set_limits"`
	CreatedAt    time.Time `json:"created_at"`
}

// String keeps the password out of logs.
func (d Database) String() string { return "database " + d.Name }

// GoString is String.
func (d Database) GoString() string { return d.String() }

// DatabaseStatus is how a database runs.
type DatabaseStatus struct {
	// State is that of its version in the app service (apps.State*).
	State string `json:"state"`
	// Ready: it accepts connections (its readiness check passes).
	Ready    bool   `json:"ready"`
	Message  string `json:"message,omitempty"`
	Restarts int    `json:"restarts"`
	Since    string `json:"since,omitempty"`
	// MemoryBytes is what it uses now (0 when not measured).
	MemoryBytes int64 `json:"memory_used_bytes,omitempty"`
}

// DatabaseData is the data of a database.
type DatabaseData struct {
	UsedBytes  int64 `json:"used_bytes"`
	LimitBytes int64 `json:"limit_bytes"`
	// MaxLimitBytes is the most an administrator may set.
	MaxLimitBytes int64 `json:"max_limit_bytes,omitempty"`
}

// DatabaseLink is an app site linked to a database.
type DatabaseLink struct {
	Site string `json:"site"`
	// Vars maps the app's variables to connection fields
	// (DatabaseFields).
	Vars map[string]string `json:"vars"`
	// Only links of sites the actor may see are shown.
	CreatedAt time.Time `json:"created_at"`
}

// DatabaseConnection is how an app on this server reaches a database: the
// fields a link can give it (DatabaseFields). Password is empty unless it
// is shown once (creation, reset) or given to an app.
type DatabaseConnection struct {
	URL      string `json:"url"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password,omitempty"`
	Database string `json:"database"`
	// Outside is how clients elsewhere connect while the database is
	// reachable from outside (#240); nil otherwise.
	Outside *DatabaseOutside `json:"outside,omitempty"`
}

// String keeps the password out of logs.
func (c DatabaseConnection) String() string { return "connection to " + c.Host }

// GoString is String.
func (c DatabaseConnection) GoString() string { return c.String() }

// field is the value of one connection field.
func (c DatabaseConnection) field(f string) string {
	switch f {
	case DatabaseFieldURL:
		return c.URL
	case DatabaseFieldHost:
		return c.Host
	case DatabaseFieldPort:
		return strconv.Itoa(c.Port)
	case DatabaseFieldUser:
		return c.User
	case DatabaseFieldPassword:
		return c.Password
	case DatabaseFieldDatabase:
		return c.Database
	}
	return ""
}

// databaseConnection is the connection to the database name of engine,
// with pw ("" leaves the password out, also of the URL). exposed: the
// database is reachable from outside, which changes the URL of engines
// that then want TLS on the socket too (dbengine.Engine.SocketTLS).
func databaseConnection(name, engine, pw string, exposed bool) DatabaseConnection {
	e, _ := dbengine.Get(engine)
	host := apps.SocketsPath + "/" + name
	// Who apps connect as and to: the engine's superuser and database
	// (#241 gives every database one of each).
	user, db := e.Superuser, e.Database
	u := e.URL(host, db, user, pw)
	if exposed {
		u = e.PublicURL(host, db, user, pw)
	}
	if pw == "" {
		u = withoutEmptyPassword(u, user)
	}
	return DatabaseConnection{URL: u, Host: host, Port: databasePort(engine), User: user, Password: pw, Database: db}
}

// withoutEmptyPassword: user:@host means an empty password; the URL
// without one names only the user.
func withoutEmptyPassword(u, user string) string {
	return strings.Replace(u, user+":@", user+"@", 1)
}

// DatabaseEngine is an engine people can choose.
type DatabaseEngine struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	// Majors are its major versions, the newest first.
	Majors []string `json:"majors"`
}

// DatabaseList is what Databases answers.
type DatabaseList struct {
	Databases []Database `json:"databases"`
	// Engines are what can be created; Offered says whether this server
	// can create databases now (it runs apps).
	Engines []DatabaseEngine `json:"engines"`
	Offered bool             `json:"offered"`
	// DefaultDataMB and MaxDataMB bound the size the actor may ask for
	// when creating one (0 when not known).
	DefaultDataMB int64 `json:"default_data_mb"`
	MaxDataMB     int64 `json:"max_data_mb"`
}

func databaseEngines() []DatabaseEngine {
	var out []DatabaseEngine
	for _, name := range dbengine.Names() {
		e, _ := dbengine.Get(name)
		de := DatabaseEngine{Name: name, Label: databaseEngineLabel(name)}
		for i := len(e.Versions) - 1; i >= 0; i-- {
			de.Majors = append(de.Majors, e.Versions[i].Major)
		}
		out = append(out, de)
	}
	return out
}

// canSeeDatabase: the actor may see the database.
func (a Actor) canSeeDatabase(d store.Database) bool {
	if !a.authenticated() {
		return false
	}
	if a.Sites != nil && !slices.Contains(a.Sites, d.Name) {
		return false
	}
	return a.Admin || d.OwnerID == a.UserID
}

func (a Actor) canChangeDatabase(d store.Database) bool {
	return a.canSeeDatabase(d) && !a.ReadOnly
}

// visibleDatabase returns the database for the actor; NotFound when it is
// not there or the actor may not see it.
func (s *Service) visibleDatabase(ctx context.Context, a Actor, name string) (store.Database, error) {
	if err := needAuth(a); err != nil {
		return store.Database{}, err
	}
	d, err := s.store.Database(ctx, name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Database{}, errorf(NotFound, "database not found")
		}
		return store.Database{}, storeError(err)
	}
	if !a.canSeeDatabase(d) {
		return store.Database{}, errorf(NotFound, "database not found")
	}
	return d, nil
}

// changeableDatabase is visibleDatabase for a change.
func (s *Service) changeableDatabase(ctx context.Context, a Actor, name string) (store.Database, error) {
	d, err := s.visibleDatabase(ctx, a, name)
	if err != nil {
		return store.Database{}, err
	}
	if err := needWrite(a); err != nil {
		return store.Database{}, err
	}
	return d, nil
}

// sameDatabase reads d again (under its lock): NotFound when it was
// deleted meanwhile, also when another has its name now.
func (s *Service) sameDatabase(ctx context.Context, d store.Database) (store.Database, error) {
	cur, err := s.store.Database(ctx, d.Name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Database{}, errorf(NotFound, "database not found")
		}
		return store.Database{}, storeError(err)
	}
	if cur.ID != d.ID {
		return store.Database{}, errorf(NotFound, "database not found")
	}
	return cur, nil
}

// generateDatabasePassword makes a password of 43 letters, digits, - and
// _ (dbengine.ValidPassword).
func generateDatabasePassword() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Service) sealDatabasePassword(pw string) ([]byte, error) {
	if s.secrets == nil {
		return nil, errorf(Internal, "no secret key configured; a database password cannot be stored")
	}
	return s.secrets.Seal([]byte(pw), databasePasswordPurpose), nil
}

// errDatabasePasswordUnreadable says why a database cannot run or be
// linked when its password cannot be read.
const errDatabasePasswordUnreadable = "the database's password cannot be read (the server's secret key has changed or it is damaged); reset the password"

func (s *Service) openDatabasePassword(sealed []byte) (string, error) {
	if s.secrets == nil || len(sealed) == 0 {
		return "", errorf(Conflict, "%s", errDatabasePasswordUnreadable)
	}
	raw, err := s.secrets.Open(sealed, databasePasswordPurpose)
	if err != nil {
		return "", errorf(Conflict, "%s", errDatabasePasswordUnreadable)
	}
	return string(raw), nil
}

// databaseSpec is the one place that says how a database runs; pub is its
// exposure (databasePublic).
func databaseSpec(d store.Database, pw string, pub *apps.Public) apps.Spec {
	e, _ := dbengine.Get(d.Engine)
	secret := ""
	if len(e.Password) > 0 {
		secret = e.Password[0]
	}
	return apps.Spec{
		Image:     d.Image,
		Port:      databasePort(d.Engine),
		Engine:    d.Engine,
		Secrets:   map[string]string{secret: pw},
		DataKey:   d.ID,
		DataSince: unixOrZero(d.CreatedAt),
		Limits:    apps.Limits{MemoryBytes: d.MemoryBytes},
		Public:    pub,
	}
}

// databaseWork tracks databases being created in this panel.
type databaseWork struct {
	mu       sync.Mutex
	creating map[string]bool
	// done is closed when a creation ends (tests wait for it).
	done map[string]chan struct{}
}

func (w *databaseWork) start(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.creating == nil {
		w.creating, w.done = map[string]bool{}, map[string]chan struct{}{}
	}
	if w.creating[name] {
		return false
	}
	w.creating[name] = true
	w.done[name] = make(chan struct{})
	return true
}

func (w *databaseWork) end(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.creating, name)
	if ch := w.done[name]; ch != nil {
		close(ch)
		delete(w.done, name)
	}
}

func (w *databaseWork) busy(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.creating[name]
}

// waitCreated waits until the creation of name ends (or none runs).
func (w *databaseWork) waitCreated(ctx context.Context, name string) {
	w.mu.Lock()
	ch := w.done[name]
	w.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case <-ch:
	case <-ctx.Done():
	}
}

// Databases lists the databases the actor may see, with what the server
// can create.
func (s *Service) Databases(ctx context.Context, a Actor) (DatabaseList, error) {
	if err := needAuth(a); err != nil {
		return DatabaseList{}, err
	}
	all, err := s.store.Databases(ctx)
	if err != nil {
		return DatabaseList{}, storeError(err)
	}
	var mine []store.Database
	for _, d := range all {
		if a.canSeeDatabase(d) {
			mine = append(mine, d)
		}
	}
	out := DatabaseList{Databases: s.databaseViews(ctx, a, mine), Engines: databaseEngines(), Offered: s.appsOffered(ctx)}
	if out.Offered {
		out.DefaultDataMB, out.MaxDataMB = s.databaseDataBounds(ctx, a)
	}
	return out, nil
}

// databaseDataBounds are the default data limit and the most the actor
// may ask for, in MB.
func (s *Service) databaseDataBounds(ctx context.Context, a Actor) (def, most int64) {
	r := s.appRunner()
	if r == nil {
		return 0, 0
	}
	qctx, cancel := context.WithTimeout(ctx, buildStatusTimeout)
	defer cancel()
	st, err := r.Status(qctx)
	if err != nil {
		return 0, 0
	}
	def = apps.DefaultDataBytes >> 20
	left := (st.DataBytes - st.DataAssignedBytes) >> 20
	if !a.administers() {
		return def, max(min(def, left), 0)
	}
	return def, max(left, 0)
}

// Database returns one database.
func (s *Service) Database(ctx context.Context, a Actor, name string) (Database, error) {
	d, err := s.visibleDatabase(ctx, a, name)
	if err != nil {
		return Database{}, err
	}
	return s.databaseViews(ctx, a, []store.Database{d})[0], nil
}

// databaseViews shows databases: one question to the app service for the
// versions and one for the data, one query for the links.
func (s *Service) databaseViews(ctx context.Context, a Actor, list []store.Database) []Database {
	out := make([]Database, 0, len(list))
	if len(list) == 0 {
		return out
	}
	names := make([]string, len(list))
	for i, d := range list {
		names[i] = d.Name
	}
	links, err := s.store.DatabaseLinksOf(ctx, names...)
	if err != nil {
		slog.Error("reading the links of databases", "err", err)
	}
	var instances map[string]apps.Instance
	var data map[string]apps.Data
	var status *apps.Status
	if r := s.appRunner(); r != nil {
		qctx, cancel := context.WithTimeout(ctx, buildStatusTimeout)
		if l, err := r.List(qctx); err == nil {
			instances = map[string]apps.Instance{}
			for _, in := range l {
				instances[in.App+"/"+in.Version] = in
			}
		}
		if dr := s.appDataRunner(); dr != nil {
			if l, err := dr.DataList(qctx); err == nil {
				data = map[string]apps.Data{}
				for _, d := range l {
					data[d.App] = d
				}
			}
		}
		changes := slices.ContainsFunc(list, a.canChangeDatabase)
		if a.administers() || changes {
			if st, err := r.Status(qctx); err == nil {
				status = &st
			}
		}
		cancel()
	}
	// The authority, once, when one of them is exposed.
	var ca store.DatabaseCA
	if slices.ContainsFunc(list, func(d store.Database) bool { return d.PublicPort != 0 }) {
		ca, _ = s.store.DatabaseCA(ctx)
	}
	// Links show only sites the actor sees.
	var linked []string
	for _, l := range links {
		for _, x := range l {
			linked = append(linked, x.Site)
		}
	}
	seen := map[string]bool{}
	if len(linked) > 0 {
		seen = s.visibleSiteNames(ctx, a)
	}
	for _, d := range list {
		v := Database{Name: d.Name, Engine: d.Engine, EngineLabel: databaseEngineLabel(d.Engine), Major: d.Major, Owner: d.OwnerName,
			State: d.State, Message: d.Message, Links: []DatabaseLink{}, Connection: databaseConnection(d.Name, d.Engine, "", d.PublicPort != 0),
			CanChange: a.canChangeDatabase(d), CanSetLimits: a.administers(), CreatedAt: d.CreatedAt}
		v.PublicOffered = v.CanChange && status != nil && status.PublicFirst != 0
		v.PublicUnknown = v.CanChange && status == nil
		if d.PublicPort != 0 {
			v.Connection.Outside = s.databaseOutside(ctx, d, "", &ca)
			if status != nil && (d.PublicPort < status.PublicFirst || d.PublicPort > status.PublicLast) {
				v.Connection.Outside.Problem = errPublicGone
			}
		}
		for _, l := range links[d.Name] {
			if seen[l.Site] {
				v.Links = append(v.Links, DatabaseLink{Site: l.Site, Vars: maps.Clone(l.Vars), CreatedAt: l.CreatedAt})
			}
		}
		if in, ok := instances[d.Name+"/"+d.Version]; ok && d.Image != "" {
			st := &DatabaseStatus{State: in.State, Ready: in.State == apps.StateRunning && in.Health == apps.HealthHealthy,
				Message: cleanDetail(in.Message), Restarts: in.Restarts, Since: in.Since}
			if st.Message == "" && !st.Ready && in.State == apps.StateRunning {
				st.Message = cleanDetail(in.HealthMessage)
			}
			if in.Usage != nil {
				st.MemoryBytes = in.Usage.MemoryBytes
			}
			v.Status = st
			v.MemoryBytes = in.Limits.MemoryBytes
		}
		if dd, ok := data[d.Name]; ok && dd.Key == d.ID {
			v.Data = &DatabaseData{UsedBytes: dd.UsedBytes, LimitBytes: dd.LimitBytes}
			if status != nil && a.administers() {
				v.Data.MaxLimitBytes = max(status.DataBytes-status.DataAssignedBytes+dd.LimitBytes, dd.LimitBytes)
			}
		}
		out = append(out, v)
	}
	return out
}

// cleanDatabaseInput checks what creates a database.
func cleanDatabaseInput(in DatabaseInput) (DatabaseInput, dbengine.Engine, error) {
	in.Name = strings.TrimSpace(in.Name)
	if err := store.ValidateName(in.Name); err != nil || !apps.ValidApp(in.Name) {
		return in, dbengine.Engine{}, errorf(Invalid, "a database's name uses lower-case letters, digits and -, like a site's")
	}
	if in.Engine == "" {
		in.Engine = "postgres"
	}
	e, ok := dbengine.Get(in.Engine)
	if !ok {
		return in, e, errorf(Invalid, "there is no database engine %q (%s)", plainText(in.Engine, 32), strings.Join(dbengine.Names(), ", "))
	}
	if in.Major == "" {
		in.Major = e.Versions[len(e.Versions)-1].Major
	}
	if _, ok := e.Image(in.Major); !ok {
		var majors []string
		for _, v := range e.Versions {
			majors = append(majors, v.Major)
		}
		return in, e, errorf(Invalid, "%s has no version %q (%s)", databaseEngineLabel(e.Name), plainText(in.Major, 16), strings.Join(majors, ", "))
	}
	if in.DataMB < 0 || in.MemoryMB < 0 {
		return in, e, errorf(Invalid, "sizes cannot be negative")
	}
	if in.DataMB != 0 && in.DataMB < apps.MinDataBytes>>20 {
		return in, e, errorf(Invalid, "a database may keep at least %d MB of data", apps.MinDataBytes>>20)
	}
	if in.MemoryMB != 0 && in.MemoryMB < 64 {
		return in, e, errorf(Invalid, "a database needs at least 64 MB of memory")
	}
	return in, e, nil
}

// CreateDatabase creates a database owned by the actor and starts making
// it: its image is fetched, it starts and initialises its files; the
// answer comes at once (state creating) with the password, which is never
// shown again.
func (s *Service) CreateDatabase(ctx context.Context, a Actor, in DatabaseInput) (Database, error) {
	if err := needAuth(a); err != nil {
		return Database{}, err
	}
	if err := needWrite(a); err != nil {
		return Database{}, err
	}
	if a.Sites != nil {
		return Database{}, errorf(Forbidden, "this access token is limited to certain sites and cannot create databases")
	}
	clean, e, err := cleanDatabaseInput(in)
	if err != nil {
		return Database{}, err
	}
	if clean.MemoryMB != 0 && !a.administers() {
		return Database{}, errorf(Forbidden, "only administrators choose the memory of a database")
	}
	if _, err := s.store.Site(ctx, clean.Name); err == nil {
		return Database{}, errorf(Conflict, "the name %q is already taken by a site", clean.Name)
	}
	if !s.appsOffered(ctx) {
		return Database{}, errorf(Unavailable, "this server cannot run databases right now")
	}
	if clean.DataMB != 0 {
		def, most := s.databaseDataBounds(ctx, a)
		if clean.DataMB > most {
			if !a.administers() && clean.DataMB > def {
				return Database{}, errorf(Forbidden, "only administrators give a database more than %d MB", def)
			}
			return Database{}, errorf(NoSpace, "the room for data has %d MB left", most)
		}
	}
	pw := generateDatabasePassword()
	sealed, err := s.sealDatabasePassword(pw)
	if err != nil {
		return Database{}, err
	}
	d, err := s.store.CreateDatabase(ctx, store.Database{Name: clean.Name, OwnerID: a.UserID, Engine: e.Name, Major: clean.Major,
		Version: "v" + clean.Major, Password: sealed, MemoryBytes: clean.MemoryMB << 20, DataBytes: clean.DataMB << 20})
	if err != nil {
		return Database{}, storeError(err)
	}
	s.record(ctx, a, "database.create", d.Name, databaseEngineLabel(e.Name)+" "+clean.Major)
	s.startCreating(d.Name)
	view := s.databaseViews(ctx, a, []store.Database{d})[0]
	view.Password = pw
	view.Connection = databaseConnection(d.Name, d.Engine, pw, false)
	return view, nil
}

// startCreating runs createDatabase in the background, once at a time per
// database.
func (s *Service) startCreating(name string) {
	if !s.dbWork.start(name) {
		return
	}
	go func() {
		defer s.dbWork.end(name)
		if err := s.createDatabase(context.Background(), name); err != nil {
			slog.Warn("creating a database failed", "database", name, "err", err)
		}
	}()
}

// createDatabase fetches the engine's image of a database (unless the app
// service holds it), runs it and waits until it accepts connections, then
// marks it ready (or failed, with the reason).
//
// Every change names the database's id: one deleted while it was created
// (and maybe made again with the same name) is left alone.
func (s *Service) createDatabase(ctx context.Context, name string) error {
	d, err := s.store.Database(ctx, name)
	if err != nil {
		return err
	}
	id := d.ID
	fail := func(msg string) error {
		st, m := store.DatabaseFailed, plainText(msg, 500)
		if _, err := s.store.UpdateDatabase(ctx, name, store.DatabaseChange{ID: id, State: &st, Message: &m}); err != nil && !errors.Is(err, store.ErrNotFound) {
			slog.Error("recording a database that could not be created", "database", name, "err", err)
		}
		return errors.New(msg)
	}
	r := s.appRunner()
	if r == nil {
		return fail("this server does not run apps")
	}
	e, _ := dbengine.Get(d.Engine)
	ref, ok := e.Image(d.Major)
	if !ok {
		return fail("the engine has no such version")
	}
	if d.Image == "" || !s.appImageKept(ctx, r, d.Name, d.Version) {
		img, err := s.fetchDatabaseImage(ctx, d, ref)
		if err != nil {
			return fail(errorMessage(err))
		}
		if d, err = s.store.UpdateDatabase(ctx, name, store.DatabaseChange{ID: id, Image: &img}); err != nil {
			return err
		}
	}
	pw, err := s.openDatabasePassword(d.Password)
	if err != nil {
		return fail(errorMessage(err))
	}
	unlock := s.appLock(d.Name)
	// DeleteDatabase removes what runs under this lock after the row is
	// gone: nothing is started for a database deleted meanwhile.
	if cur, err := s.store.Database(ctx, name); err != nil || cur.ID != id {
		unlock()
		return errors.New("the database was deleted while it was created")
	}
	_, err = s.runDatabase(ctx, r, d, pw)
	unlock()
	if err != nil {
		return fail(errorMessage(err))
	}
	if d.DataBytes > 0 {
		if dr := s.appDataRunner(); dr != nil {
			if _, err := dr.SetDataLimit(ctx, d.Name, d.DataBytes); err != nil {
				slog.Warn("setting the data limit of a new database", "database", d.Name, "err", err)
			}
		}
	}
	st, none := store.DatabaseReady, ""
	if _, err := s.store.UpdateDatabase(ctx, name, store.DatabaseChange{ID: id, State: &st, Message: &none}); err != nil {
		return err
	}
	slog.Info("database created", "database", name)
	return nil
}

// appImageKept tells whether the app service keeps an image for
// app/version.
func (s *Service) appImageKept(ctx context.Context, r AppRunner, app, version string) bool {
	imgs, err := r.Images(ctx)
	if err != nil {
		return false
	}
	for _, img := range imgs {
		if slices.Contains(img.Kept, app+"/"+version) {
			return true
		}
	}
	return false
}

// fetchDatabaseImage has the build service fetch the engine's pinned image
// (a build of a ready-made image, #238) and hands it to the app service,
// which keeps it for the database's version. It returns the image's ID.
func (s *Service) fetchDatabaseImage(ctx context.Context, d store.Database, ref string) (string, error) {
	if s.builds == nil {
		return "", errorf(Unavailable, "builds are not set up on this server, so the database's program cannot be fetched")
	}
	src, sink, err := s.appImageServices()
	if err != nil {
		return "", err
	}
	spec := build.Spec{ID: s.build.newID(), Site: d.Name, Image: build.Images[0].Name, Kind: build.KindImage, From: ref}
	if err := spec.Validate(); err != nil {
		return "", errorf(Internal, "%v", err)
	}
	ctx, cancel := context.WithTimeout(ctx, databaseBuildWait)
	defer cancel()
	if _, err := s.builds.Create(ctx, spec); err != nil {
		return "", serviceError(err)
	}
	defer func() {
		rctx, rcancel := context.WithTimeout(context.Background(), buildCleanupTime)
		defer rcancel()
		if err := s.builds.Remove(rctx, spec.ID); err != nil {
			slog.Warn("removing the build of a database's program", "database", d.Name, "err", err)
		}
	}()
	if _, err := s.builds.Start(ctx, spec.ID); err != nil {
		return "", serviceError(err)
	}
	var b build.Build
	for {
		b, err = s.builds.Get(ctx, spec.ID)
		if err != nil {
			return "", serviceError(err)
		}
		if build.Finished(b.State) {
			break
		}
		select {
		case <-ctx.Done():
			return "", errorf(Unavailable, "fetching the database's program did not end in time")
		case <-time.After(s.build.poll):
		}
	}
	if b.State != build.StateSucceeded {
		msg := cleanDetail(b.Message)
		if msg == "" {
			msg = "reason: " + b.Reason
		}
		return "", errorf(Unavailable, "fetching the database's program failed: %s", msg)
	}
	img, err := appimage.HandOver(ctx, src, sink, spec.ID, d.Name, d.Version)
	if err != nil {
		slog.Warn("handing the image of a database over", "database", d.Name, "err", err)
		return "", errorf(Unavailable, "the database's program could not be handed to the service that runs apps")
	}
	return img.ID, nil
}

// runDatabase runs the database with pw and waits until it accepts
// connections, gives up, or databaseStartWait passed. The caller holds
// the database's lock.
func (s *Service) runDatabase(ctx context.Context, r AppRunner, d store.Database, pw string) (apps.Instance, error) {
	ctx, cancel := context.WithTimeout(ctx, databaseStartWait+time.Minute)
	defer cancel()
	pub, err := s.databasePublic(d)
	if err != nil {
		return apps.Instance{}, err
	}
	in, err := r.Run(ctx, d.Name, d.Version, databaseSpec(d, pw, pub))
	if err != nil {
		return apps.Instance{}, appError(err)
	}
	deadline := time.Now().Add(databaseStartWait)
	for {
		switch {
		case in.State == apps.StateRunning && in.Health == apps.HealthHealthy:
			return in, nil
		case in.State == apps.StateCrashLoop || in.State == apps.StateFailed:
			return in, errorf(Conflict, "the database could not start: %s", orDefault(cleanDetail(in.Message), "it ended"))
		case !time.Now().Before(deadline):
			return in, errorf(Conflict, "the database did not accept connections within %d minutes", int(databaseStartWait/time.Minute))
		}
		select {
		case <-ctx.Done():
			return in, errorf(Unavailable, "the service that runs apps did not answer in time")
		case <-time.After(appPoll):
		}
		next, err := r.Get(ctx, d.Name, d.Version)
		if err != nil {
			return in, appError(err)
		}
		in = next
	}
}

// reconcileDatabases runs the databases the app service lost (after a
// restart of the server), like the live versions of app sites, and goes
// on with creations a restart of the panel interrupted. byApp is what the
// app service runs. An exposed database runs exposed while the server
// offers its port, without it while it does not (Database shows why), and
// exposed again once it does.
func (s *Service) reconcileDatabases(ctx context.Context, r AppRunner, dbs []store.Database, byApp map[string]map[string]apps.Instance) {
	rng := publicRangeOf(ctx, r, dbs)
	for _, d := range dbs {
		switch {
		case d.State == store.DatabaseCreating:
			if !s.dbWork.busy(d.Name) {
				s.startCreating(d.Name)
			}
		case d.State == store.DatabaseReady && d.Image != "":
			in, ok := byApp[d.Name][d.Version]
			if ok && (!rng.known || in.PublicPort == wantPublicPort(d, rng)) {
				s.warnOnce(d.Name, "", "")
				if in.PublicPort != 0 || !rng.known {
					s.renewDatabaseCert(ctx, r, d)
				}
				continue
			}
			s.runDatabaseAgain(ctx, r, d, rng)
		}
		// Versions of the database other than its own go (there are none
		// unless something went wrong).
		for ver := range byApp[d.Name] {
			if ver != d.Version {
				if err := r.Remove(ctx, d.Name, ver); err != nil {
					slog.Warn("removing a stray version of a database", "database", d.Name, "version", ver, "err", err)
				}
			}
		}
	}
}

// wantPublicPort is the public port d should run with: its own while the
// server offers it, else none.
func wantPublicPort(d store.Database, rng publicRange) int {
	if d.PublicPort != 0 && rng.offers(d.PublicPort) {
		return d.PublicPort
	}
	return 0
}

// runDatabaseAgain runs a database the app service lost, or one whose
// exposure differs from what the server offers now. It reads the database
// again under its lock, so a change made meanwhile is not undone.
func (s *Service) runDatabaseAgain(ctx context.Context, r AppRunner, d store.Database, rng publicRange) {
	unlock := s.appLock(d.Name)
	defer unlock()
	d, err := s.sameDatabase(ctx, d)
	if err != nil || d.State != store.DatabaseReady || d.Image == "" || s.siteJobs.running(databaseRestoreJob(d.Name)) {
		return
	}
	pw, err := s.openDatabasePassword(d.Password)
	if err != nil {
		s.warnOnce(d.Name, "unreadable password", "a database cannot run again until its password is reset", "database", d.Name)
		return
	}
	if wantPublicPort(d, rng) != 0 {
		// Exposed: with a current certificate (a new one when its own
		// cannot be read or is due), stored once it runs.
		t, fresh, err := s.databaseCertFor(ctx, d, time.Now(), caCreate)
		if err != nil {
			s.warnOnce(d.Name, "certificate", "an exposed database cannot run again without a certificate", "database", d.Name, "err", err)
			return
		}
		if fresh {
			err = s.runExposedWith(ctx, r, d, t)
		} else {
			var pub *apps.Public
			if pub, err = databasePublicWith(d, t); err == nil {
				_, err = r.Run(ctx, d.Name, d.Version, databaseSpec(d, pw, pub))
			}
		}
		s.ranAgain(ctx, d, err)
		return
	}
	if d.PublicPort != 0 {
		s.warnOnce(d.Name+"#public", "gone", "an exposed database runs without being reachable from outside: the server no longer offers its port", "database", d.Name, "port", d.PublicPort)
	} else {
		s.warnOnce(d.Name+"#public", "", "")
	}
	_, err = r.Run(ctx, d.Name, d.Version, databaseSpec(d, pw, nil))
	s.ranAgain(ctx, d, err)
}

// ranAgain handles the answer to running d again. The caller holds its
// lock.
func (s *Service) ranAgain(ctx context.Context, d store.Database, err error) {
	switch {
	case apps.IsNotFound(err):
		// The service holds no image for it (its state was lost, or
		// the server was restored onto another machine): it is
		// created again from the engine's image, with the same id,
		// so its data and backups stay its own.
		st := store.DatabaseCreating
		if _, uerr := s.store.UpdateDatabase(ctx, d.Name, store.DatabaseChange{ID: d.ID, State: &st}); uerr != nil {
			slog.Warn("marking a database to be created again", "database", d.Name, "err", uerr)
		} else {
			slog.Info("the program of a database is fetched again", "database", d.Name)
			s.warnOnce(d.Name, "", "")
			s.startCreating(d.Name)
		}
	case err != nil:
		s.warnOnce(d.Name, "run", "running a database again", "database", d.Name, "err", err)
	default:
		s.warnOnce(d.Name, "", "")
		slog.Info("running a database again", "database", d.Name)
	}
}

// ---- links ----

// appLink is a link as an app runs with it: the variables it sets.
type appLink struct {
	Database string
	// Vars are the variables with their values; Secret those whose value
	// holds the password.
	Vars   map[string]string
	Secret map[string]bool
}

// appLinkOf makes the variables of a link from the database's password.
func appLinkOf(db, engine, pw string, exposed bool, vars map[string]string) appLink {
	c := databaseConnection(db, engine, pw, exposed)
	l := appLink{Database: db, Vars: map[string]string{}, Secret: map[string]bool{}}
	for name, f := range vars {
		l.Vars[name] = c.field(f)
		l.Secret[name] = secretDatabaseField(f)
	}
	return l
}

// appLinksOf unseals the links of a site (store.AppEnv.Links). Links to
// databases that were not created are left out: the app service would
// refuse to mount a database it does not run.
func (s *Service) appLinksOf(links []store.AppLink) ([]appLink, error) {
	var out []appLink
	for _, l := range links {
		if !l.Runs {
			continue
		}
		pw, err := s.openDatabasePassword(l.Password)
		if err != nil {
			return nil, err
		}
		out = append(out, appLinkOf(l.Database, l.Engine, pw, l.Exposed, l.Vars))
	}
	return out, nil
}

// cleanLinkVars checks the variables of a link: names of app variables,
// values connection fields. Empty means DATABASE_URL = url.
func cleanLinkVars(vars map[string]string) (map[string]string, error) {
	if len(vars) == 0 {
		return map[string]string{DefaultDatabaseVariable: DatabaseFieldURL}, nil
	}
	if len(vars) > MaxDatabaseLinkVariables {
		return nil, errorf(Invalid, "a link sets at most %d variables", MaxDatabaseLinkVariables)
	}
	out := map[string]string{}
	for name, f := range vars {
		if err := appVariableName(name); err != nil {
			return nil, err
		}
		f = strings.TrimSpace(f)
		if !slices.Contains(DatabaseFields, f) {
			return nil, errorf(Invalid, "%s: the value must be one of %s", name, strings.Join(DatabaseFields, ", "))
		}
		out[name] = f
	}
	return out, nil
}

// linkedSite is the app site for a link change by the actor.
func (s *Service) linkedSite(ctx context.Context, a Actor, name string) (store.Site, store.SiteApp, error) {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return store.Site{}, store.SiteApp{}, err
	}
	if !a.canChangeSite(site) {
		return store.Site{}, store.SiteApp{}, errorf(Forbidden, "this access token cannot change this site")
	}
	if site.Kind != store.SiteKindApp {
		return store.Site{}, store.SiteApp{}, errorf(Invalid, "only sites that run as an app can be linked to a database")
	}
	set, err := s.store.SiteApp(ctx, site.Name)
	if err != nil {
		return store.Site{}, store.SiteApp{}, storeError(err)
	}
	return site, set, nil
}

// LinkDatabase links a database to an app site: its live version starts
// again, without downtime, with the database's socket folder and the
// link's variables (vars maps variable names to DatabaseFields; empty is
// DATABASE_URL = url). While linked, the site cannot set variables of
// those names itself. Who may change both may link them.
func (s *Service) LinkDatabase(ctx context.Context, a Actor, db, site string, vars map[string]string) (Database, error) {
	d, err := s.changeableDatabase(ctx, a, db)
	if err != nil {
		return Database{}, err
	}
	st, set, err := s.linkedSite(ctx, a, site)
	if err != nil {
		return Database{}, err
	}
	clean, err := cleanLinkVars(vars)
	if err != nil {
		return Database{}, err
	}
	// Under the database's lock, read again: a new password set meanwhile
	// is the one the link gives the app.
	unlock := s.appLock(d.Name)
	defer unlock()
	if d, err = s.sameDatabase(ctx, d); err != nil {
		return Database{}, err
	}
	if d.State != store.DatabaseReady || d.Image == "" {
		return Database{}, errorf(Conflict, "the database is not ready yet; link it once it was created")
	}
	pw, err := s.openDatabasePassword(d.Password)
	if err != nil {
		return Database{}, err
	}
	link := appLinkOf(d.Name, d.Engine, pw, d.PublicPort != 0, clean)
	change := []store.DatabaseLinkChange{{Database: d.Name, Vars: clean}}
	undo := []store.DatabaseLinkChange{{Database: d.Name}}
	names := slices.Sorted(maps.Keys(clean))
	detail := d.Name + ": " + strings.Join(names, " ")
	err = s.applyAppSettings(ctx, a, st.Name, set, appChange{links: change, undoLinks: undo, action: "site.database-link", detail: detail},
		func(have appEnv) (appEnv, error) {
			if len(have.Links) >= apps.MaxUses {
				return appEnv{}, errorf(Conflict, "an app can be linked to at most %d databases", apps.MaxUses)
			}
			for _, l := range have.Links {
				if l.Database == d.Name {
					return appEnv{}, errorf(Conflict, "the site is linked to this database already; unlink it first to change the variables")
				}
				for _, n := range names {
					if _, ok := l.Vars[n]; ok {
						return appEnv{}, errorf(Conflict, "%s is set by the link to the database %s already; switch the app over to this database instead", n, l.Database)
					}
				}
			}
			for _, v := range have.Vars {
				if _, ok := clean[v.Name]; ok {
					return appEnv{}, errorf(Conflict, "the site has a variable %s of its own; remove it or choose another name", v.Name)
				}
			}
			next := have
			next.Links = append(slices.Clone(have.Links), link)
			return next, nil
		})
	if err != nil {
		return Database{}, err
	}
	s.record(ctx, a, "database.link", d.Name, st.Name)
	return s.Database(ctx, a, d.Name)
}

// UnlinkInput confirms what unlinking may do.
type UnlinkInput struct {
	// StopApp lets the link go even when the app does not start without
	// the database: its live version is then stopped (Database.Problems
	// says so). Without it such an app keeps its link and keeps running.
	StopApp bool `json:"stop_app"`
}

// UnlinkDatabase removes the link of a database to an app site: its live
// version starts again without the database (without downtime). When it
// does not start without it, the link stays (Error.Code
// DatabaseCodeAppNeedsIt) unless in.StopApp confirms that the app is
// stopped instead.
func (s *Service) UnlinkDatabase(ctx context.Context, a Actor, db, site string, in UnlinkInput) (Database, error) {
	d, err := s.changeableDatabase(ctx, a, db)
	if err != nil {
		return Database{}, err
	}
	stopped, err := s.unlinkDatabase(ctx, a, d, site, unlinkHow{stop: in.StopApp})
	if err != nil {
		return Database{}, err
	}
	v, err := s.Database(ctx, a, d.Name)
	if stopped != "" {
		v.Problems = append(v.Problems, stoppedAppText(site, stopped))
	}
	return v, err
}

// startFailure is why an app did not start, from the error of
// applyAppSettings (without what it says about the app's settings).
func startFailure(msg string) string {
	msg = strings.TrimPrefix(msg, "the app with the new settings could not start: ")
	msg = strings.TrimPrefix(msg, "the app with the new settings ")
	if i := strings.Index(msg, "; "); i > 0 {
		msg = msg[:i]
	}
	return msg
}

// stoppedAppText says that an app was stopped because it did not start
// without its database.
func stoppedAppText(site, why string) string {
	return "The app " + site + " did not start without the database and was stopped (" + startFailure(why) + "); give it another database or change its settings, then start it again"
}

// unlinkHow says how unlinkDatabase goes about an app.
type unlinkHow struct {
	// stop: an app that does not start without the database is stopped.
	stop bool
	// probe only finds out whether the app starts without the database
	// (appChange.probe): the link stays.
	probe bool
}

// unlinkDatabase removes the link of d to site. With how.stop, an app
// that does not start without the database is stopped; stopped then says
// why it did not start ("" when it did).
func (s *Service) unlinkDatabase(ctx context.Context, a Actor, d store.Database, site string, how unlinkHow) (stopped string, err error) {
	st, set, err := s.linkedSite(ctx, a, site)
	if err != nil {
		return "", err
	}
	links, err := s.store.SiteDatabaseLinks(ctx, st.Name)
	if err != nil {
		return "", storeError(err)
	}
	i := slices.IndexFunc(links[st.Name], func(l store.DatabaseLink) bool { return l.DatabaseID == d.ID })
	if i < 0 {
		return "", errorf(NotFound, "the site is not linked to this database")
	}
	old := links[st.Name][i].Vars
	c := appChange{
		links:     []store.DatabaseLinkChange{{Database: d.Name}},
		undoLinks: []store.DatabaseLinkChange{{Database: d.Name, Vars: old}},
		action:    "site.database-unlink", detail: d.Name,
	}
	if how.stop && !how.probe {
		c.stopped = &stopped
	}
	c.probe = how.probe
	err = s.applyAppSettings(ctx, a, st.Name, set, c, func(have appEnv) (appEnv, error) {
		next := have
		next.Links = slices.DeleteFunc(slices.Clone(have.Links), func(l appLink) bool { return l.Database == d.Name })
		return next, nil
	})
	if err != nil {
		var pe *Error
		// Only an app that did not start (Conflict) needs the database; a
		// web server that could not be switched (Unavailable) says nothing
		// about that.
		if errors.As(err, &pe) && pe.Code == CodeAppUnhealthy && pe.Kind == Conflict && c.stopped == nil {
			return "", &Error{Kind: Conflict, Code: DatabaseCodeAppNeedsIt, Err: err,
				Msg: fmt.Sprintf("the app %s did not start without the database (%s), so it stays linked. Confirm that the app is stopped to unlink it anyway", st.Name, startFailure(pe.Msg))}
		}
		return "", err
	}
	if how.probe {
		return "", nil
	}
	s.record(ctx, a, "database.unlink", d.Name, st.Name)
	if stopped != "" {
		s.appRouteChanged(ctx)
	}
	return stopped, nil
}

// SwitchDatabase moves the link of an app site from one database to
// another of the same engine in one restart (without downtime): the app
// gets the new database's socket folder and connection in the variables
// the old link set (vars, when not empty, chooses others). The old
// database is kept with its data. Who may change the site and both
// databases may switch.
func (s *Service) SwitchDatabase(ctx context.Context, a Actor, to, site, from string, vars map[string]string) (Database, error) {
	d, err := s.changeableDatabase(ctx, a, to)
	if err != nil {
		return Database{}, err
	}
	old, err := s.changeableDatabase(ctx, a, from)
	if err != nil {
		return Database{}, err
	}
	if old.ID == d.ID {
		return Database{}, errorf(Invalid, "the app is linked to this database already")
	}
	if old.Engine != d.Engine {
		return Database{}, errorf(Invalid, "the app uses a %s database; it can only be switched to another %s database", databaseEngineLabel(old.Engine), databaseEngineLabel(old.Engine))
	}
	st, set, err := s.linkedSite(ctx, a, site)
	if err != nil {
		return Database{}, err
	}
	links, err := s.store.SiteDatabaseLinks(ctx, st.Name)
	if err != nil {
		return Database{}, storeError(err)
	}
	i := slices.IndexFunc(links[st.Name], func(l store.DatabaseLink) bool { return l.DatabaseID == old.ID })
	if i < 0 {
		return Database{}, errorf(NotFound, "the site is not linked to the database %s", old.Name)
	}
	oldVars := links[st.Name][i].Vars
	clean := maps.Clone(oldVars)
	if len(vars) > 0 {
		if clean, err = cleanLinkVars(vars); err != nil {
			return Database{}, err
		}
	}
	unlock := s.appLock(d.Name)
	defer unlock()
	if d, err = s.sameDatabase(ctx, d); err != nil {
		return Database{}, err
	}
	if d.State != store.DatabaseReady || d.Image == "" {
		return Database{}, errorf(Conflict, "the database is not ready yet; switch to it once it was created")
	}
	pw, err := s.openDatabasePassword(d.Password)
	if err != nil {
		return Database{}, err
	}
	link := appLinkOf(d.Name, d.Engine, pw, d.PublicPort != 0, clean)
	names := slices.Sorted(maps.Keys(clean))
	c := appChange{
		links:     []store.DatabaseLinkChange{{Database: old.Name}, {Database: d.Name, Vars: clean}},
		undoLinks: []store.DatabaseLinkChange{{Database: d.Name}, {Database: old.Name, Vars: oldVars}},
		action:    "site.database-switch", detail: old.Name + " → " + d.Name + ": " + strings.Join(names, " "),
	}
	err = s.applyAppSettings(ctx, a, st.Name, set, c, func(have appEnv) (appEnv, error) {
		var kept []appLink
		for _, l := range have.Links {
			switch {
			case l.Database == d.Name:
				return appEnv{}, errorf(Conflict, "the site is linked to %s already", d.Name)
			case l.Database == old.Name:
				continue
			}
			for _, n := range names {
				if _, ok := l.Vars[n]; ok {
					return appEnv{}, errorf(Conflict, "%s is set by the link to the database %s already", n, l.Database)
				}
			}
			kept = append(kept, l)
		}
		for _, v := range have.Vars {
			if _, ok := clean[v.Name]; ok {
				return appEnv{}, errorf(Conflict, "the site has a variable %s of its own; remove it or choose another name", v.Name)
			}
		}
		next := have
		next.Links = append(kept, link)
		return next, nil
	})
	if err != nil {
		return Database{}, err
	}
	s.record(ctx, a, "database.unlink", old.Name, st.Name)
	s.record(ctx, a, "database.link", d.Name, st.Name)
	return s.Database(ctx, a, d.Name)
}

// DatabaseConnection is how apps on this server reach a database, without
// the password (it is in the link's variables, and shown on creation and
// reset only).
func (s *Service) DatabaseConnection(ctx context.Context, a Actor, name string) (DatabaseConnection, error) {
	d, err := s.visibleDatabase(ctx, a, name)
	if err != nil {
		return DatabaseConnection{}, err
	}
	c := databaseConnection(d.Name, d.Engine, "", d.PublicPort != 0)
	c.Outside = s.databaseOutside(ctx, d, "", nil)
	return c, nil
}

// ---- password ----

// ResetDatabasePassword gives the database a new password: it is changed
// inside the database, the database runs with it, and the linked apps
// start again with the new variables (without downtime). The answer shows
// the new password once; apps that could not be restarted are named in
// Problems (they keep the old password until they are, which no longer
// works).
func (s *Service) ResetDatabasePassword(ctx context.Context, a Actor, name string) (Database, error) {
	d, err := s.changeableDatabase(ctx, a, name)
	if err != nil {
		return Database{}, err
	}
	if d.State != store.DatabaseReady || d.Image == "" {
		return Database{}, errorf(Conflict, "the database is not ready yet")
	}
	r, dr := s.appRunner(), s.databaseRunner()
	if r == nil || dr == nil {
		return Database{}, errorf(Unavailable, "databases are not available on this server")
	}
	ctx = context.WithoutCancel(ctx)
	pw := generateDatabasePassword()
	sealed, err := s.sealDatabasePassword(pw)
	if err != nil {
		return Database{}, err
	}
	unlock := s.appLock(d.Name)
	if s.siteJobs.running(databaseRestoreJob(d.Name)) {
		unlock()
		return Database{}, errorf(Conflict, "the database is being restored from a backup; reset the password when that is done")
	}
	if d, err = s.sameDatabase(ctx, d); err != nil {
		unlock()
		return Database{}, err
	}
	if d.State != store.DatabaseReady || d.Image == "" {
		unlock()
		return Database{}, errorf(Conflict, "the database is not ready yet")
	}
	// Stored first, then changed inside. The other way round, a failed
	// store could not be undone: putting the old password back inside
	// needs a login, and the database's own variables still name the old
	// password while it already has the new one. Undoing a store change is
	// a write to the panel's own database.
	nd, err := s.store.UpdateDatabase(ctx, d.Name, store.DatabaseChange{ID: d.ID, Password: sealed})
	if err != nil {
		unlock()
		return Database{}, storeError(err)
	}
	if err := dr.SetDatabasePassword(ctx, d.Name, pw); err != nil {
		_, uerr := s.store.UpdateDatabase(ctx, d.Name, store.DatabaseChange{ID: d.ID, Password: d.Password})
		unlock()
		if uerr != nil {
			slog.Error("putting back the stored password of a database", "database", d.Name, "err", uerr)
			return Database{}, errorf(Internal, "the password could not be changed, and the panel could not take the change back; reset the password again")
		}
		return Database{}, errorf(KindOf(appError(err)), "the password could not be changed, so nothing was changed: %s", errorMessage(appError(err)))
	}
	s.record(ctx, a, "database.password-reset", d.Name, "")
	var problems []string
	if _, err := s.runDatabase(ctx, r, nd, pw); err != nil {
		problems = append(problems, "the database did not start again with the new password yet: "+errorMessage(err))
	}
	unlock()
	dl, err := s.store.DatabaseLinksOf(ctx, d.Name)
	if err != nil {
		problems = append(problems, "the linked apps could not be read; restart them")
	}
	for _, l := range dl[d.Name] {
		set, err := s.store.SiteApp(ctx, l.Site)
		if err != nil {
			problems = append(problems, l.Site+": "+errorMessage(storeError(err)))
			continue
		}
		if err := s.applyAppSettings(ctx, System, l.Site, set, appChange{force: true, action: "site.database-password", detail: d.Name},
			func(have appEnv) (appEnv, error) { return have, nil }); err != nil {
			problems = append(problems, l.Site+" did not start with the new password: "+apps.MaskSecrets(errorMessage(err), []string{pw}))
		}
	}
	view, err := s.Database(ctx, a, d.Name)
	if err != nil {
		return Database{}, err
	}
	view.Password = pw
	shown := view.Connection.Outside
	view.Connection = databaseConnection(d.Name, d.Engine, pw, nd.PublicPort != 0)
	view.Connection.Outside = s.databaseOutside(ctx, nd, pw, nil)
	if shown != nil && view.Connection.Outside != nil {
		view.Connection.Outside.Problem = shown.Problem
	}
	view.Problems = problems
	return view, nil
}

// ---- limits ----

// DatabaseLimitsInput changes the limits of a database; nil keeps one.
type DatabaseLimitsInput struct {
	MemoryMB *int64 `json:"memory_mb"`
	DataMB   *int64 `json:"data_mb"`
}

// SetDatabaseLimits changes how much memory and data a database may use.
// Administrators only. A new memory limit restarts the database (a few
// seconds without it).
func (s *Service) SetDatabaseLimits(ctx context.Context, a Actor, name string, in DatabaseLimitsInput) (Database, error) {
	d, err := s.changeableDatabase(ctx, a, name)
	if err != nil {
		return Database{}, err
	}
	if !a.administers() {
		return Database{}, errorf(Forbidden, "only administrators change the limits of a database")
	}
	if in.DataMB != nil {
		if *in.DataMB < apps.MinDataBytes>>20 {
			return Database{}, errorf(Invalid, "a database may keep at least %d MB of data", apps.MinDataBytes>>20)
		}
		dr := s.appDataRunner()
		if dr == nil {
			return Database{}, errorf(Unavailable, "databases are not available on this server")
		}
		if _, err := dr.SetDataLimit(ctx, d.Name, *in.DataMB<<20); err != nil {
			return Database{}, dataError(err)
		}
		s.record(ctx, a, "database.data-limit", d.Name, fmt.Sprintf("%d MB", *in.DataMB))
	}
	if in.MemoryMB != nil {
		if *in.MemoryMB != 0 && *in.MemoryMB < 64 {
			return Database{}, errorf(Invalid, "a database needs at least 64 MB of memory")
		}
		mem := *in.MemoryMB << 20
		nd, err := s.store.UpdateDatabase(ctx, d.Name, store.DatabaseChange{MemoryBytes: &mem})
		if err != nil {
			return Database{}, storeError(err)
		}
		s.record(ctx, a, "database.memory-limit", d.Name, fmt.Sprintf("%d MB", *in.MemoryMB))
		if r := s.appRunner(); r != nil && nd.State == store.DatabaseReady && nd.Image != "" {
			pw, err := s.openDatabasePassword(nd.Password)
			if err != nil {
				return Database{}, err
			}
			unlock := s.appLock(nd.Name)
			_, err = s.runDatabase(context.WithoutCancel(ctx), r, nd, pw)
			unlock()
			if err != nil {
				return Database{}, err
			}
		}
	}
	return s.Database(ctx, a, d.Name)
}

// ---- delete ----

// visibleSiteNames are the names of the sites the actor sees.
func (s *Service) visibleSiteNames(ctx context.Context, a Actor) map[string]bool {
	seen := map[string]bool{}
	sites, err := s.store.Sites(ctx)
	if err != nil {
		return seen
	}
	for _, st := range sites {
		if a.canSee(st) {
			seen[st.Name] = true
		}
	}
	return seen
}

// linkedAppsText names linked apps: those the person sees by name, the
// others only as a number ("shop, blog and 2 other apps are").
func linkedAppsText(names []string, others int) string {
	verb := " are"
	if len(names)+others == 1 {
		verb = " is"
	}
	return appsList(names, others) + verb
}

// appsList names apps: those the person sees by name, the others only as
// a number ("shop, blog and 2 other apps").
func appsList(names []string, others int) string {
	parts := slices.Clone(names)
	switch {
	case others == 1 && len(names) == 0:
		parts = append(parts, "1 app")
	case others == 1:
		parts = append(parts, "1 other app")
	case others > 1 && len(names) == 0:
		parts = append(parts, fmt.Sprintf("%d apps", others))
	case others > 1:
		parts = append(parts, fmt.Sprintf("%d other apps", others))
	}
	if len(parts) <= 1 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// DeleteDatabaseInput confirms deleting a database.
type DeleteDatabaseInput struct {
	// DeleteData confirms that its data goes; without it nothing happens.
	DeleteData bool `json:"delete_data"`
	// Unlink confirms that its links go first (the linked apps start again
	// without it); without it a database with links is not deleted.
	Unlink bool `json:"unlink"`
	// StopApps confirms that linked apps which do not start without it are
	// stopped (UnlinkInput.StopApp); without it the database is not
	// deleted when one of them needs it.
	StopApps bool `json:"stop_apps"`
	// byInstall: an install of a template removes a database it created
	// (no one else may while it runs, installHolds).
	byInstall bool
}

// DeleteDatabase deletes a database with its data, after unlinking the
// apps linked to it (when the input confirms that).
func (s *Service) DeleteDatabase(ctx context.Context, a Actor, name string, in DeleteDatabaseInput) error {
	d, err := s.changeableDatabase(ctx, a, name)
	if err != nil {
		return err
	}
	if a.Sites != nil {
		return errorf(Forbidden, "this access token is limited to certain sites and cannot delete databases")
	}
	if !in.DeleteData {
		return errorf(Invalid, "deleting a database deletes its data; confirm that the data may be deleted")
	}
	if !in.byInstall {
		if err := s.installHolds(ctx, d.Name); err != nil {
			return err
		}
	}
	if s.siteJobs.running(databaseRestoreJob(d.Name)) {
		return errorf(Conflict, "the database is being restored from a backup; delete it when that is done")
	}
	ctx = context.WithoutCancel(ctx)
	links, err := s.store.DatabaseLinksOf(ctx, d.Name)
	if err != nil {
		return storeError(err)
	}
	if n := len(links[d.Name]); n > 0 {
		// Only sites the person sees are named.
		seen := s.visibleSiteNames(ctx, a)
		if !in.Unlink {
			var names []string
			for _, l := range links[d.Name] {
				if seen[l.Site] {
					names = append(names, l.Site)
				}
			}
			return &Error{Kind: Conflict, Code: DatabaseCodeLinked, Msg: linkedAppsText(names, n-len(names)) + " linked to this database; confirm that they are unlinked first"}
		}
		// Which apps need it is found out before any link goes: a refusal
		// leaves every app as it was.
		if !in.StopApps {
			if err := s.appsNeedingDatabase(ctx, d, links[d.Name], seen); err != nil {
				return err
			}
		}
		var done []string
		for _, l := range links[d.Name] {
			// The system unlinks: the person may not see every linked
			// site, but deleting the database takes its links along.
			if _, err := s.unlinkDatabase(ctx, System, d, l.Site, unlinkHow{stop: in.StopApps}); err != nil {
				what := "another app"
				if seen[l.Site] {
					what = l.Site
				}
				msg := fmt.Sprintf("unlinking %s: %s; the database was not deleted", what, errorMessage(err))
				if pe := (*Error)(nil); errors.As(err, &pe) && pe.Code == DatabaseCodeAppNeedsIt {
					// Its app changed since the check above.
					msg = appsNeedText([]appNeed{{site: l.Site, why: pe}}, seen, "so the database was not deleted")
				}
				if len(done) > 0 {
					msg += " (already unlinked: " + appsList(visibleOnly(done, seen)) + ")"
				}
				return &Error{Kind: KindOf(err), Code: CodeOf(err), Msg: msg, Err: err}
			}
			done = append(done, l.Site)
		}
	}
	// A creation still running ends once the row is gone; what it may
	// still start is removed by the reconcile loop (an app that is
	// neither a site nor a database).
	if err := s.store.DeleteDatabase(ctx, d.Name); err != nil {
		return storeError(err)
	}
	s.record(ctx, a, "database.delete", d.Name, "")
	s.removeAppOf(ctx, d.Name)
	s.removeAppDataOf(ctx, d.Name)
	return nil
}

// appNeed is a linked app that did not start without a database: why is
// the refusal of unlinkDatabase (DatabaseCodeAppNeedsIt).
type appNeed struct {
	site string
	why  *Error
}

// appsNeedingDatabase finds out, without unlinking any, whether every app
// in links starts without d, and refuses (DatabaseCodeAppNeedsIt) naming
// those that do not: by name and with why for the sites the person sees
// (seen), only counted for the others.
func (s *Service) appsNeedingDatabase(ctx context.Context, d store.Database, links []store.DatabaseLink, seen map[string]bool) error {
	var need []appNeed
	for _, l := range links {
		_, err := s.unlinkDatabase(ctx, System, d, l.Site, unlinkHow{probe: true})
		if err == nil {
			continue
		}
		if pe := (*Error)(nil); errors.As(err, &pe) && pe.Code == DatabaseCodeAppNeedsIt {
			need = append(need, appNeed{site: l.Site, why: pe})
			continue
		}
		what := "another app"
		if seen[l.Site] {
			what = l.Site
		}
		return &Error{Kind: KindOf(err), Msg: fmt.Sprintf("checking %s: %s; nothing was unlinked and the database was not deleted", what, errorMessage(err)), Err: err}
	}
	if len(need) == 0 {
		return nil
	}
	return &Error{Kind: Conflict, Code: DatabaseCodeAppNeedsIt, Err: need[0].why, Msg: appsNeedText(need, seen, "so nothing was unlinked and the database was not deleted")}
}

// appsNeedText says that apps did not start without the database, and
// then so what.
func appsNeedText(need []appNeed, seen map[string]bool, so string) string {
	var names []string
	others := 0
	for _, n := range need {
		if !seen[n.site] {
			others++ // what another's app printed is not shown
			continue
		}
		why := n.why.Msg
		var cause *Error
		if errors.As(n.why.Err, &cause) {
			why = cause.Msg
		}
		names = append(names, n.site+" ("+startFailure(why)+")")
	}
	what := appsList(names, others)
	switch {
	case len(names) == 1 && others == 0:
		what = "the app " + what
	case len(names) > 1 && others == 0:
		what = "the apps " + what
	case len(names) == 0 && others == 1:
		what = "another app"
	}
	it := "the app is"
	if len(names)+others > 1 {
		it = "the apps are"
	}
	return fmt.Sprintf("%s did not start without the database, %s. Confirm that %s stopped to delete it anyway", what, so, it)
}

// visibleOnly lists the sites the person sees by name and counts the
// others (for appsList).
func visibleOnly(sites []string, seen map[string]bool) ([]string, int) {
	var names []string
	others := 0
	for _, site := range sites {
		if seen[site] {
			names = append(names, site)
		} else {
			others++
		}
	}
	return names, others
}

// ---- databases of a site ----

// SiteDatabase is a database linked to a site, as the site's delete
// dialog shows it.
type SiteDatabase struct {
	Name        string `json:"name"`
	EngineLabel string `json:"engine_label"`
	// Only: no other site is linked to it (also none the actor cannot see).
	Only bool `json:"only"`
	// CanDelete: it can be deleted together with the site (Only, and the
	// actor may delete it).
	CanDelete bool `json:"can_delete"`
}

// SiteDatabases lists the databases linked to a site that the actor sees.
func (s *Service) SiteDatabases(ctx context.Context, a Actor, site string) ([]SiteDatabase, error) {
	st, err := s.visibleSite(ctx, a, site)
	if err != nil {
		return nil, err
	}
	_, out, err := s.siteDatabases(ctx, a, st.Name)
	return out, err
}

func (s *Service) siteDatabases(ctx context.Context, a Actor, site string) (map[string]store.Database, []SiteDatabase, error) {
	out := []SiteDatabase{}
	links, err := s.store.SiteDatabaseLinks(ctx, site)
	if err != nil {
		return nil, nil, storeError(err)
	}
	var names []string
	for _, l := range links[site] {
		names = append(names, l.Database)
	}
	if len(names) == 0 {
		return nil, out, nil
	}
	all, err := s.store.DatabaseLinksOf(ctx, names...)
	if err != nil {
		return nil, nil, storeError(err)
	}
	dbs := map[string]store.Database{}
	for _, n := range names {
		d, err := s.store.Database(ctx, n)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			return nil, nil, storeError(err)
		}
		if !a.canSeeDatabase(d) {
			continue
		}
		dbs[n] = d
		only := len(all[n]) == 1
		out = append(out, SiteDatabase{Name: n, EngineLabel: databaseEngineLabel(d.Engine), Only: only,
			CanDelete: only && a.canChangeDatabase(d) && a.Sites == nil})
	}
	return dbs, out, nil
}

// DeleteSiteInput says what goes with a site (DeleteSiteWith).
type DeleteSiteInput struct {
	// Databases are databases linked only to this site that are deleted
	// with it, with their data (SiteDatabases, CanDelete).
	Databases []string `json:"databases"`
	// DeleteData confirms that the data of those databases goes.
	DeleteData bool `json:"delete_data"`
}

// DeleteSiteWith deletes a site like DeleteSite and then the databases
// in.Databases with their data. They are checked first: each must be
// linked to this site only and the actor must be allowed to delete it,
// else nothing is deleted. A database that still cannot be deleted once
// the site is gone is kept: the error then has CodeSiteDeleted and says
// what is left (also when only removing the site's files failed after it
// was gone). The databases it was linked to and that are not named stay
// (their links go with the site).
func (s *Service) DeleteSiteWith(ctx context.Context, a Actor, name string, in DeleteSiteInput) error {
	st, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return err
	}
	if err := needWrite(a); err != nil {
		return err
	}
	if a.Sites != nil {
		return errorf(Forbidden, "this access token is limited to certain sites and cannot delete sites")
	}
	if len(in.Databases) > 0 && !in.DeleteData {
		return errorf(Invalid, "deleting its databases deletes their data; confirm that the data may be deleted")
	}
	var dbs map[string]store.Database
	var list []SiteDatabase
	if len(in.Databases) > 0 {
		if dbs, list, err = s.siteDatabases(ctx, a, st.Name); err != nil {
			return err
		}
	}
	var ids []store.Database
	for _, n := range in.Databases {
		i := slices.IndexFunc(list, func(d SiteDatabase) bool { return d.Name == n })
		switch {
		case i < 0:
			return errorf(NotFound, "the site is not linked to a database %s", plainText(n, 64))
		case !list[i].Only:
			return errorf(Conflict, "other apps use the database %s too; it was not deleted, and neither was the site", n)
		case !list[i].CanDelete:
			return errorf(Forbidden, "you cannot delete the database %s; nothing was deleted", n)
		}
		ids = append(ids, dbs[n])
	}
	// Nothing goes while an install holds one of the names.
	for _, n := range append([]string{st.Name}, in.Databases...) {
		if err := s.installHolds(ctx, n); err != nil {
			return err
		}
	}
	ctx = context.WithoutCancel(ctx)
	// NotSynced: the site is gone, the web server follows later.
	var left []string
	siteErr := s.DeleteSite(ctx, a, st.Name)
	if siteErr != nil && KindOf(siteErr) != NotSynced {
		if _, err := s.store.Site(ctx, st.Name); !errors.Is(err, store.ErrNotFound) {
			return siteErr // nothing was deleted
		}
		// It failed after the site was gone: what is left of its files
		// goes with the next update of the web server (removeOrphanSites).
		slog.Warn("deleting a site with its databases", "site", st.Name, "err", siteErr)
		left = append(left, "some of its files are only removed later")
		siteErr = nil
	}
	var kept []string
	for _, d := range ids {
		s.dbWork.waitCreated(ctx, d.Name)
		// Its link went with the site; read again, someone may have
		// linked it meanwhile: then it stays.
		if err := s.DeleteDatabase(ctx, a, d.Name, DeleteDatabaseInput{DeleteData: true}); err != nil && KindOf(err) != NotFound {
			slog.Warn("deleting a database with its site", "site", st.Name, "database", d.Name, "err", err)
			why := "it could not be deleted"
			if KindOf(err) != Internal {
				why = errorMessage(err)
			}
			kept = append(kept, d.Name+" ("+why+")")
		}
	}
	if len(kept) == 1 {
		left = append(left, "the database "+kept[0]+" was kept; delete it on its own page")
	} else if len(kept) > 1 {
		left = append(left, "the databases "+strings.Join(kept, ", ")+" were kept; delete them on their own pages")
	}
	if len(left) > 0 {
		if KindOf(siteErr) == NotSynced {
			left = append(left, "the web server catches up later")
		}
		return &Error{Kind: Conflict, Code: CodeSiteDeleted, Msg: "the site was deleted, but " + strings.Join(left, ", and ")}
	}
	return siteErr
}

// unixOrZero is t in Unix seconds, 0 for the zero time.
func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}
