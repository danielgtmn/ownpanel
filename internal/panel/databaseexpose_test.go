package panel

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// publicRunner is a dbRunner whose service exposes databases on a range.
type publicRunner struct {
	*dbRunner
	first, last int
}

func (r *publicRunner) Status(ctx context.Context) (apps.Status, error) {
	st, err := r.dbRunner.Status(ctx)
	st.PublicFirst, st.PublicLast = r.first, r.last
	return st, err
}

func exposeService(t *testing.T) (*Service, *publicRunner) {
	t.Helper()
	svc, dr := dbService(t)
	r := &publicRunner{dbRunner: dr, first: 15432, last: 15433}
	svc.apps = r
	svc.opts.PanelDomain = "panel.example.com"
	svc.serverIPs = []netip.Addr{netip.MustParseAddr("203.0.113.7")}
	svc.interfaces = func() ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("2001:db8::7")}, nil
	}
	return svc, r
}

func parsePEMCert(t *testing.T, p string) *x509.Certificate {
	t.Helper()
	b, _ := pem.Decode([]byte(p))
	if b == nil {
		t.Fatal("not PEM")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDatabaseCertificates(t *testing.T) {
	now := time.Now()
	certPEM, keyDER, err := newDatabaseCA(now)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := parseDatabaseCA(certPEM, keyDER)
	if err != nil {
		t.Fatal(err)
	}
	if !ca.Cert.IsCA || !ca.Cert.MaxPathLenZero || ca.Cert.NotAfter.Before(now.Add(10*365*24*time.Hour)) {
		t.Errorf("authority: %+v", ca.Cert)
	}
	names := []string{"panel.example.com", "203.0.113.7", "2001:db8::7"}
	tl, err := issueDatabaseCert(ca, "pg", names, now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tl.Key, "PRIVATE KEY") {
		t.Fatal("no key")
	}
	leaf := parsePEMCert(t, tl.Cert)
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	for _, n := range names {
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: n, Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "other.example.com", Roots: roots}); err == nil {
		t.Error("valid for another name")
	}
	if leaf.IsCA || leaf.NotAfter.After(now.Add(databaseCertLife)) {
		t.Errorf("leaf %+v", leaf)
	}
	if !databaseCertCurrent(tl, ca, names[:2], now) {
		t.Error("a new certificate is not current")
	}
	if databaseCertCurrent(tl, ca, []string{"new.example.com"}, now) {
		t.Error("current without the panel's new domain")
	}
	if databaseCertCurrent(tl, ca, names, now.Add(databaseCertLife-databaseCertRenew+time.Hour)) {
		t.Error("current shortly before it ends")
	}
	otherPEM, otherKey, _ := newDatabaseCA(now)
	other, _ := parseDatabaseCA(otherPEM, otherKey)
	if databaseCertCurrent(tl, other, names, now) {
		t.Error("current for another authority")
	}
	if _, err := parseDatabaseCA(otherPEM, keyDER); err == nil {
		t.Error("a key of another authority is taken")
	}
}

func TestCleanAllow(t *testing.T) {
	got, err := cleanAllow([]string{" 203.0.113.0/24 ", "", "198.51.100.7", "2001:db8::/32", "203.0.113.0/24"})
	if err != nil || !slices.Equal(got, []string{"203.0.113.0/24", "198.51.100.7/32", "2001:db8::/32"}) {
		t.Errorf("%v %v", got, err)
	}
	for _, bad := range []string{"203.0.113.5/24", "example.com", "1.2.3.4/33", "::ffff:1.2.3.4/128", "fe80::1%eth0/128", "x/8"} {
		if _, err := cleanAllow([]string{bad}); KindOf(err) != Invalid {
			t.Errorf("%q: %v", bad, err)
		}
	}
	var many []string
	for i := range apps.MaxPublicAllow + 1 {
		many = append(many, netip.AddrFrom4([4]byte{10, 0, byte(i / 256), byte(i % 256)}).String())
	}
	if _, err := cleanAllow(many); KindOf(err) != Invalid {
		t.Errorf("too many: %v", err)
	}
}

func TestExposeDatabase(t *testing.T) {
	svc, r := exposeService(t)
	ctx := context.Background()
	addUser(t, svc, "bob", store.RoleMember)
	createDB(t, svc, admin, "pg")
	row, _ := svc.store.Database(ctx, "pg")

	// Permissions.
	if _, err := svc.ExposeDatabase(ctx, bob, "pg", ExposeRequest{Enabled: true}); KindOf(err) != NotFound {
		t.Errorf("bob: %v", err)
	}
	ro := Actor{UserID: "1", Name: "root", Admin: true, Via: ViaToken, ReadOnly: true}
	if _, err := svc.ExposeDatabase(ctx, ro, "pg", ExposeRequest{Enabled: true}); KindOf(err) != Forbidden {
		t.Errorf("read-only token: %v", err)
	}
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true, Allow: []string{"10.0.0.1/8"}}); KindOf(err) != Invalid {
		t.Errorf("bad network: %v", err)
	}
	// The server does not expose databases.
	r.first, r.last = 0, 0
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true}); KindOf(err) != Conflict || !strings.Contains(errorMessage(err), "does not make databases reachable") {
		t.Errorf("off: %v", err)
	}
	if got, _ := svc.Database(ctx, admin, "pg"); got.PublicOffered {
		t.Error("offered while off")
	}
	r.first, r.last = 15432, 15433

	got, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true, Allow: []string{"203.0.113.0/24"}})
	if err != nil {
		t.Fatal(err)
	}
	out := got.Connection.Outside
	if out == nil || out.Port != 15432 || out.Host != "panel.example.com" || !slices.Equal(out.Allow, []string{"203.0.113.0/24"}) || !got.PublicOffered {
		t.Fatalf("outside: %+v", got.Connection)
	}
	if out.URL != "postgresql://postgres@panel.example.com:15432/postgres?sslmode=verify-full&sslrootcert=ownpanel-ca.pem" {
		t.Errorf("url %s", out.URL)
	}
	if !strings.Contains(out.CA, "BEGIN CERTIFICATE") {
		t.Error("no authority")
	}
	spec := r.spec("pg", row.Version)
	if spec.Public == nil || spec.Public.Port != 15432 || len(spec.Public.Allow) != 1 || spec.Public.Allow[0].String() != "203.0.113.0/24" {
		t.Fatalf("spec %+v", spec.Public)
	}
	leaf := parsePEMCert(t, spec.Public.Cert)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(out.CA))
	for _, n := range []string{"panel.example.com", "203.0.113.7", "10.0.0.5", "2001:db8::7"} {
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: n, Roots: roots}); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	// Postgres' inside URL does not change.
	if got.Connection.URL != "postgresql://postgres@localhost/postgres?host=%2Frun%2Fownpanel%2Fdb%2Fpg" {
		t.Errorf("inside %s", got.Connection.URL)
	}
	// The key is sealed and nowhere to be seen.
	stored, _ := svc.store.Database(ctx, "pg")
	if stored.PublicPort != 15432 || strings.Contains(string(stored.TLS), "PRIVATE KEY") {
		t.Errorf("stored %d %q", stored.PublicPort, stored.TLS)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "PRIVATE KEY") || strings.Contains(string(raw), spec.Public.Key) {
		t.Error("the key is in the answer")
	}
	ca, err := svc.DatabaseCA(ctx, admin, "pg")
	if err != nil || ca != out.CA {
		t.Errorf("ca %v", err)
	}
	if _, err := svc.DatabaseCA(ctx, bob, "pg"); KindOf(err) != NotFound {
		t.Errorf("bob's ca: %v", err)
	}

	// A second database gets the next port, a third none.
	createDB(t, svc, admin, "pg2")
	createDB(t, svc, admin, "pg3")
	if g, err := svc.ExposeDatabase(ctx, admin, "pg2", ExposeRequest{Enabled: true}); err != nil || g.Connection.Outside.Port != 15433 || len(g.Connection.Outside.Allow) != 0 {
		t.Fatalf("pg2 %+v %v", g.Connection.Outside, err)
	}
	if _, err := svc.ExposeDatabase(ctx, admin, "pg3", ExposeRequest{Enabled: true}); KindOf(err) != Conflict {
		t.Errorf("pg3: %v", err)
	}
	if st, _ := svc.store.Database(ctx, "pg3"); st.PublicPort != 0 {
		t.Error("pg3 stored as exposed")
	}

	// Changing only the networks keeps the port and the certificate (the
	// app service keeps the container).
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true, Allow: []string{"198.51.100.0/24", "2001:db8::/32"}}); err != nil {
		t.Fatal(err)
	}
	again := r.spec("pg", row.Version)
	if again.Public.Port != 15432 || again.Public.Cert != spec.Public.Cert || again.Public.Key != spec.Public.Key || len(again.Public.Allow) != 2 {
		t.Errorf("networks changed: %+v", again.Public)
	}

	// Off again.
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: false, Allow: []string{"10.0.0.0/8"}}); KindOf(err) != Invalid {
		t.Errorf("networks while off: %v", err)
	}
	off, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	if off.Connection.Outside != nil || r.spec("pg", row.Version).Public != nil {
		t.Errorf("still exposed: %+v", off.Connection)
	}
	if st, _ := svc.store.Database(ctx, "pg"); st.PublicPort != 0 || len(st.TLS) != 0 || len(st.PublicAllow) != 0 {
		t.Errorf("stored %d %d %v", st.PublicPort, len(st.TLS), st.PublicAllow)
	}

	acts, _ := svc.store.Activities(ctx, 200)
	var seen []string
	for _, e := range acts {
		if strings.Contains(e.Detail, "PRIVATE") || strings.Contains(e.Detail, "CERTIFICATE") {
			t.Errorf("activity has a certificate: %+v", e)
		}
		if strings.HasPrefix(e.Action, "database.") && strings.Contains(e.Action, "expose") {
			seen = append(seen, e.Action+" "+e.Detail)
		}
	}
	if !slices.Contains(seen, "database.expose port 15432, 203.0.113.0/24") || !slices.Contains(seen, "database.unexpose ") {
		t.Errorf("activity %v", seen)
	}
}

