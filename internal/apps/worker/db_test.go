package worker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/backup"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

func (f *fakeRuntime) PrepareSocket(_ context.Context, dir string, owner int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.socketOwners == nil {
		f.socketOwners = map[string]int64{}
	}
	f.socketOwners[strings.TrimSuffix(filepath.Base(dir), ".new")] = owner
	return nil
}

func (f *fakeRuntime) Exec(_ context.Context, name, engine, op string, in io.Reader, out io.Writer) (ExecResult, error) {
	f.mu.Lock()
	f.execs = append(f.execs, name+" "+op)
	c := f.containers[name]
	exit, dump, dumpSize, dumpExit := f.readyExit, f.dump, f.dumpSize, f.dumpExit
	f.mu.Unlock()
	if c == nil || !c.running || c.start.Engine != engine {
		return ExecResult{Exit: 125}, nil
	}
	switch op {
	case ExecReady:
		return ExecResult{Exit: exit}, nil
	case ExecDump:
		if dumpSize > 0 {
			// Streamed, not held: a dump beyond its bound is large.
			_, err := io.CopyN(out, zeros{}, dumpSize)
			return ExecResult{Exit: dumpExit}, err
		}
		_, err := out.Write(dump)
		return ExecResult{Exit: dumpExit}, err
	case ExecRestore:
		// Keeps the start of what it reads and discards the rest, so a
		// restore beyond the limit does not fill the memory of the test.
		data, err := io.ReadAll(io.LimitReader(in, 1<<20))
		if err == nil {
			_, err = io.Copy(io.Discard, in)
		}
		if err != nil {
			return ExecResult{}, err
		}
		f.mu.Lock()
		f.restored = data
		f.mu.Unlock()
		return ExecResult{Errors: 1}, nil
	case ExecPassword:
		data, err := io.ReadAll(in)
		if err != nil {
			return ExecResult{}, err
		}
		f.mu.Lock()
		f.passwordInput = string(data)
		f.mu.Unlock()
		return ExecResult{}, nil
	}
	return ExecResult{Exit: 127}, nil
}

func dbSpec() apps.Spec {
	return apps.Spec{Image: testImage, Port: 5432, Engine: "postgres", Secrets: map[string]string{"POSTGRES_PASSWORD": "db-password-1"}}
}

func usesSpec(dbs ...string) apps.Spec {
	s := spec()
	s.Uses = dbs
	return s
}

func TestSpecValidateEngine(t *testing.T) {
	if err := dbSpec().Validate(); err != nil {
		t.Fatal(err)
	}
	if err := usesSpec("db").Validate(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]apps.Spec{}
	s := dbSpec()
	s.Engine = "mysql"
	bad["unknown engine"] = s
	s = dbSpec()
	s.Health = &apps.HealthCheck{Path: "/"}
	bad["health check"] = s
	s = dbSpec()
	s.Uses = []string{"other"}
	bad["uses"] = s
	s = dbSpec()
	s.Secrets = nil
	bad["no password"] = s
	s = dbSpec()
	s.Env = map[string]string{"PGDATA": "/"}
	bad["fixed variable"] = s
	s = dbSpec()
	s.Secrets["PGPASSWORD"] = "other-pass"
	bad["second password"] = s
	bad["uses twice"] = usesSpec("db", "db")
	bad["uses a bad name"] = usesSpec("../db")
	bad["uses too many"] = usesSpec("a", "b", "c", "d", "e", "f", "g", "h", "i")
	for name, s := range bad {
		err := s.Validate()
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "db-password-1") {
			t.Errorf("%s: the message repeats the password", name)
		}
	}
	if apps.ValidVersion(apps.DumpVersion) {
		t.Error("a version may be called dump")
	}
}

