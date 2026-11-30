//go:build podman && linux

package apps_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

// Exposing a database on a public port (#240), checked on a real server:
// a client connects with TLS and the password from an address of the
// server that is not loopback (as a client elsewhere would, through the
// input hook of the packet filter), without TLS it is refused, from a
// network the database does not allow it gets nothing, an app on the
// server cannot reach the port, another user listening there first gets
// nothing, and a restart of the service adopts the exposed database.

const tlsRoot = "/var/lib/ownpanel-apps/work/tls"

// publicRange reads OWNPANEL_APPS_PUBLIC_PORTS of the installation.
func publicRange(t *testing.T) (int, int) {
	t.Helper()
	data, err := os.ReadFile("/etc/ownpanel/apps.env")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "OWNPANEL_APPS_PUBLIC_PORTS="); ok {
			a, b, _ := strings.Cut(v, "-")
			first, err1 := strconv.Atoi(a)
			last, err2 := strconv.Atoi(b)
			if err1 == nil && err2 == nil && last-first >= 3 {
				return first, last
			}
		}
	}
	t.Skip("databases cannot be exposed on this server (OWNPANEL_APPS_PUBLIC_PORTS)")
	return 0, 0
}

// serverIPv4 is an IPv4 address of the server that is not loopback.
func serverIPv4(t *testing.T) netip.Addr {
	t.Helper()
	for _, ip := range serverAddrs(t) {
		if a, ok := netip.AddrFromSlice(ip); ok && a.Unmap().Is4() {
			return a.Unmap()
		}
	}
	t.Skip("the server has no IPv4 address besides loopback")
	return netip.Addr{}
}

// testCA makes a CA and a server certificate for addr signed by it.
func testCA(t *testing.T, addr netip.Addr) (pool *x509.CertPool, cert, key string) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "apptest CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: addr.String()},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IPAddresses: []net.IP{addr.AsSlice()}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &k.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalPKCS8PrivateKey(k)
	pool = x509.NewCertPool()
	pool.AddCert(ca)
	return pool, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}))
}

// pgTCP connects to addr over TCP; with conf it asks for TLS first
// (SSLRequest), without it speaks in plain text. It logs in as postgres
// and runs query.
func pgTCP(addr string, conf *tls.Config, password, query string) ([]string, *tls.ConnectionState, error) {
	c, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return nil, nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	if conf == nil {
		rows, err := pgSession(c, "postgres", password, query)
		return rows, nil, err
	}
	req := binary.BigEndian.AppendUint32(nil, 8)
	req = binary.BigEndian.AppendUint32(req, 80877103)
	if _, err := c.Write(req); err != nil {
		return nil, nil, err
	}
	var ans [1]byte
	if _, err := io.ReadFull(c, ans[:]); err != nil {
		return nil, nil, err
	}
	if ans[0] != 'S' {
		return nil, nil, fmt.Errorf("the server does not speak TLS (%q)", ans[0])
	}
	tc := tls.Client(c, conf)
	if err := tc.Handshake(); err != nil {
		return nil, nil, err
	}
	st := tc.ConnectionState()
	rows, err := pgSession(tc, "postgres", password, query)
	return rows, &st, err
}

// startExposed runs a PostgreSQL version exposed on pub and waits until it
// is ready.
func startExposed(t *testing.T, c *apps.Client, app string, pub *apps.Public, wait bool) *version {
	t.Helper()
	img := postgresImage(t)
	v := &version{c: c, app: app, ver: "t" + strconv.FormatUint(nextID.Add(1), 10)}
	in, err := c.Run(context.Background(), app, v.ver, apps.Spec{
		Image: img, Port: dbengine.Postgres.Port, Engine: "postgres",
		Secrets: map[string]string{"POSTGRES_PASSWORD": dbPassword},
		Limits:  apps.Limits{MemoryBytes: 512 << 20},
		Public:  pub,
	})
	if err != nil {
		t.Fatalf("run postgres: %v", err)
	}
	v.in = in
	t.Cleanup(func() {
		c.Remove(context.Background(), app, v.ver)
		c.RemoveData(context.Background(), app)
	})
	if !wait {
		return v
	}
	waitFor(t, "postgres to be ready", 4*time.Minute, func() bool {
		in := v.get(t)
		if in.State != apps.StateRunning && in.State != apps.StateStarting {
			t.Fatalf("postgres does not run: %+v\n%s", in, v.log(t))
		}
		return in.Health == apps.HealthHealthy
	})
	v.in = v.get(t)
	return v
}

