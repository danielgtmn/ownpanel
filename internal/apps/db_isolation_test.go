//go:build podman && linux

package apps_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

// Databases (#239), checked on a real server: a PostgreSQL version and an
// app using it connect over the socket, an app that is not linked cannot,
// the linked app cannot write into the socket folder, a dump comes back
// with a restore, and a restart of the service adopts both.
//
// The pinned PostgreSQL image is pulled by root's Podman (Internet needed)
// and loaded into the app service's store like the test image;
// OWNPANEL_APPTEST_POSTGRES names an archive of it (podman save) instead.

const socketsRoot = "/var/lib/ownpanel-apps/work/sockets"

// dbPassword is made for each run of the tests.
var dbPassword = func() string {
	b := make([]byte, 12)
	rand.Read(b)
	return "t" + base64.RawURLEncoding.EncodeToString(b)
}()

// pgHandler is the linked app's side: /pg?socket=&password=&q= runs q
// over the socket folder and answers the first column of each row, or the
// error; /pg/write tries to place a file in the socket folder.
func pgHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if r.URL.Path == "/pg/write" {
		err := os.WriteFile(filepath.Join(q.Get("socket"), "planted"), []byte("x"), 0o644)
		fmt.Fprint(w, "WRITE ", errText(err))
		return
	}
	rows, err := pgQuery(filepath.Join(q.Get("socket"), dbengine.Postgres.SocketName), "postgres", q.Get("password"), q.Get("q"))
	if err != nil {
		fmt.Fprint(w, "ERROR ", err)
		return
	}
	fmt.Fprint(w, "ROWS ", strings.Join(rows, ","))
}

// pgQuery is a minimal PostgreSQL client: it logs in with SCRAM-SHA-256
// over a Unix socket and runs one simple query.
func pgQuery(socket, user, password, query string) ([]string, error) {
	c, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return pgSession(c, user, password, query)
}

// pgSession logs in on an open connection with SCRAM-SHA-256 and runs
// one simple query.
func pgSession(c net.Conn, user, password, query string) ([]string, error) {
	c.SetDeadline(time.Now().Add(30 * time.Second))
	send := func(typ byte, body []byte) error {
		var b []byte
		if typ != 0 {
			b = append(b, typ)
		}
		b = binary.BigEndian.AppendUint32(b, uint32(len(body)+4))
		_, err := c.Write(append(b, body...))
		return err
	}
	read := func() (byte, []byte, error) {
		var h [5]byte
		if _, err := io.ReadFull(c, h[:]); err != nil {
			return 0, nil, err
		}
		body := make([]byte, binary.BigEndian.Uint32(h[1:])-4)
		_, err := io.ReadFull(c, body)
		return h[0], body, err
	}
	pgErr := func(body []byte) error {
		for _, f := range bytes.Split(body, []byte{0}) {
			if len(f) > 0 && f[0] == 'M' {
				return errors.New(string(f[1:]))
			}
		}
		return errors.New("error")
	}
	startup := binary.BigEndian.AppendUint32(nil, 196608)
	startup = append(startup, "user\x00"+user+"\x00database\x00postgres\x00\x00"...)
	if err := send(0, startup); err != nil {
		return nil, err
	}
	nonce := make([]byte, 18)
	rand.Read(nonce)
	clientBare := "n=,r=" + base64.StdEncoding.EncodeToString(nonce)
	var serverSig []byte
	for done := false; !done; {
		typ, body, err := read()
		if err != nil {
			return nil, err
		}
		switch typ {
		case 'E':
			return nil, pgErr(body)
		case 'R':
			switch binary.BigEndian.Uint32(body) {
			case 0:
			case 10:
				first := "n,," + clientBare
				msg := append([]byte("SCRAM-SHA-256\x00"), binary.BigEndian.AppendUint32(nil, uint32(len(first)))...)
				if err := send('p', append(msg, first...)); err != nil {
					return nil, err
				}
			case 11:
				serverFirst := string(body[4:])
				attrs := map[string]string{}
				for _, kv := range strings.Split(serverFirst, ",") {
					if k, v, ok := strings.Cut(kv, "="); ok {
						attrs[k] = v
					}
				}
				salt, _ := base64.StdEncoding.DecodeString(attrs["s"])
				iter, _ := strconv.Atoi(attrs["i"])
				salted, err := pbkdf2.Key(sha256.New, password, salt, iter, 32)
				if err != nil {
					return nil, err
				}
				mac := func(key []byte, s string) []byte {
					h := hmac.New(sha256.New, key)
					h.Write([]byte(s))
					return h.Sum(nil)
				}
				clientKey := mac(salted, "Client Key")
				stored := sha256.Sum256(clientKey)
				final := "c=biws,r=" + attrs["r"]
				auth := clientBare + "," + serverFirst + "," + final
				sig := mac(stored[:], auth)
				proof := make([]byte, len(clientKey))
				for i := range proof {
					proof[i] = clientKey[i] ^ sig[i]
				}
				serverSig = mac(mac(salted, "Server Key"), auth)
				if err := send('p', []byte(final+",p="+base64.StdEncoding.EncodeToString(proof))); err != nil {
					return nil, err
				}
			case 12:
				if string(body[4:]) != "v="+base64.StdEncoding.EncodeToString(serverSig) {
					return nil, errors.New("the server's signature is wrong")
				}
			default:
				return nil, fmt.Errorf("authentication %d is not SCRAM", binary.BigEndian.Uint32(body))
			}
		case 'Z':
			done = true
		}
	}
	if err := send('Q', append([]byte(query), 0)); err != nil {
		return nil, err
	}
	var rows []string
	var qerr error
	for {
		typ, body, err := read()
		if err != nil {
			return nil, err
		}
		switch typ {
		case 'E':
			qerr = pgErr(body)
		case 'D':
			if binary.BigEndian.Uint16(body) > 0 {
				n := int32(binary.BigEndian.Uint32(body[2:]))
				if n >= 0 {
					rows = append(rows, string(body[6:6+n]))
				}
			}
		case 'Z':
			return rows, qerr
		}
	}
}

