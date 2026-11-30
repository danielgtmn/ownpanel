package store

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ablage"
)

// The sign-in users of testdata/sesam_v1.sql.
const (
	authRoot = "v1-signin-root"
	authBob  = "v1-signin-bob"
)

// legacyDB writes a database the way the panel kept it before ablage: the
// old migrations, sesam's tables as sesam 1.x wrote them
// (testdata/sesam_v1.sql), then the rows of testdata/legacy_rows.sql.
func legacyDB(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "ownpanel.db")
	db, err := sql.Open("sqlite", file+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	sub, _ := fs.Sub(legacyFiles, "legacy")
	if err := migrate(db, sub); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"testdata/sesam_v1.sql", "testdata/legacy_rows.sql"} {
		rows, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(rows)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	return file
}

func backups(t *testing.T, file string) []string {
	t.Helper()
	list, err := filepath.Glob(file + ".pre-ablage-*")
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func tables(t *testing.T, file string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		out = append(out, n)
	}
	return out
}

func at(sec int64) time.Time { return time.Unix(sec, 0).UTC() }

func atPtr(sec int64) *time.Time { v := at(sec); return &v }

func TestConvertLegacy(t *testing.T) {
	file := legacyDB(t)
	s, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// The copy from before: the old schema, private.
	b := backups(t, file)
	if len(b) != 1 {
		t.Fatalf("backups %v", b)
	}
	if fi, err := os.Stat(b[0]); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup %v %v", fi, err)
	}
	if got := tables(t, b[0]); !contains(got, "schema_migrations") || !contains(got, "login_attempts") {
		t.Fatalf("backup tables %v", got)
	}
	// The old tables and the version table are gone, sesam's table stays.
	got := tables(t, file)
	for _, name := range got {
		if strings.HasPrefix(name, "legacy_") || name == "schema_migrations" || name == "login_attempts" {
			t.Errorf("left over: %s", name)
		}
	}
	if n, err := s.st.Count(ctx, "auth_users", ablage.All); err != nil || n != 3 {
		t.Fatalf("sesam's rows: %d %v", n, err)
	}

	// Users: ids as text, links to sesam kept, the unmoved one with hash.
	users, err := s.Users(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []User{
		{ID: "10", Name: "bob", Role: RoleMember, AuthUserID: authBob, CreatedAt: at(1700000000)},
		{ID: "11", Name: "jürgen", Role: RoleMember, CreatedAt: at(1700000005)},
		{ID: "9", Name: "root", Role: RoleAdmin, AuthUserID: authRoot, CreatedAt: at(1700000000)},
	}
	if !reflect.DeepEqual(users, want) {
		t.Fatalf("users\n got %+v\nwant %+v", users, want)
	}
	if u, err := s.UserByAuthID(ctx, authRoot); err != nil || u.ID != "9" {
		t.Fatalf("by auth id %+v %v", u, err)
	}
	un, _ := s.UnmovedUsers(ctx)
	if len(un) != 1 || un[0].ID != "11" || un[0].PasswordHash != "kept-hash-of-juergen" {
		t.Fatalf("unmoved %+v", un)
	}
	old, _ := s.OldSessions(ctx, "11", at(1700000000))
	if len(old) != 1 || old[0] != (OldSession{ID: "a1b2", CreatedAt: at(1700000010), ExpiresAt: at(4000000000)}) {
		t.Fatalf("old sessions %+v", old)
	}

	// Tokens: NULL sites stay nil, JSON kept, times.
	tok, u, err := s.TokenByHash(ctx, "hash-2")
	wantTok := Token{ID: "2", UserID: "10", Name: "deploy ✓", Hash: "hash-2", Access: "read", Sites: []string{"bobsite", "other"},
		CreatedAt: at(1700000100), LastUsedAt: atPtr(1700000200), ExpiresAt: atPtr(1800000000)}
	if err != nil || u.Name != "bob" || !reflect.DeepEqual(tok, wantTok) {
		t.Fatalf("token\n got %+v %v\nwant %+v", tok, err, wantTok)
	}
	if tok, _, _ := s.TokenByHash(ctx, "hash-1"); tok.Sites != nil || tok.LastUsedAt != nil || tok.ExpiresAt != nil || tok.ID != "1" {
		t.Fatalf("token 1 %+v", tok)
	}

	// Sites and domains; the ownerless site stays ownerless.
	sites, _ := s.Sites(ctx)
	wantSites := []Site{
		{Name: "bobsite", Domains: []string{"bob.example.com", "www.bob.example.com"}, OwnerID: "10", Owner: "bob", CreatedAt: unix(1700000300)},
		{Name: "orphan", Domains: []string{"orphan.example.org"}, CreatedAt: unix(1700000301)},
	}
	if !reflect.DeepEqual(sites, wantSites) {
		t.Fatalf("sites %+v", sites)
	}

	// The activity log keeps its order (by the former id, not by time).
	acts, _ := s.Activities(ctx, 10)
	if len(acts) != 3 || acts[0].ID != "11" || acts[0].Detail != "v1 — ünïcode" || acts[1].ID != "10" || acts[2].ID != "9" ||
		!acts[0].At.Equal(at(1700000399)) {
		t.Fatalf("activities %+v", acts)
	}
	if err := s.AddActivity(ctx, Activity{Actor: "root", Action: "after"}); err != nil {
		t.Fatal(err)
	}
	if acts, _ := s.Activities(ctx, 1); acts[0].Action != "after" {
		t.Fatalf("new entry not first: %+v", acts)
	}

	settings, _ := s.Settings(ctx)
	if !reflect.DeepEqual(settings, map[string]string{"panel_domain": "panel.example.com", "mail_app_password_key": "sealed-value-placeholder"}) {
		t.Fatalf("settings %v", settings)
	}

	// DNS connections: secrets byte for byte, unknown stays nil.
	conns, _ := s.DNSConnections(ctx, "")
	if len(conns) != 3 {
		t.Fatalf("connections %+v", conns)
	}
	c3, _ := s.DNSConnection(ctx, "3")
	if !reflect.DeepEqual(c3.Secret, []byte{0x00, 0xff, 0x10, 0xa0}) || c3.CanWrite != nil || c3.ZoneCount != nil || c3.LastCheckedAt != nil ||
		c3.Owner != "bob" || c3.Name != "Bob's project" {
		t.Fatalf("connection 3 %+v", c3)
	}
	c4, _ := s.DNSConnection(ctx, "4")
	if c4.CanWrite == nil || *c4.CanWrite || c4.ZoneCount == nil || *c4.ZoneCount != 5 || !c4.LastCheckedAt.Equal(at(1700000600)) || c4.LastError != "rate limited" {
		t.Fatalf("connection 4 %+v", c4)
	}
	c5, _ := s.DNSConnection(ctx, "5")
	if c5.CanWrite == nil || !*c5.CanWrite || *c5.ZoneCount != 0 || len(c5.Secret) != 0 {
		t.Fatalf("connection 5 %+v", c5)
	}
	zones, _ := s.AdoptedDNSZones(ctx, "10")
	if len(zones) != 1 || zones[0] != (AdoptedDNSZone{ConnectionID: "3", Zone: "bob.example.com", CreatedAt: at(1700000700)}) {
		t.Fatalf("zones %+v", zones)
	}
	if created, err := s.AdoptDNSZone(ctx, "3", "bob.example.com"); err != nil || created {
		t.Fatalf("adopted zone must still be known: %v %v", created, err)
	}
	domains, _ := s.Domains(ctx, "10")
	if len(domains) != 1 || domains[0].Domain != "elsewhere.example" {
		t.Fatalf("domains %+v", domains)
	}
	if created, _ := s.AddDomain(ctx, "10", "elsewhere.example"); created {
		t.Fatal("domain must still be known")
	}

	// Redirects: the path redirect belongs to the site's owner.
	reds, _ := s.Redirects(ctx)
	wantReds := []Redirect{
		{ID: "8", OwnerID: "10", Owner: "bob", SiteName: "bobsite", SourceDomain: "bob.example.com", SourcePath: "/blog/*", Target: "/news",
			Code: 308, KeepQuery: true, CreatedAt: at(1700000901)},
		{ID: "7", OwnerID: "9", Owner: "root", SourceDomain: "old.example.com", Target: "https://new.example.com", Code: 301, KeepPath: true,
			CreatedAt: at(1700000900)},
	}
	if !reflect.DeepEqual(reds, wantReds) {
		t.Fatalf("redirects\n got %+v\nwant %+v", reds, wantReds)
	}

	// Mail (left from versions with e-mail): converted and kept as it was,
	// though nothing reads it any more.
	md, _ := s.r.mailDomains.Find(ctx, ablage.Query{})
	if len(md) != 2 || md[0].ID != "bob.example.com" || md[0].OwnerID != "10" || !md[0].Active || !md[0].ActivatedAt.Equal(at(1700001210)) ||
		md[0].OrganisationID == nil || *md[0].OrganisationID != "org-1a2b" || md[1].ID != "example.net" || md[1].CheckError != "no MX record" {
		t.Fatalf("mail domains %+v", md)
	}
	keys, _ := s.r.dkimKeys.Find(ctx, ablage.Query{Where: ablage.Eq("domain", "bob.example.com")})
	if len(keys) != 2 || !reflect.DeepEqual(keys[0].PrivateKey, []byte{0, 1, 2, 3, 4}) {
		t.Fatalf("keys %+v", keys)
	}
	boxes, _ := s.r.mailboxes.Find(ctx, ablage.Query{Where: ablage.Eq("domain", "bob.example.com"), OrderBy: []ablage.Order{{Field: "local_part"}}})
	if len(boxes) != 2 || boxes[0].StorageID != "storage09" || boxes[0].PasswordHash != "$argon2id$box" || boxes[0].DisplayName != "Bob Ünïcode" ||
		!boxes[0].AdminPasswordAt.IsZero() || boxes[1].Kind != "shared" || boxes[1].QuotaBytes != 5368709120 || !boxes[1].AdminGrantsAt.Equal(at(1700001602)) {
		t.Fatalf("mailboxes %+v", boxes)
	}
	for _, c := range []struct {
		name string
		n    func() (int64, error)
		want int64
	}{
		{"aliases", func() (int64, error) { return s.r.aliases.Count(ctx, ablage.All) }, 2},
		{"pending deletes", func() (int64, error) { return s.r.pending.Count(ctx, ablage.All) }, 1},
		{"app passwords", func() (int64, error) { return s.r.appPasswords.Count(ctx, ablage.All) }, 2},
		{"grants", func() (int64, error) { return s.r.grants.Count(ctx, ablage.All) }, 1},
		{"no forwarding", func() (int64, error) { return s.r.noForwarding.Count(ctx, ablage.All) }, 1},
		{"organisations", func() (int64, error) { return s.r.orgs.Count(ctx, ablage.All) }, 1},
	} {
		if n, err := c.n(); err != nil || n != c.want {
			t.Fatalf("%s: %d %v, want %d", c.name, n, err, c.want)
		}
	}

	// References still hold: deleting bob is refused while he owns sites.
	if err := s.DeleteUser(ctx, "10", "9"); !errors.Is(err, ErrConflict) {
		t.Fatalf("delete owner: %v", err)
	}
	// New rows get ablage ids next to the converted ones.
	nu, err := s.CreateUser(ctx, "new", "", RoleMember, false)
	if err != nil || len(nu.ID) != 26 {
		t.Fatalf("new user %+v %v", nu, err)
	}

	// A second start changes nothing and makes no second copy.
	s.Close()
	s, err = Open(file)
	if err != nil {
		t.Fatal(err)
	}
	if b := backups(t, file); len(b) != 1 {
		t.Fatalf("second start made a copy: %v", b)
	}
	if again, _ := s.Users(ctx); len(again) != 4 {
		t.Fatalf("users after reopen %+v", again)
	}
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// A conversion that fails on the way leaves the database as it was; the
// next start tries again.
func TestConvertLegacyFailureChangesNothing(t *testing.T) {
	file := legacyDB(t)
	before := tables(t, file)
	legacyHook = func(step string) error { return errors.New("power cut") }
	_, err := Open(file)
	legacyHook = func(string) error { return nil }
	if err == nil || !strings.Contains(err.Error(), "power cut") {
		t.Fatalf("open: %v", err)
	}
	if after := tables(t, file); !reflect.DeepEqual(after, before) {
		t.Fatalf("tables changed\nbefore %v\n after %v", before, after)
	}
	db, _ := sql.Open("sqlite", file)
	var id any
	db.QueryRow(`SELECT id FROM users WHERE name = 'root'`).Scan(&id)
	db.Close()
	if id != int64(9) {
		t.Fatalf("users changed: id %#v", id)
	}
	if len(backups(t, file)) != 1 {
		t.Fatal("the copy must stay")
	}
	// The retry makes a copy of its own.
	defer func() {
		if n := len(backups(t, file)); n != 2 {
			t.Errorf("%d copies", n)
		}
	}()
	s, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if u, err := s.User(ctx, "9"); err != nil || u.Name != "root" {
		t.Fatalf("after retry %+v %v", u, err)
	}
}

// A new database never takes the conversion path.
func TestFreshDatabaseIsNotConverted(t *testing.T) {
	s, dir := open(t)
	file := filepath.Join(dir, "ownpanel.db")
	if b := backups(t, file); len(b) != 0 {
		t.Fatalf("copies %v", b)
	}
	if got := tables(t, file); contains(got, "schema_migrations") || !contains(got, "store_format") {
		t.Fatalf("tables %v", got)
	}
	if ok, err := s.r.format.Exists(ctx, formatAblage); err != nil || !ok {
		t.Fatalf("format %v %v", ok, err)
	}
}

// The conversion creates the tables as Migrate would: Migrate afterwards
// has nothing to do, so the declared and the created schema agree.
func TestConvertedSchemaMatchesDeclared(t *testing.T) {
	file := legacyDB(t)
	s, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	fresh, dir := open(t)
	_ = fresh
	schema := func(file string) map[string]string {
		db, err := sql.Open("sqlite", file)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		rows, err := db.Query(`SELECT name, coalesce(sql, '') FROM sqlite_master WHERE name NOT LIKE 'auth_%' AND name NOT LIKE 'sqlite_%'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var n, q string
			rows.Scan(&n, &q)
			out[n] = q
		}
		return out
	}
	got, want := schema(file), schema(filepath.Join(dir, "ownpanel.db"))
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("schema differs\n got %v\nwant %v", got, want)
	}
}