// A database gets its socket folder (owned by the engine's user of its
// range, the project of its data), runs as the engine's user with its
// arguments and variables; an app that uses it gets the folder read-only,
// another app nothing.
func TestDatabaseAndLinkedApp(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "shop", "v1", usesSpec("db")); !isStatus(err, statusNotFound) {
		t.Fatalf("using a database that does not exist: %v", err)
	}
	in, err := e.w.RunVersion(ctx, "db", "v1", dbSpec())
	if err != nil || in.State != apps.StateRunning {
		t.Fatalf("%+v %v", in, err)
	}
	if _, err := e.w.RunVersion(ctx, "plain", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.RunVersion(ctx, "shop", "v1", usesSpec("db")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.RunVersion(ctx, "shop", "v2", usesSpec("plain")); !isStatus(err, statusNotFound) {
		t.Errorf("using an app that is no database: %v", err)
	}
	if _, err := e.w.RunVersion(ctx, "db", "v2", spec()); !isStatus(err, statusConflict) {
		t.Errorf("an app version of a database: %v", err)
	}
	if _, err := e.w.RunVersion(ctx, "db", "v2", dbSpec()); !isStatus(err, statusConflict) {
		t.Errorf("a second running version of a database: %v", err)
	}

	e.rt.mu.Lock()
	db := e.rt.containers[containerName("db", "v1")].start
	shop := e.rt.containers[containerName("shop", "v1")].start
	plain := e.rt.containers[containerName("plain", "v1")].start
	owner := e.rt.socketOwners["db"]
	env := e.rt.envSeen[containerName("db", "v1")]
	e.rt.mu.Unlock()
	sock := filepath.Join(work, dirSockets, "db")
	if want := []SocketMount{{Source: sock, Target: dbengine.Postgres.Socket, Write: true}}; db.Engine != "postgres" || !slices.Equal(db.Sockets, want) {
		t.Errorf("database: %+v", db)
	}
	if want := []SocketMount{{Source: sock, Target: "/run/ownpanel/db/db"}}; !slices.Equal(shop.Sockets, want) || shop.Engine != "" {
		t.Errorf("linked app: %+v", shop.Sockets)
	}
	if len(plain.Sockets) != 0 {
		t.Errorf("an app that uses nothing: %+v", plain.Sockets)
	}
	if owner != db.IDBase+dbengine.Postgres.UID {
		t.Errorf("the socket folder went to %d, not %d", owner, db.IDBase+dbengine.Postgres.UID)
	}
	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("socket folder: %v %v", fi, err)
	}
	if p, _ := e.disk().Project(sock + ".new"); p != uint32(projectDataBase)+uint32(e.w.slots["db"]) {
		t.Errorf("socket folder project %d", p)
	}
	for _, want := range []string{"PGDATA=/data/pgdata\n", "POSTGRES_PASSWORD=db-password-1\n", "PGPASSWORD=db-password-1\n", "POSTGRES_INITDB_ARGS=--auth-local=scram-sha-256"} {
		if !strings.Contains(env, want) {
			t.Errorf("the database's variables lack %q", want)
		}
	}
	args := strings.Join(runArgs(db, "/cg", "/s.json"), " ")
	if !strings.Contains(args, "--volume "+sock+":/run/postgresql:rw,nosuid,nodev,noexec,rprivate") || !strings.Contains(args, "--user 999:999") ||
		!strings.HasSuffix(args, " postgres -c listen_addresses= -c unix_socket_directories=/run/postgresql -c unix_socket_permissions=0777") {
		t.Errorf("database args: %s", args)
	}
	args = strings.Join(runArgs(shop, "/cg", "/s.json"), " ")
	if !strings.Contains(args, "--volume "+sock+":/run/ownpanel/db/db:ro,nosuid,nodev,noexec,rprivate") || strings.Contains(args, "--user") {
		t.Errorf("app args: %s", args)
	}

	// The data of a database that is used cannot go; once the app lets
	// go, it goes with its socket folder.
	if err := e.w.RemoveVersion(ctx, "db", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := e.w.RemoveData(ctx, "db"); !isStatus(err, statusConflict) {
		t.Errorf("removing a used database: %v", err)
	}
	if err := e.w.RemoveVersion(ctx, "shop", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := e.w.RemoveData(ctx, "db"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Errorf("the socket folder stayed: %v", err)
	}
}

// The spec hash of an app without databases is what it was before
// databases existed, so an update does not make every container again.
func TestSpecHashWithoutDatabasesUnchanged(t *testing.T) {
	a := spec()
	h := specHash(a, 20000, 1)
	// The hash as it was made before #239.
	old, _ := json.Marshal(struct {
		Image    string
		Port     int
		HostPort int
		IDBase   int64
		Limits   apps.Limits
		Env      map[string]string
		Secrets  map[string]string
	}{a.Image, a.Port, 20000, 1, a.Limits, a.Env, a.Secrets})
	if sum := sha256.Sum256(append([]byte("ownpanel app spec 1\n"), old...)); hex.EncodeToString(sum[:]) != h {
		t.Error("the hash of an app without databases changed")
	}
	b := a
	b.Uses = []string{}
	if specHash(b, 20000, 1) != h {
		t.Error("an empty list of databases changes the hash")
	}
	b.Uses = []string{"db"}
	if specHash(b, 20000, 1) == h {
		t.Error("using a database does not change the hash")
	}
	c := dbSpec()
	d := c
	d.Engine = ""
	if specHash(c, 20000, 1) == specHash(d, 20000, 1) {
		t.Error("the engine does not change the hash")
	}
}

// The readiness of a database is its engine's Ready command.
func TestDatabaseReadiness(t *testing.T) {
	rt := newFakeRuntime()
	rt.readyExit = 2
	e := start(t, t.TempDir(), rt)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "db", "v1", dbSpec()); err != nil {
		t.Fatal(err)
	}
	get := func() apps.Instance {
		in, err := e.w.Get("db", "v1")
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	waitFor(t, "a readiness check", func() bool { return get().HealthFailures > 0 })
	if in := get(); in.Health != apps.HealthStarting {
		t.Fatalf("not ready within its start: %+v", in)
	}
	rt.mu.Lock()
	rt.readyExit = 0
	rt.mu.Unlock()
	e.clock.add(11 * time.Second)
	waitFor(t, "the database to be ready", func() bool { return get().Health == apps.HealthHealthy })
	rt.mu.Lock()
	rt.readyExit = 2
	rt.mu.Unlock()
	e.clock.add(3 * time.Minute)
	for range apps.HealthFailures {
		n := get().HealthFailures
		e.clock.add(11 * time.Second)
		waitFor(t, "another check", func() bool { return get().HealthFailures > n })
	}
	if in := get(); in.Health != apps.HealthUnhealthy || !strings.Contains(in.HealthMessage, "does not accept") {
		t.Errorf("%+v", in)
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if !slices.Contains(rt.execs, containerName("db", "v1")+" "+ExecReady) {
		t.Errorf("execs: %v", rt.execs)
	}
}

// Dump and restore go through the running version, within their bounds;
// apps that are no database are refused.
func TestDumpAndRestore(t *testing.T) {
	rt := newFakeRuntime()
	rt.dump = []byte("-- a dump\n")
	e := start(t, t.TempDir(), rt)
	ctx := context.Background()
	var out bytes.Buffer
	if err := e.w.Dump(ctx, "db", &out); !isStatus(err, statusNotFound) {
		t.Errorf("dump of nothing: %v", err)
	}
	if _, err := e.w.RunVersion(ctx, "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	if err := e.w.Dump(ctx, "shop", &out); !isStatus(err, statusConflict) {
		t.Errorf("dump of an app: %v", err)
	}
	if err := e.w.Restore(ctx, "shop", strings.NewReader("x")); !isStatus(err, statusConflict) {
		t.Errorf("restore into an app: %v", err)
	}
	if _, err := e.w.RunVersion(ctx, "db", "v1", dbSpec()); err != nil {
		t.Fatal(err)
	}
	if err := e.w.Dump(ctx, "db", &out); err != nil || out.String() != "-- a dump\n" {
		t.Fatalf("%q %v", out.String(), err)
	}
	if err := e.w.Restore(ctx, "db", strings.NewReader("select 1;\n")); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	got := string(rt.restored)
	rt.mu.Unlock()
	if got != "select 1;\n" {
		t.Errorf("restored %q", got)
	}
	// Bounded: a dump larger than the data limit is refused, not cut. The
	// smallest limit keeps what goes through small: a few hundred MB under
	// the race detector, on a runner shared with other packages, made
	// the whole CI job swap until its time limit (#264).
	if _, err := e.w.SetDataLimit(ctx, "db", apps.MinDataBytes); err != nil {
		t.Fatal(err)
	}
	e.w.mu.Lock()
	limit := e.w.data["db"].limit
	e.w.mu.Unlock()
	if limit != apps.MinDataBytes {
		t.Fatalf("limit %d", limit)
	}
	err := e.w.Restore(ctx, "db", io.LimitReader(zeros{}, limit+1))
	if !isStatus(err, statusNoSpace) {
		t.Errorf("a restore beyond the limit: %v", err)
	}
	rt.mu.Lock()
	rt.dumpSize = apps.DumpLimit(limit) + 1
	rt.mu.Unlock()
	if err := e.w.Dump(ctx, "db", io.Discard); !isStatus(err, statusNoSpace) {
		t.Errorf("a dump beyond its bound: %v", err)
	}
	// A stopped database has no dump.
	if _, err := e.w.StopVersion(ctx, "db", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := e.w.Dump(ctx, "db", io.Discard); !isStatus(err, statusConflict) {
		t.Errorf("dump of a stopped database: %v", err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// A new version of a database starts only once the old one's container is
// gone.
func TestDatabaseRunsOneVersionAtATime(t *testing.T) {
	have := map[string]Container{containerName("db", "v1"): {}, containerName("dbx", "v1"): {}}
	if !otherContainerOf(have, "db", "v2") || otherContainerOf(have, "db", "v1") || otherContainerOf(have, "other", "v1") {
		t.Error("wrong")
	}
	// "dbx" is another app, not a version of "db" ("ownpanel-app-db_").
	if otherContainerOf(map[string]Container{containerName("dbx", "v1"): {}}, "db", "v1") {
		t.Error("another app counted")
	}
}

// What a database is survives a restart of the service: it is adopted
// again with its socket mounts.
func TestDatabaseStateSurvivesRestart(t *testing.T) {
	work := t.TempDir()
	rt := newFakeRuntime()
	e := start(t, work, rt)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "db", "v1", dbSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.RunVersion(ctx, "shop", "v1", usesSpec("db")); err != nil {
		t.Fatal(err)
	}
	n := rt.startCount()
	e.close()
	e2 := start(t, work, rt)
	waitFor(t, "both running", func() bool {
		a, _ := e2.w.Get("db", "v1")
		b, _ := e2.w.Get("shop", "v1")
		return a.State == apps.StateRunning && b.State == apps.StateRunning
	})
	if rt.startCount() != n {
		t.Errorf("containers were made again: %d → %d", n, rt.startCount())
	}
}

// The panel's client reaches dump and restore over the socket; the routes
// win over a version called "dump".
func TestClientDumpRestore(t *testing.T) {
	rt := newFakeRuntime()
	rt.dump = []byte("-- dump\n")
	e := start(t, t.TempDir(), rt)
	sock := filepath.Join(t.TempDir(), "s.sock")
	if len(sock) > 100 {
		t.Skip("temporary path too long for a socket")
	}
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: e.w.Handler()}
	go srv.Serve(ln)
	defer srv.Close()
	c := apps.NewClient(sock)
	ctx := context.Background()
	if _, err := c.Run(ctx, "db", "v1", dbSpec()); err != nil {
		t.Fatal(err)
	}
	rc, err := c.Dump(ctx, "db")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || string(data) != "-- dump\n" {
		t.Fatalf("%q %v", data, err)
	}
	if err := c.Restore(ctx, "db", strings.NewReader("select 2;")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Run(ctx, "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Dump(ctx, "shop"); err == nil {
		t.Error("dump of an app")
	}
	if _, err := c.Run(ctx, "shop", "dump", spec()); err == nil {
		t.Error("a version called dump")
	}
	if _, err := c.Dump(ctx, "../x"); err == nil {
		t.Error("the client sent an invalid name")
	}

	// A dump that fails after its first bytes went out is cut off: the
	// client reads an error, never a short dump that ends well, and a
	// backup of it has no size entry (it is never restored).
	rt.mu.Lock()
	rt.dump = bytes.Repeat([]byte("x"), 1<<20)
	rt.dumpExit = 1
	rt.mu.Unlock()
	rc, err = c.Dump(ctx, "db")
	if err != nil {
		t.Fatal(err)
	}
	data, err = io.ReadAll(rc)
	rc.Close()
	if err == nil {
		t.Fatalf("a broken-off dump read as whole (%d bytes)", len(data))
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	st, err := backup.WriteDatabases(ctx, tw, backup.DatabaseSource{
		List: func(context.Context) ([]backup.DatabaseInfo, error) {
			return []backup.DatabaseInfo{{Name: "db", Engine: "postgres", Key: "key1"}}, nil
		},
		Dump: c.Dump,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tw.Close()
	if st.Databases != 0 || len(st.Failed) != 1 {
		t.Fatalf("a broken-off dump was backed up as whole: %+v", st)
	}
	if _, err := backup.ReadDump(tar.NewReader(&buf), "db", io.Discard); err == nil {
		t.Fatal("a broken-off dump restores")
	}
}

func (f *fakeRuntime) PrepareTLS(_ context.Context, dir string, owner int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tlsOwners == nil {
		f.tlsOwners = map[string]int64{}
	}
	f.tlsOwners[strings.TrimSuffix(filepath.Base(dir), ".new")] = owner
	return nil
}

func TestSetDatabasePassword(t *testing.T) {
	rt := newFakeRuntime()
	e := start(t, t.TempDir(), rt)
	ctx := context.Background()
	pw := strings.Repeat("Ab3-_", 8)
	if err := e.w.SetPassword(ctx, "db", pw); !isStatus(err, statusNotFound) {
		t.Errorf("password of nothing: %v", err)
	}
	if _, err := e.w.RunVersion(ctx, "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	if err := e.w.SetPassword(ctx, "shop", pw); !isStatus(err, statusConflict) {
		t.Errorf("password of an app: %v", err)
	}
	if _, err := e.w.RunVersion(ctx, "db", "v1", dbSpec()); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"short", pw + "'; drop table x; --", pw + " x", pw + "\\", strings.Repeat("a", 129)} {
		if err := e.w.SetPassword(ctx, "db", bad); !isStatus(err, statusBadRequest) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if err := e.w.SetPassword(ctx, "db", pw); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	got := rt.passwordInput
	rt.mu.Unlock()
	if got != "SET log_statement = 'none';\nSET log_min_error_statement = panic;\nSET log_min_duration_statement = -1;\nALTER ROLE postgres WITH PASSWORD '"+pw+"';\n" {
		t.Errorf("input %q", got)
	}
	// Through the client and the route.
	sock := filepath.Join(t.TempDir(), "s.sock")
	if len(sock) > 100 {
		t.Skip("temporary path too long for a socket")
	}
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: e.w.Handler()}
	go srv.Serve(ln)
	defer srv.Close()
	c := apps.NewClient(sock)
	if err := c.SetDatabasePassword(ctx, "db", "x"); err == nil {
		t.Error("a bad password was taken")
	}
	if err := c.SetDatabasePassword(ctx, "db", pw+"x"); err != nil {
		t.Fatal(err)
	}
}