var (
	pgOnce    sync.Once
	pgImage   string
	pgArchive string
	pgErr     error
)

// postgresImage loads the pinned PostgreSQL image into the app service's
// store (again whenever the service removed it) and returns its ID.
func postgresImage(t *testing.T) string {
	t.Helper()
	pgOnce.Do(func() { pgImage, pgErr = fetchPostgres() })
	if pgErr != nil {
		t.Fatal(pgErr)
	}
	imgs, err := socketClient().Images(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(imgs, func(i apps.Image) bool { return i.ID == pgImage }) {
		if err := loadPostgres(); err != nil {
			t.Fatal(err)
		}
	}
	return pgImage
}

// fetchPostgres makes an archive of the pinned image with root's Podman
// and returns the image's ID.
func fetchPostgres() (string, error) {
	ref, _ := dbengine.Postgres.Image("17")
	pgArchive = os.Getenv("OWNPANEL_APPTEST_POSTGRES")
	if pgArchive == "" {
		dir, err := os.MkdirTemp("/var/tmp", "apptest-pg-")
		if err != nil {
			return "", err
		}
		pgArchive = filepath.Join(dir, "postgres.tar")
		for _, args := range [][]string{{"pull", "-q", ref}, {"save", "-q", "--format", "docker-archive", "-o", pgArchive, ref}} {
			if out, err := exec.Command("podman", args...).CombinedOutput(); err != nil {
				return "", fmt.Errorf("podman %s: %v\n%s", args[0], err, out)
			}
		}
	}
	out, err := exec.Command("podman", "image", "inspect", "--format", "{{.Id}}", ref).Output()
	if err != nil {
		return "", fmt.Errorf("the ID of %s: %v", ref, err)
	}
	return "sha256:" + strings.TrimPrefix(strings.TrimSpace(string(out)), "sha256:"), nil
}

// loadPostgres loads the archive as the app user.
func loadPostgres() error {
	file := filepath.Join(appsHome, "apptest-postgres.tar")
	if out, err := exec.Command("cp", "--", pgArchive, file).CombinedOutput(); err != nil {
		return fmt.Errorf("%v %s", err, out)
	}
	defer os.Remove(file)
	uid, gid, _ := lookupIDs(appsUser)
	os.Chown(file, uid, gid)
	cmd := exec.Command("runuser", "-u", appsUser, "--", "env", "HOME="+appsHome, "/usr/local/bin/ownpaneld", "app-service", "-load-image", file)
	cmd.Dir = "/"
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("loading postgres: %v\n%s", err, out)
	}
	return nil
}

func lookupIDs(name string) (int, int, bool) {
	return lookupUID(nil, name)
}