// setAllow runs the version again with other allowed networks (the same
// container) and waits until root's filter has them: until try says so.
func setAllow(t *testing.T, v *version, pub *apps.Public, allow []netip.Prefix, try func() bool) {
	t.Helper()
	p := *pub
	p.Allow = allow
	in, err := v.c.Run(context.Background(), v.app, v.ver, apps.Spec{
		Image: v.in.Image, Port: dbengine.Postgres.Port, Engine: "postgres",
		Secrets: map[string]string{"POSTGRES_PASSWORD": dbPassword},
		Limits:  apps.Limits{MemoryBytes: 512 << 20},
		Public:  &p,
	})
	if err != nil {
		t.Fatal(err)
	}
	if in.StartedAt != v.in.StartedAt {
		t.Errorf("other networks made a new container (%s, was %s)", in.StartedAt, v.in.StartedAt)
	}
	waitFor(t, "the packet filter to take the networks", 30*time.Second, try)
}

func TestDatabasePublicPort(t *testing.T) {
	c := client(t)
	first, _ := publicRange(t)
	ip := serverIPv4(t)
	port := first + 1
	addr := netip.AddrPortFrom(ip, uint16(port)).String()
	pool, cert, key := testCA(t, ip)
	pub := &apps.Public{Port: port, Cert: cert, Key: key, Allow: []netip.Prefix{netip.PrefixFrom(ip, 32)}}
	db := startExposed(t, c, "iso-pg-pub", pub, true)
	conf := &tls.Config{RootCAs: pool, ServerName: ip.String(), MinVersion: tls.VersionTLS12}

	// TLS, the server's certificate, the password.
	var rows []string
	var st *tls.ConnectionState
	var err error
	waitFor(t, "the public port to answer", time.Minute, func() bool {
		rows, st, err = pgTCP(addr, conf, dbPassword, "select 40 + 2")
		return err == nil
	})
	if strings.Join(rows, ",") != "42" || st == nil || st.Version < tls.VersionTLS12 {
		t.Fatalf("over TLS: %v %v\n%s", rows, err, db.log(t))
	}
	if _, _, err := pgTCP(addr, conf, "wrong-password", "select 1"); err == nil || !strings.Contains(err.Error(), "password authentication failed") {
		t.Errorf("a wrong password: %v", err)
	}
	// Without TLS: refused by the server's rules.
	if _, _, err := pgTCP(addr, nil, dbPassword, "select 1"); err == nil || !strings.Contains(err.Error(), "no encryption") {
		t.Errorf("without TLS: %v", err)
	}
	// TLS older than 1.2: refused.
	old := conf.Clone()
	old.MinVersion, old.MaxVersion = tls.VersionTLS10, tls.VersionTLS11
	if _, _, err := pgTCP(addr, old, dbPassword, "select 1"); err == nil {
		t.Error("TLS 1.1 was accepted")
	}
	// The server's TLS files: the database's user, the key only for it,
	// none of the server's users reads it.
	dir := filepath.Join(tlsRoot, "iso-pg-pub")
	var fst syscall.Stat_t
	if err := syscall.Stat(filepath.Join(dir, "key.pem"), &fst); err != nil {
		t.Fatal(err)
	}
	appsUID, _, _ := lookupUID(t, appsUser)
	if int(fst.Uid) == appsUID || fst.Mode&0o077 != 0 {
		t.Errorf("key.pem: uid %d mode %o", fst.Uid, fst.Mode&0o7777)
	}
	for _, who := range []string{"ownpanel", "caddy", "nobody"} {
		if uid, gid, ok := lookupUID(t, who); ok {
			if out := as(t, uid, gid, "read", filepath.Join(dir, "key.pem")); strings.Contains(out, "READABLE "+dir) {
				t.Errorf("%s reads the key: %s", who, out)
			}
		}
	}

	// Everyone may connect: from this server too, but not from an app on
	// it (the server's addresses are refused for apps).
	setAllow(t, db, pub, nil, func() bool {
		_, _, err := pgTCP(addr, conf, dbPassword, "select 1")
		return err == nil
	})
	app := startUsing(t, c, "iso-pg-pub-app")
	for _, a := range []string{addr, netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port)).String()} {
		if got := get(t, app, "/dial?addr="+url.QueryEscape(a)); got == "CONNECTED" {
			t.Errorf("an app reaches the public port at %s", a)
		}
	}

	// New connections per source are bounded: of 80 at once, the burst
	// gets through and the rest waits for the kernel's next try.
	var wg sync.WaitGroup
	var ok, slow atomic.Int32
	for range 80 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
			if err != nil {
				slow.Add(1)
				return
			}
			ok.Add(1)
			conn.Close()
		}()
	}
	wg.Wait()
	t.Logf("80 connections at once: %d through, %d held back", ok.Load(), slow.Load())
	if ok.Load() < 20 || slow.Load() < 20 {
		t.Errorf("the rate of new connections is not bounded: %d through, %d held back", ok.Load(), slow.Load())
	}
	time.Sleep(4 * time.Second) // the bucket fills again

	// A restart of the app service adopts the exposed database.
	run(t, "systemctl", "restart", "ownpanel-apps")
	c = client(t)
	if in := db.get(t); in.State != apps.StateRunning || in.StartedAt != db.in.StartedAt {
		t.Errorf("after the restart: %+v (started %s before)", in, db.in.StartedAt)
	}
	if journal := run(t, "journalctl", "-u", "ownpanel-apps", "--since", "-1min", "--no-pager"); strings.Contains(journal, "is not what it should be") {
		t.Errorf("the exposed database was not adopted:\n%s", journal)
	}

	// Only a network this server is not in: nothing gets through.
	setAllow(t, db, pub, []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}, func() bool {
		_, _, err := pgTCP(addr, conf, dbPassword, "select 1")
		var ne net.Error
		return errors.As(err, &ne) && ne.Timeout()
	})
	// Nothing of the key in the journal.
	out, _ := exec.Command("journalctl", "-u", "ownpanel-apps", "-u", "ownpanel-apps-runtime", "-u", "ownpanel-apps-public", "--since", "-15min", "--no-pager").Output()
	if strings.Contains(string(out), "PRIVATE KEY") || strings.Contains(string(out), strings.Split(key, "\n")[1]) {
		t.Error("the journal holds the key")
	}
}

