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
	// Every IPv4 and every IPv6 address: everyone.
	if got, err := cleanAllow([]string{"0.0.0.0/0", "::/0"}); err != nil || len(got) != 0 {
		t.Errorf("everyone: %v %v", got, err)
	}
	if got, err := cleanAllow([]string{"0.0.0.0/0"}); err != nil || !slices.Equal(got, []string{"0.0.0.0/0"}) {
		t.Errorf("every IPv4 address: %v %v", got, err)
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
	storeAgedCert(t, svc, "pg", databaseCertLife-databaseCertRenew/2)
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	renewed := r.spec("pg", row.Version).Public
	if renewed.Cert == first || renewed.Port != 15432 {
		t.Fatal("not renewed")
	}
	if leaf := parsePEMCert(t, renewed.Cert); time.Until(leaf.NotAfter) < databaseCertLife-time.Hour {
		t.Errorf("renewed until %v", leaf.NotAfter)
	}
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

// storeAgedCert stores for the exposed database name a certificate of the
// panel's authority that was made age ago (without running it).
func storeAgedCert(t *testing.T, svc *Service, name string, age time.Duration) databaseTLS {
	t.Helper()
	ctx := context.Background()
	d, err := svc.store.Database(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := svc.databaseAuthority(ctx, caCreate)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := issueDatabaseCert(ca, name, svc.databaseCertNames(), time.Now().Add(-age))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := svc.sealDatabaseTLS(cert)
	if err != nil {
		t.Fatal(err)
	}
	p := store.DatabasePublic{Port: d.PublicPort, Allow: d.PublicAllow, TLS: sealed}
	if _, err := svc.store.UpdateDatabase(ctx, name, store.DatabaseChange{ID: d.ID, Public: &p}); err != nil {
		t.Fatal(err)
	}
	return cert
}

// A renewal whose run fails is not stored: the next pass tries again.
func TestDatabaseCertRenewalRetriedAfterFailedRun(t *testing.T) {
	svc, r := exposeService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	row, _ := svc.store.Database(ctx, "pg")
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	aged := storeAgedCert(t, svc, "pg", databaseCertLife-databaseCertRenew/2)
	r.fakeRunner.mu.Lock()
	r.fakeRunner.failRun = true
	r.fakeRunner.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	stored := func() databaseTLS {
		d, _ := svc.store.Database(ctx, "pg")
		got, err := svc.openDatabaseTLS(d.TLS)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if stored().Cert != aged.Cert {
		t.Fatal("the new certificate was stored although the database did not run with it")
	}
	r.fakeRunner.mu.Lock()
	r.fakeRunner.failRun = false
	r.fakeRunner.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	now := stored()
	if now.Cert == aged.Cert {
		t.Fatal("not renewed on the next pass")
	}
	if r.spec("pg", row.Version).Public.Cert != now.Cert {
		t.Error("runs with another certificate than the stored one")
	}
}

// The authority is renewed ahead of its end: first its successor is handed
// out with it, then the successor signs and every exposed database gets a
// certificate from it, once.
func TestDatabaseCARenewal(t *testing.T) {
	svc, r := exposeService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	row, _ := svc.store.Database(ctx, "pg")
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	first, _ := svc.store.DatabaseCA(ctx)
	oldNext, oldSwitch := databaseCANext, databaseCASwitch
	t.Cleanup(func() { databaseCANext, databaseCASwitch = oldNext, oldSwitch })

	// Within databaseCANext: a successor, handed out with it.
	databaseCANext = databaseCALife
	cert := r.spec("pg", row.Version).Public.Cert
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	ca, _ := svc.store.DatabaseCA(ctx)
	if ca.Cert != first.Cert || ca.Next == "" {
		t.Fatal("no successor")
	}
	if r.spec("pg", row.Version).Public.Cert != cert {
		t.Error("the database got a new certificate before the switch")
	}
	got, _ := svc.Database(ctx, admin, "pg")
	if strings.Count(got.Connection.Outside.CA, "BEGIN CERTIFICATE") != 2 || !strings.Contains(got.Connection.Outside.CANotice, "renewed on") {
		t.Errorf("outside %+v", got.Connection.Outside)
	}
	bundle, _ := svc.DatabaseCA(ctx, admin, "pg")
	if bundle != got.Connection.Outside.CA {
		t.Error("the download is not the bundle")
	}

	// Within databaseCASwitch: the successor signs (and, being new, needs
	// no successor of its own).
	databaseCANext, databaseCASwitch = 0, databaseCALife
	successor := ca.Next
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	ca, _ = svc.store.DatabaseCA(ctx)
	if ca.Cert != successor || ca.Next != "" || ca.ChangedAt.IsZero() {
		t.Fatalf("not switched: %+v", ca)
	}
	leaf := parsePEMCert(t, r.spec("pg", row.Version).Public.Cert)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(ca.Cert))
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "panel.example.com", Roots: roots}); err != nil {
		t.Errorf("not signed by the successor: %v", err)
	}
	// And not again: no new certificate on every pass.
	databaseCANext, databaseCASwitch = oldNext, oldSwitch
	renewed := r.spec("pg", row.Version).Public.Cert
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if r.spec("pg", row.Version).Public.Cert != renewed {
		t.Error("renewed again")
	}
	got, _ = svc.Database(ctx, admin, "pg")
	if !strings.Contains(got.Connection.Outside.CANotice, "replaced on") {
		t.Errorf("notice %q", got.Connection.Outside.CANotice)
	}
}

