package worker

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

// testTLS is a self-signed certificate and its key in PEM.
func testTLS(t *testing.T) (cert, key string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "db"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}))
}

func publicSpec(t *testing.T, port int, allow ...string) apps.Spec {
	t.Helper()
	s := dbSpec()
	cert, key := testTLS(t)
	s.Public = &apps.Public{Port: port, Cert: cert, Key: key}
	for _, a := range allow {
		s.Public.Allow = append(s.Public.Allow, netip.MustParsePrefix(a))
	}
	return s
}

// lastStart is the last version the runtime started.
func (f *fakeRuntime) lastStart(t *testing.T) Start {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.starts) == 0 {
		t.Fatal("nothing started")
	}
	return f.starts[len(f.starts)-1]
}

// startPublic is start with a public range of 15432-15434.
func startPublic(t *testing.T, work string) *env {
	t.Helper()
	publicRange = [2]int{15432, 15434}
	t.Cleanup(func() { publicRange = [2]int{} })
	return start(t, work, nil)
}

func TestConfigPublicRange(t *testing.T) {
	base := testConfig(t, t.TempDir())
	base.Runtime, base.Disk, base.Guard = newFakeRuntime(), &fakeDisk{projects: map[string]uint32{}}, &fakeGuard{}
	for name, c := range map[string][2]int{
		"below 1024":    {80, 90},
		"reversed":      {15440, 15432},
		"overlaps apps": {19990, 20001},
		"no first port": {0, 15432},
	} {
		cfg := base
		cfg.FirstPublic, cfg.LastPublic = c[0], c[1]
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	cfg := base
	cfg.FirstPublic, cfg.LastPublic = 15432, 15531
	if err := cfg.Validate(); err != nil {
		t.Error(err)
	}
}

// A database with a public port: published on every address, its
// certificate, key and access rules in a folder of the database's user,
// mounted read-only, the allowed networks in the file root reads. Only
// the allowed networks change without a new container.
func TestDatabaseExposed(t *testing.T) {
	work := t.TempDir()
	e := startPublic(t, work)
	ctx := context.Background()
	s := publicSpec(t, 15433, "203.0.113.0/24", "2001:db8::/48")
	in, err := e.w.RunVersion(ctx, "db", "v1", s)
	if err != nil || in.State != apps.StateRunning {
		t.Fatalf("%+v %v", in, err)
	}
	st := e.rt.lastStart(t)
	if st.Public == nil || st.Public.Port != 15433 || st.Public.TLS != filepath.Join(work, dirTLS, "db") {
		t.Fatalf("start: %+v", st.Public)
	}
	if got := e.rt.tlsOwners["db"]; got != idBaseOf(0)+dbengine.Postgres.UID {
		t.Errorf("TLS folder given to %d", got)
	}
	dir := filepath.Join(work, dirTLS, "db")
	for name, want := range map[string]string{"cert.pem": s.Public.Cert, "key.pem": s.Public.Key, "pg_hba.conf": dbengine.Postgres.HBA} {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(filepath.Join(dir, name))
		if string(data) != want {
			t.Errorf("%s: wrong content", name)
		}
		if name == "key.pem" && fi.Mode().Perm() != 0o600 {
			t.Errorf("the key is %v", fi.Mode().Perm())
		}
	}
	if fi, _ := os.Lstat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("the TLS folder is %v", fi.Mode().Perm())
	}
	allow := func() string {
		data, err := os.ReadFile(filepath.Join(work, dirState, publicAllowFile))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got := allow(); got != "15433 2001:db8::/48\n15433 203.0.113.0/24\n" {
		t.Errorf("allow file %q", got)
	}

	// Other networks: the same container, a new allow file.
	starts := e.rt.startCount()
	s2 := *s.Public
	s2.Allow = nil
	s.Public = &s2
	if _, err := e.w.RunVersion(ctx, "db", "v1", s); err != nil {
		t.Fatal(err)
	}
	if e.rt.startCount() != starts {
		t.Error("other networks made a new container")
	}
	if got := allow(); got != "15433 0.0.0.0/0\n15433 ::/0\n" {
		t.Errorf("everyone: allow file %q", got)
	}

	// A port outside the range, one taken by another database.
	if _, err := e.w.RunVersion(ctx, "db2", "v1", publicSpec(t, 15500)); !isStatus(err, statusBadRequest) {
		t.Errorf("a port outside the range: %v", err)
	}
	if _, err := e.w.RunVersion(ctx, "db2", "v1", publicSpec(t, 15433)); !isStatus(err, statusConflict) {
		t.Errorf("a taken port: %v", err)
	}

	// A new certificate is a new container.
	cert, key := testTLS(t)
	s3 := *s.Public
	s3.Cert, s3.Key = cert, key
	s.Public = &s3
	if _, err := e.w.RunVersion(ctx, "db", "v1", s); err != nil {
		t.Fatal(err)
	}
	if e.rt.startCount() == starts {
		t.Error("a new certificate kept the container")
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "key.pem")); string(data) != key {
		t.Error("the new key was not written")
	}

	// Stopped: the port is closed. Not exposed any more: the folder goes.
	if _, err := e.w.StopVersion(ctx, "db", "v1"); err != nil {
		t.Fatal(err)
	}
	if got := allow(); got != "" {
		t.Errorf("stopped: allow file %q", got)
	}
	if _, err := e.w.RunVersion(ctx, "db", "v1", dbSpec()); err != nil {
		t.Fatal(err)
	}
	if st := e.rt.lastStart(t); st.Public != nil {
		t.Error("still exposed")
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("the TLS folder stayed: %v", err)
	}
}