func TestExposeMongoDBSwitchesLinkedApps(t *testing.T) {
	svc, r := exposeService(t)
	ctx := context.Background()
	if _, err := svc.CreateDatabase(ctx, admin, DatabaseInput{Name: "mg", Engine: "mongodb"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	svc.dbWork.waitCreated(wctx, "mg")
	cancel()
	// Without a panel domain (the test's web server serves none), the
	// server's address is the host.
	svc.opts.PanelDomain = ""
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LinkDatabase(ctx, admin, "mg", "acme", map[string]string{"MONGO_URL": "url", "MONGO_USER": "user", "MONGO_DB": "database"}); err != nil {
		t.Fatal(err)
	}
	sp := liveSpec(t, svc, r.dbRunner, "acme")
	if u := sp.Secrets["MONGO_URL"]; !strings.HasPrefix(u, "mongodb://root:") || !strings.HasSuffix(u, "/app?authSource=admin") {
		t.Fatalf("url before %q", u)
	}
	if sp.Env["MONGO_USER"] != "root" || sp.Env["MONGO_DB"] != "app" {
		t.Errorf("fields %+v", sp.Env)
	}
	got, err := svc.ExposeDatabase(ctx, admin, "mg", ExposeRequest{Enabled: true})
	if err != nil || len(got.Problems) != 0 {
		t.Fatalf("%v %v", err, got.Problems)
	}
	if !strings.HasPrefix(got.Connection.Outside.URL, "mongodb://root@203.0.113.7:15432/app?authSource=admin&tls=true&tlsCAFile=ownpanel-ca.pem") {
		t.Errorf("outside %s", got.Connection.Outside.URL)
	}
	if !strings.HasSuffix(got.Connection.URL, "&tls=true&tlsInsecure=true") {
		t.Errorf("inside %s", got.Connection.URL)
	}
	sp = liveSpec(t, svc, r.dbRunner, "acme")
	if u := sp.Secrets["MONGO_URL"]; !strings.HasSuffix(u, "/app?authSource=admin&tls=true&tlsInsecure=true") {
		t.Errorf("the app was not switched to TLS: %q", u)
	}
	// Changing only the networks does not restart the app.
	inst, _ := svc.appLiveInstance(ctx, "acme")
	if _, err := svc.ExposeDatabase(ctx, admin, "mg", ExposeRequest{Enabled: true, Allow: []string{"203.0.113.0/24"}}); err != nil {
		t.Fatal(err)
	}
	if now, _ := svc.appLiveInstance(ctx, "acme"); now != inst {
		t.Errorf("app restarted for a change of networks: %s → %s", inst, now)
	}
	if _, err := svc.ExposeDatabase(ctx, admin, "mg", ExposeRequest{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	sp = liveSpec(t, svc, r.dbRunner, "acme")
	if u := sp.Secrets["MONGO_URL"]; strings.Contains(u, "tls=") {
		t.Errorf("the app still asks for TLS: %q", u)
	}
}

func TestDatabaseCertRenewal(t *testing.T) {
	svc, r := exposeService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	row, _ := svc.store.Database(ctx, "pg")
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	first := r.spec("pg", row.Version).Public.Cert
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if r.spec("pg", row.Version).Public.Cert != first {
		t.Fatal("renewed while current")
	}
	// It ends within the renewal window.
	old := databaseCertRenew
	databaseCertRenew = databaseCertLife + time.Hour
	t.Cleanup(func() { databaseCertRenew = old })
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	renewed := r.spec("pg", row.Version).Public
	if renewed.Cert == first || renewed.Port != 15432 {
		t.Fatal("not renewed")
	}
	databaseCertRenew = old
	// The panel's domain changed: a certificate for the new one.
	svc.opts.PanelDomain = "db.example.org"
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	leaf := parsePEMCert(t, r.spec("pg", row.Version).Public.Cert)
	if !slices.Contains(leaf.DNSNames, "db.example.org") {
		t.Errorf("names %v", leaf.DNSNames)
	}
	// The same authority throughout.
	ca, _ := svc.DatabaseCA(ctx, admin, "pg")
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(ca))
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "db.example.org", Roots: roots}); err != nil {
		t.Error(err)
	}
	// After a restart of the server the database runs again exposed.
	r.fakeRunner.mu.Lock()
	delete(r.fakeRunner.instances, "pg/"+row.Version)
	r.fakeRunner.mu.Unlock()
	r.smu.Lock()
	delete(r.specs, "pg/"+row.Version)
	r.smu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if p := r.spec("pg", row.Version).Public; p == nil || p.Port != 15432 {
		t.Errorf("run again without exposure: %+v", p)
	}
}