// An authority that ends too soon to sign a current certificate is
// refused instead of signing one on every pass.
func TestDatabaseCAEndsTooSoon(t *testing.T) {
	svc, _ := exposeService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	oldLife, oldNext, oldSwitch := databaseCALife, databaseCANext, databaseCASwitch
	t.Cleanup(func() { databaseCALife, databaseCANext, databaseCASwitch = oldLife, oldNext, oldSwitch })
	databaseCALife, databaseCANext, databaseCASwitch = 10*24*time.Hour, 0, 0
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true}); KindOf(err) != Conflict || !strings.Contains(errorMessage(err), "ends too soon") {
		t.Errorf("got %v", err)
	}
}

// A server set up again without public ports runs exposed databases
// without exposure, says so, and exposes them again once it offers them.
func TestExposedDatabaseWhenServerStopsOffering(t *testing.T) {
	svc, r := exposeService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	row, _ := svc.store.Database(ctx, "pg")
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true, Allow: []string{"203.0.113.0/24"}}); err != nil {
		t.Fatal(err)
	}
	r.first, r.last = 0, 0
	// Still running exposed, and lost after a restart: both run without.
	for _, lost := range []bool{false, true} {
		if lost {
			r.fakeRunner.mu.Lock()
			delete(r.fakeRunner.instances, "pg/"+row.Version)
			r.fakeRunner.mu.Unlock()
		}
		if err := svc.reconcileApps(ctx); err != nil {
			t.Fatal(err)
		}
		if p := r.spec("pg", row.Version).Public; p != nil {
			t.Fatalf("lost %v: runs exposed on a server that does not offer it: %+v", lost, p)
		}
	}
	if d, _ := svc.store.Database(ctx, "pg"); d.PublicPort != 15432 || len(d.PublicAllow) != 1 {
		t.Errorf("the exposure was not kept: %d %v", d.PublicPort, d.PublicAllow)
	}
	got, _ := svc.Database(ctx, admin, "pg")
	if got.Connection.Outside == nil || !strings.Contains(got.Connection.Outside.Problem, "no longer makes databases reachable") {
		t.Errorf("outside %+v", got.Connection.Outside)
	}
	// Back again.
	r.first, r.last = 15432, 15433
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if p := r.spec("pg", row.Version).Public; p == nil || p.Port != 15432 {
		t.Fatalf("not exposed again: %+v", p)
	}
	got, _ = svc.Database(ctx, admin, "pg")
	if got.Connection.Outside.Problem != "" {
		t.Errorf("problem %q", got.Connection.Outside.Problem)
	}
}