// An exposed database is refused where exposing is off, and an app
// cannot be exposed.
func TestPublicRefused(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "db", "v1", publicSpec(t, 15432)); !isStatus(err, statusConflict) {
		t.Errorf("exposing is off: %v", err)
	}
	s := spec()
	s.Public = publicSpec(t, 15432).Public
	if _, err := e.w.RunVersion(ctx, "shop", "v1", s); !isStatus(err, statusBadRequest) {
		t.Errorf("an exposed app: %v", err)
	}
}

// A saved exposed database comes back with its port; one whose port is
// no longer in the range is left out.
func TestPublicSurvivesRestart(t *testing.T) {
	work := t.TempDir()
	e := startPublic(t, work)
	if _, err := e.w.RunVersion(context.Background(), "db", "v1", publicSpec(t, 15432)); err != nil {
		t.Fatal(err)
	}
	e.close()
	e = startPublic(t, work)
	waitFor(t, "the exposed database to run again", func() bool {
		in, err := e.w.Get("db", "v1")
		return err == nil && in.State == apps.StateRunning
	})
	e.close()
	publicRange = [2]int{}
	e = start(t, work, nil)
	if _, err := e.w.Get("db", "v1"); !isStatus(err, statusNotFound) {
		t.Errorf("exposing turned off: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(work, dirState, publicAllowFile)); len(data) != 0 {
		t.Errorf("allow file %q", data)
	}
}

func TestSpecHashPublic(t *testing.T) {
	// A database without a public port has the hash it had before #240.
	a := dbSpec()
	old, _ := json.Marshal(struct {
		Image    string
		Port     int
		HostPort int
		IDBase   int64
		Limits   apps.Limits
		Env      map[string]string
		Secrets  map[string]string
		Engine   string   `json:",omitempty"`
		Uses     []string `json:",omitempty"`
	}{a.Image, a.Port, 20000, 1, a.Limits, nil, a.Secrets, a.Engine, nil})
	sum := sha256.Sum256(append([]byte("ownpanel app spec 1\n"), old...))
	if specHash(a, 20000, 1) != hex.EncodeToString(sum[:]) {
		t.Error("the hash of a database without a public port changed")
	}
	p := publicSpec(t, 15432, "10.0.0.0/8")
	h := specHash(p, 20000, 1)
	if h == specHash(a, 20000, 1) {
		t.Error("a public port does not change the hash")
	}
	q := p
	pub := *p.Public
	pub.Allow = nil
	q.Public = &pub
	if specHash(q, 20000, 1) != h {
		t.Error("the allowed networks change the hash")
	}
	pub2 := pub
	pub2.Port = 15433
	q.Public = &pub2
	if specHash(q, 20000, 1) == h {
		t.Error("the port does not change the hash")
	}
	pub3 := pub
	pub3.Cert, pub3.Key = testTLS(t)
	q.Public = &pub3
	if specHash(q, 20000, 1) == h {
		t.Error("the certificate does not change the hash")
	}
}

func TestRunArgsPublic(t *testing.T) {
	s := Start{
		Name: containerName("db", "v1"), App: "db", Version: "v1", Image: testImage, Port: 5432, HostPort: 20001, IDBase: 1,
		Limits: apps.DefaultLimits, LogPath: "/w/apps/db/logs/v1.log", EnvFile: "/w/state/env/db_v1.env",
		DataDir: "/m/data/db/files", Engine: "postgres",
		Sockets: []SocketMount{{Source: "/m/sockets/db", Target: "/run/postgresql", Write: true}},
	}
	plain := runArgs(s, "/cg", "/seccomp.json")
	s.Public = &PublicStart{Port: 15432, TLS: "/m/tls/db"}
	got := runArgs(s, "/cg", "/seccomp.json")
	joined := strings.Join(got, "\x00")
	for _, want := range []string{
		"--publish\x00127.0.0.1:20001:5432/tcp\x00--publish\x0015432:5432/tcp\x00",
		"--volume\x00/m/tls/db:/run/ownpanel/tls:ro,nosuid,nodev,noexec,rprivate\x00",
		strings.Join(append(slices.Clone(dbengine.Postgres.Args), dbengine.Postgres.PublicArgs...), "\x00"),
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("args lack %q:\n%q", want, got)
		}
	}
	if !strings.HasSuffix(joined, strings.Join(dbengine.Postgres.PublicArgs, "\x00")) {
		t.Error("the public arguments are not last")
	}
	// Without Public, nothing of it.
	if j := strings.Join(plain, "\x00"); strings.Contains(j, "15432") || strings.Contains(j, "/tls") || strings.Contains(j, "ssl") {
		t.Errorf("a database without a public port: %q", plain)
	}
	// An app never gets a public port, even when asked.
	app := s
	app.Engine, app.Sockets = "", nil
	if j := strings.Join(runArgs(app, "/cg", "/seccomp.json"), "\x00"); strings.Contains(j, "15432") || strings.Contains(j, "/tls") {
		t.Errorf("an app was exposed: %q", j)
	}
	// The mounts Verify expects.
	ms := s.mounts()
	if last := ms[len(ms)-1]; last.source != "/m/tls/db" || last.target != "/run/ownpanel/tls" || last.write {
		t.Errorf("mounts: %+v", ms)
	}
}