// startDB runs a PostgreSQL version and waits until it is ready.
func startDB(t *testing.T, c *apps.Client, app string) *version {
	t.Helper()
	img := postgresImage(t)
	v := &version{c: c, app: app, ver: "t" + strconv.FormatUint(nextID.Add(1), 10)}
	in, err := c.Run(context.Background(), app, v.ver, apps.Spec{
		Image: img, Port: 5432, Engine: "postgres",
		Secrets: map[string]string{"POSTGRES_PASSWORD": dbPassword},
		Limits:  apps.Limits{MemoryBytes: 512 << 20},
	})
	if err != nil {
		t.Fatalf("run postgres: %v", err)
	}
	v.in = in
	t.Cleanup(func() {
		c.Remove(context.Background(), app, v.ver)
		c.RemoveData(context.Background(), app)
	})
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

// startUsing runs a version of the test image in serve mode that uses dbs.
func startUsing(t *testing.T, c *apps.Client, app string, dbs ...string) *version {
	t.Helper()
	img := image(t)
	n := nextID.Add(1)
	v := &version{c: c, app: app, ver: "t" + strconv.FormatUint(n, 10), id: fmt.Sprintf("serve-%d", n)}
	in, err := c.Run(context.Background(), app, v.ver, apps.Spec{Image: img, Port: appPort, Env: map[string]string{modeEnv: "serve", idEnv: v.id}, Uses: dbs})
	if err != nil {
		t.Fatalf("run %s: %v", app, err)
	}
	v.in = in
	t.Cleanup(func() {
		c.Remove(context.Background(), app, v.ver)
		c.RemoveData(context.Background(), app)
	})
	if in.State != apps.StateRunning {
		t.Fatalf("%s did not start: %+v", app, in)
	}
	return v
}

func pg(t *testing.T, v *version, socket, password, query string) string {
	t.Helper()
	q := url.Values{"socket": {socket}, "password": {password}, "q": {query}}
	return get(t, v, "/pg?"+q.Encode())
}

func TestDatabaseOverSocket(t *testing.T) {
	c := client(t)
	db := startDB(t, c, "iso-pg")
	sock := apps.SocketsPath + "/iso-pg"
	linked := startUsing(t, c, "iso-pg-app", "iso-pg")
	other := startUsing(t, c, "iso-pg-other")

	if got := pg(t, linked, sock, dbPassword, "select 40 + 2"); got != "ROWS 42" {
		t.Fatalf("the linked app over the socket: %s\n%s", got, db.log(t))
	}
	if got := pg(t, linked, sock, "wrong-password", "select 1"); !strings.Contains(got, "password authentication failed") {
		t.Errorf("a wrong password: %s", got)
	}
	if got := get(t, linked, "/pg/write?socket="+url.QueryEscape(sock)); !strings.Contains(got, "read-only file system") {
		t.Errorf("writing into the socket folder: %s", got)
	}
	// Not linked: no socket at all, neither there nor where the database
	// has it.
	for _, s := range []string{sock, dbengine.Postgres.Socket} {
		if got := pg(t, other, s, dbPassword, "select 1"); !strings.Contains(got, "no such file") {
			t.Errorf("an app that is not linked, at %s: %s", s, got)
		}
	}
	// On the server: the folder belongs to the database's range, not to
	// the app user, and nothing but the socket and its lock is there.
	var st syscall.Stat_t
	dir := filepath.Join(socketsRoot, "iso-pg")
	if err := syscall.Stat(dir, &st); err != nil {
		t.Fatal(err)
	}
	// 0755 as the service makes it; the image's entrypoint makes it 3775
	// (its group is the database's own): never writable for others.
	appsUID, _, _ := lookupUID(t, appsUser)
	if int(st.Uid) == appsUID || st.Mode&0o002 != 0 {
		t.Errorf("socket folder: uid %d mode %o", st.Uid, st.Mode&0o7777)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".s.PGSQL.5432") {
			t.Errorf("the socket folder holds %s", e.Name())
		}
	}
	// Server users outside the apps' namespaces cannot reach the
	// database's data.
	for _, who := range []string{"ownpanel", "caddy", "nobody"} {
		if uid, gid, ok := lookupUID(t, who); ok {
			if out := as(t, uid, gid, "read", filepath.Join(dataRoot, "iso-pg", "files", "pgdata", "PG_VERSION")); strings.Contains(out, "READABLE "+filepath.Join(dataRoot, "iso-pg")) {
				t.Errorf("%s reads the database's files: %s", who, out)
			}
		}
	}
	// The database refuses what an app may not ask for.
	if _, err := c.Run(context.Background(), "iso-pg-bad", "v1", apps.Spec{Image: image(t), Port: appPort, Uses: []string{"iso-pg-other"}}); err == nil {
		t.Error("an app may use an app that is no database")
	}
}