// Running a database again reads it under its lock: a close made after
// the reconcile loop read the list is not undone.
func TestRunDatabaseAgainReadsUnderLock(t *testing.T) {
	svc, r := exposeService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	stale, _ := svc.store.Database(ctx, "pg")
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	svc.runDatabaseAgain(ctx, r, stale, publicRange{first: 15432, last: 15433, known: true})
	if p := r.spec("pg", stale.Version).Public; p != nil {
		t.Errorf("the close was undone: %+v", p)
	}
}

// An authority whose key cannot be unsealed blocks renewals; turning
// exposure on makes a new one and says so.
func TestDatabaseCAUnreadable(t *testing.T) {
	svc, r := exposeService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	row, _ := svc.store.Database(ctx, "pg")
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	old, _ := svc.store.DatabaseCA(ctx)
	broken := old
	broken.Key = svc.secrets.Seal([]byte("not a key"), "another purpose")
	if err := svc.store.ReplaceDatabaseCA(ctx, old.Cert, broken); err != nil {
		t.Fatal(err)
	}
	running := r.spec("pg", row.Version).Public.Cert
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if r.spec("pg", row.Version).Public.Cert != running {
		t.Error("changed without an authority")
	}
	if _, _, err := svc.databaseCertFor(ctx, row, time.Now(), caCreate); KindOf(err) != Conflict || !strings.Contains(errorMessage(err), "turn reaching a database from outside on again") {
		t.Errorf("message: %v", err)
	}
	got, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := svc.store.DatabaseCA(ctx)
	if ca.Cert == old.Cert || ca.ChangedAt.IsZero() {
		t.Fatal("no new authority")
	}
	if len(got.Problems) != 1 || !strings.Contains(got.Problems[0], "was replaced") || !strings.Contains(got.Connection.Outside.CANotice, "replaced on") {
		t.Errorf("not said: %v %q", got.Problems, got.Connection.Outside.CANotice)
	}
	leaf := parsePEMCert(t, r.spec("pg", row.Version).Public.Cert)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(ca.Cert))
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "panel.example.com", Roots: roots}); err != nil {
		t.Error(err)
	}
	// A second turn does not replace it again.
	if got, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true, Allow: []string{"203.0.113.0/24"}}); err != nil || len(got.Problems) != 0 {
		t.Errorf("again: %v %v", err, got.Problems)
	}
	if again, _ := svc.store.DatabaseCA(ctx); again.Cert != ca.Cert {
		t.Error("replaced again")
	}
}

func TestExposeNeedsServerNames(t *testing.T) {
	svc, _ := exposeService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	svc.opts.PanelDomain = ""
	svc.serverIPs = nil
	svc.interfaces = func() ([]netip.Addr, error) { return nil, nil }
	if _, err := svc.ExposeDatabase(ctx, admin, "pg", ExposeRequest{Enabled: true}); KindOf(err) != Conflict || !strings.Contains(errorMessage(err), "knows no domain or address") {
		t.Errorf("got %v", err)
	}
	if d, _ := svc.store.Database(ctx, "pg"); d.PublicPort != 0 {
		t.Error("stored")
	}
}

func TestDatabasePublicUnknown(t *testing.T) {
	svc, r := exposeService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	if got, _ := svc.Database(ctx, admin, "pg"); got.PublicUnknown || !got.PublicOffered {
		t.Errorf("answering: %+v", got)
	}
	r.fakeRunner.mu.Lock()
	r.fakeRunner.down = true
	r.fakeRunner.mu.Unlock()
	if got, _ := svc.Database(ctx, admin, "pg"); !got.PublicUnknown || got.PublicOffered {
		t.Errorf("down: %+v", got)
	}
}