// Another user who listens on a public port before the database gets it
// receives nothing: the database cannot start there, and connections are
// dropped before they reach the squatter.
func TestDatabasePublicPortSquatting(t *testing.T) {
	c := client(t)
	first, _ := publicRange(t)
	ip := serverIPv4(t)
	port := first + 2
	uid, gid, _ := lookupUID(t, "nobody")
	image(t)
	sq := exec.Command(probeBin)
	sq.Env = []string{modeEnv + "=listen", "OWNPANEL_APPTEST_TARGET=:" + strconv.Itoa(port), "OWNPANEL_APPTEST_SECONDS=20"}
	sq.Dir = "/"
	sq.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	out, err := sq.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := sq.Start(); err != nil {
		t.Fatal(err)
	}
	defer sq.Process.Kill()
	rd := bufio.NewReader(out)
	if line, _ := rd.ReadString('\n'); !strings.Contains(line, "LISTENING") {
		t.Fatalf("the squatter could not listen on %d: %s", port, line)
	}
	_, cert, key := testCA(t, ip)
	v := startExposed(t, c, "iso-pg-squat", &apps.Public{Port: port, Cert: cert, Key: key}, false)
	if in := v.get(t); in.State == apps.StateRunning {
		t.Errorf("the database runs on a port another user holds: %+v", in)
	}
	// Everyone is allowed on the port (the database should run), yet no
	// connection reaches the squatter.
	time.Sleep(3 * time.Second) // root's filter takes the allow file
	addr := netip.AddrPortFrom(ip, uint16(port)).String()
	for range 3 {
		if conn, err := net.DialTimeout("tcp", addr, 2*time.Second); err == nil {
			conn.Close()
			t.Error("a connection to the squatted port went through")
		}
	}
	rest, _ := io.ReadAll(rd)
	sq.Wait()
	if !strings.Contains(string(rest), "ACCEPTED 0") {
		t.Errorf("the squatter received connections: %s", rest)
	}
}