func TestDatabaseDumpRestore(t *testing.T) {
	c := client(t)
	db := startDB(t, c, "iso-pg-dump")
	sock := apps.SocketsPath + "/iso-pg-dump"
	app := startUsing(t, c, "iso-pg-dump-app", "iso-pg-dump")
	if got := pg(t, app, sock, dbPassword, "create table kept (x int); insert into kept values (7)"); strings.HasPrefix(got, "ERROR") {
		t.Fatal(got)
	}
	ctx := context.Background()
	rc, err := c.Dump(ctx, "iso-pg-dump")
	if err != nil {
		t.Fatal(err)
	}
	dump, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !bytes.Contains(dump, []byte("CREATE TABLE public.kept")) {
		t.Fatalf("dump (%d bytes): %v", len(dump), err)
	}
	if got := pg(t, app, sock, dbPassword, "drop table kept"); strings.HasPrefix(got, "ERROR") {
		t.Fatal(got)
	}
	if err := c.Restore(ctx, "iso-pg-dump", bytes.NewReader(dump)); err != nil {
		t.Fatal(err)
	}
	if got := pg(t, app, sock, dbPassword, "select x from kept"); got != "ROWS 7" {
		t.Errorf("after the restore: %s", got)
	}
	// The password still works (the dump carries the role's hash), and
	// nothing of the dump is in the service's journal.
	out, _ := exec.Command("journalctl", "-u", "ownpanel-apps", "-u", "ownpanel-apps-runtime", "--since", "-10min", "--no-pager").Output()
	if bytes.Contains(out, []byte("SCRAM-SHA-256$")) || bytes.Contains(out, []byte("CREATE TABLE")) || bytes.Contains(out, []byte(dbPassword)) {
		t.Error("the journal holds content of the dump or the password")
	}
	if _, err := c.Dump(ctx, "iso-pg-dump-app"); err == nil {
		t.Error("a dump of an app that is no database")
	}
	_ = db
}

// A restart of the app service adopts the database and the app with their
// socket mounts; they keep their processes and still connect.
func TestDatabaseAdoptedAfterRestart(t *testing.T) {
	c := client(t)
	db := startDB(t, c, "iso-pg-adopt")
	sock := apps.SocketsPath + "/iso-pg-adopt"
	app := startUsing(t, c, "iso-pg-adopt-app", "iso-pg-adopt")
	if got := pg(t, app, sock, dbPassword, "select 1"); got != "ROWS 1" {
		t.Fatal(got)
	}
	run(t, "systemctl", "restart", "ownpanel-apps")
	c = client(t)
	for _, v := range []*version{db, app} {
		in := v.get(t)
		if in.State != apps.StateRunning || in.StartedAt != v.in.StartedAt || in.Restarts != 0 {
			t.Errorf("%s after the restart: %+v (started %s before)", v.app, in, v.in.StartedAt)
		}
	}
	journal := run(t, "journalctl", "-u", "ownpanel-apps", "--since", "-1min", "--no-pager")
	if strings.Contains(journal, "is not what it should be") {
		t.Errorf("a container was not adopted:\n%s", journal)
	}
	if got := pg(t, app, sock, dbPassword, "select 2"); got != "ROWS 2" {
		t.Errorf("after the restart: %s", got)
	}
}

// TestServicesCannotReachDatabaseSockets: the socket folder of a database
// is traversable for the apps' id ranges, so the services of the server
// that are no app or build must not see the app disk at all (#249). For
// every one of them that runs, the socket and the data mount are looked
// up in its own mount namespace (/proc/<pid>/root, as root: only the
// unit's InaccessiblePaths= can hide them); every installed unit must
// hide the disk, also when it is stopped (ownpaneld during these tests).
func TestServicesCannotReachDatabaseSockets(t *testing.T) {
	c := client(t)
	startDB(t, c, "iso-pg-hidden")
	sock := filepath.Join(socketsRoot, "iso-pg-hidden", dbengine.Postgres.SocketName)
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("the socket on the server: %v", err)
	}
	dataMount := "/var/lib/ownpanel-apps/data"
	for _, unit := range []string{"ownpaneld", "ownpanel-caddy", "ownpanel-mail", "ownpanel-backup"} {
		out, err := exec.Command("systemctl", "show", "-p", "LoadState,MainPID,InaccessiblePaths", unit+".service").Output()
		if err != nil {
			t.Fatalf("systemctl show %s: %v", unit, err)
		}
		props := map[string]string{}
		for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
			k, v, _ := strings.Cut(line, "=")
			props[k] = v
		}
		if props["LoadState"] != "loaded" {
			t.Logf("%s is not installed", unit)
			continue
		}
		if !strings.Contains(props["InaccessiblePaths"], "/var/lib/ownpanel-apps ") && !strings.HasSuffix(props["InaccessiblePaths"], "/var/lib/ownpanel-apps") {
			t.Errorf("%s does not hide the app disk: InaccessiblePaths=%s", unit, props["InaccessiblePaths"])
		}
		pid, _ := strconv.Atoi(props["MainPID"])
		if pid <= 0 {
			t.Logf("%s does not run; only its unit was checked", unit)
			continue
		}
		root := "/proc/" + strconv.Itoa(pid) + "/root"
		for _, p := range []string{sock, filepath.Dir(sock), dataMount + "/sockets", "/var/lib/ownpanel-apps/work"} {
			if _, err := os.Stat(root + p); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s sees %s (%v)", unit, p, err)
			}
		}
	}
}
