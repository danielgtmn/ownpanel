package panel

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/backup"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// dbRunner is an app service with data that also runs databases: it keeps
// the spec of every version and replaces a running one whose spec changes.
type dbRunner struct {
	*dataRunner
	smu       sync.Mutex
	specs     map[string]apps.Spec // app/version → spec
	passwords map[string]string    // app → the password set inside
	dumps     map[string][]byte
	restores  map[string][]byte
	// order records password changes and restores among the calls.
	order []string
	// passwordErr and restoreErr make those calls fail.
	passwordErr, restoreErr error
}

func newDBRunner(d *dataRunner) *dbRunner {
	return &dbRunner{dataRunner: d, specs: map[string]apps.Spec{}, passwords: map[string]string{}, dumps: map[string][]byte{}, restores: map[string][]byte{}}
}

func (r *dbRunner) Run(ctx context.Context, app, version string, spec apps.Spec) (apps.Instance, error) {
	if err := spec.Validate(); err != nil {
		return apps.Instance{}, &apps.Error{Status: 400, Message: err.Error()}
	}
	for _, db := range spec.Uses {
		if !r.runsDatabase(db) {
			return apps.Instance{}, &apps.Error{Status: 400, Message: "there is no database " + db}
		}
	}
	// Like the app service: a version runs only from an image it holds.
	if spec.Engine != "" && !r.keeps(app, version) {
		return apps.Instance{}, &apps.Error{Status: 404, Message: "the app service holds no image " + spec.Image}
	}
	r.smu.Lock()
	old, had := r.specs[app+"/"+version]
	r.specs[app+"/"+version] = spec
	r.smu.Unlock()
	if had && !reflect.DeepEqual(old, spec) {
		r.fakeRunner.mu.Lock()
		delete(r.fakeRunner.instances, app+"/"+version)
		r.fakeRunner.mu.Unlock()
	}
	in, err := r.dataRunner.Run(ctx, app, version, spec)
	if err == nil && spec.Public != nil {
		in.PublicPort = spec.Public.Port
		r.fakeRunner.mu.Lock()
		if p := r.fakeRunner.instances[app+"/"+version]; p != nil {
			p.PublicPort = spec.Public.Port
		}
		r.fakeRunner.mu.Unlock()
	}
	return in, err
}

func (r *dbRunner) runsDatabase(db string) bool {
	r.smu.Lock()
	defer r.smu.Unlock()
	for k, s := range r.specs {
		if strings.HasPrefix(k, db+"/") && s.Engine != "" && r.fakeRunner.running(db, strings.TrimPrefix(k, db+"/")) {
			return true
		}
	}
	return false
}

func (r *dbRunner) spec(app, version string) apps.Spec {
	r.smu.Lock()
	defer r.smu.Unlock()
	return r.specs[app+"/"+version]
}

func (r *dbRunner) SetDatabasePassword(_ context.Context, app, pw string) error {
	r.smu.Lock()
	defer r.smu.Unlock()
	r.order = append(r.order, "password "+app)
	if r.passwordErr != nil {
		return r.passwordErr
	}
	r.passwords[app] = pw
	return nil
}

func (r *dbRunner) Dump(_ context.Context, app string) (io.ReadCloser, error) {
	r.smu.Lock()
	defer r.smu.Unlock()
	return io.NopCloser(strings.NewReader(string(r.dumps[app]))), nil
}

func (r *dbRunner) Restore(_ context.Context, app string, in io.Reader) error {
	b, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	r.smu.Lock()
	defer r.smu.Unlock()
	r.order = append(r.order, "restore "+app)
	if r.restoreErr != nil {
		return r.restoreErr
	}
	r.restores[app] = b
	return nil
}

func (r *dbRunner) Stop(_ context.Context, app, version string) (apps.Instance, error) {
	return r.setDesired(app, version, apps.DesiredStopped, apps.StateStopped, "stop")
}

func (r *dbRunner) Start(_ context.Context, app, version string) (apps.Instance, error) {
	return r.setDesired(app, version, apps.DesiredRunning, apps.StateRunning, "start")
}

func (r *dbRunner) setDesired(app, version, desired, state, what string) (apps.Instance, error) {
	r.fakeRunner.mu.Lock()
	defer r.fakeRunner.mu.Unlock()
	in := r.fakeRunner.instances[app+"/"+version]
	if in == nil {
		return apps.Instance{}, &apps.Error{Status: 404, Message: "unknown version"}
	}
	in.Desired, in.State = desired, state
	r.smu.Lock()
	r.order = append(r.order, what+" "+app)
	r.smu.Unlock()
	return *in, nil
}

func (r *dbRunner) Log(context.Context, string, string, int) (string, error) { return "", nil }

func (r *dbRunner) FollowLog(context.Context, string, string, int, func(at, text string) error) error {
	return nil
}

func dbService(t *testing.T) (*Service, *dbRunner) {
	t.Helper()
	svc, dr := dataService(t)
	r := newDBRunner(dr)
	svc.apps = r
	return svc, r
}

// createDB creates a database and waits until its creation ended.
func createDB(t *testing.T, svc *Service, a Actor, name string) Database {
	t.Helper()
	d, err := svc.CreateDatabase(context.Background(), a, DatabaseInput{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	svc.dbWork.waitCreated(ctx, name)
	return d
}

func liveSpec(t *testing.T, svc *Service, r *dbRunner, site string) apps.Spec {
	t.Helper()
	inst, err := svc.appLiveInstance(context.Background(), site)
	if err != nil || inst == "" {
		t.Fatalf("no live instance: %q %v", inst, err)
	}
	return r.spec(site, inst)
}

func TestDatabaseLifecycle(t *testing.T) {
	svc, r := dbService(t)
	ctx := context.Background()
	addUser(t, svc, "bob", store.RoleMember)

	d := createDB(t, svc, admin, "pg")
	if d.State != store.DatabaseCreating || len(d.Password) != 43 || !strings.Contains(d.Connection.URL, d.Password) {
		t.Fatalf("created: %+v", d)
	}
	pw := d.Password
	got, err := svc.Database(ctx, admin, "pg")
	if err != nil || got.State != store.DatabaseReady || got.Status == nil || !got.Status.Ready || got.Password != "" {
		t.Fatalf("after creating: %+v %v", got, err)
	}
	if got.Connection.Password != "" || strings.Contains(got.Connection.URL, pw) || got.Connection.Host != "/run/ownpanel/db/pg" ||
		got.Connection.URL != "postgresql://postgres@localhost/postgres?host=%2Frun%2Fownpanel%2Fdb%2Fpg" {
		t.Errorf("connection shown: %+v", got.Connection)
	}
	row, _ := svc.store.Database(ctx, "pg")
	spec := r.spec("pg", row.Version)
	if spec.Engine != "postgres" || spec.Secrets["POSTGRES_PASSWORD"] != pw || spec.DataKey != row.ID || spec.Health != nil {
		t.Fatalf("spec %+v", spec)
	}
	if strings.Contains(string(row.Password), pw) {
		t.Error("the password is stored in the clear")
	}
	// Names are shared with sites.
	if _, err := svc.CreateDatabase(ctx, admin, DatabaseInput{Name: "acme"}); KindOf(err) != Conflict {
		t.Errorf("site name: %v", err)
	}
	if _, err := svc.SaveSite(ctx, admin, "pg", nil); KindOf(err) != Conflict {
		t.Errorf("database name for a site: %v", err)
	}
	if _, err := svc.CreateDatabase(ctx, admin, DatabaseInput{Name: "pg"}); KindOf(err) != Conflict {
		t.Errorf("twice: %v", err)
	}
	for _, bad := range []DatabaseInput{{Name: "Bad Name"}, {Name: "x1", Engine: "mysql"}, {Name: "x2", Major: "9"}, {Name: "x3", DataMB: 1}} {
		if _, err := svc.CreateDatabase(ctx, admin, bad); KindOf(err) != Invalid {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	// Others see nothing of it.
	if _, err := svc.Database(ctx, bob, "pg"); KindOf(err) != NotFound {
		t.Errorf("bob: %v", err)
	}
	if list, _ := svc.Databases(ctx, bob); len(list.Databases) != 0 {
		t.Errorf("bob sees %+v", list.Databases)
	}
	if _, err := svc.ResetDatabasePassword(ctx, bob, "pg"); KindOf(err) != NotFound {
		t.Errorf("bob resets: %v", err)
	}
	ro := Actor{UserID: "1", Name: "root", Admin: true, Via: ViaToken, ReadOnly: true}
	if _, err := svc.ResetDatabasePassword(ctx, ro, "pg"); KindOf(err) != Forbidden {
		t.Errorf("read-only token: %v", err)
	}
	if _, err := svc.CreateDatabase(ctx, bob, DatabaseInput{Name: "big", MemoryMB: 1024}); KindOf(err) != Forbidden {
		t.Errorf("bob chooses memory: %v", err)
	}

	// Link it to the app site.
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	before := liveSpec(t, svc, r, "acme")
	if len(before.Uses) != 0 {
		t.Fatalf("uses before linking: %v", before.Uses)
	}
	if _, err := svc.LinkDatabase(ctx, bob, "pg", "acme", nil); KindOf(err) != NotFound {
		t.Errorf("bob links: %v", err)
	}
	if _, err := svc.LinkDatabase(ctx, admin, "pg", "acme", map[string]string{"PGHOST": "socket"}); KindOf(err) != Invalid {
		t.Errorf("unknown field: %v", err)
	}
	if _, err := svc.LinkDatabase(ctx, admin, "pg", "acme", map[string]string{"PATH": "url"}); KindOf(err) != Invalid {
		t.Errorf("kept name: %v", err)
	}
	linked, err := svc.LinkDatabase(ctx, admin, "pg", "acme", map[string]string{"DATABASE_URL": "url", "PGHOST": "host", "PGPASSWORD": "password"})
	if err != nil {
		t.Fatal(err)
	}
	if len(linked.Links) != 1 || linked.Links[0].Site != "acme" || linked.Links[0].Vars["PGHOST"] != "host" {
		t.Fatalf("links %+v", linked.Links)
	}
	after := liveSpec(t, svc, r, "acme")
	if !slices.Equal(after.Uses, []string{"pg"}) || after.Secrets["PGPASSWORD"] != pw || !strings.Contains(after.Secrets["DATABASE_URL"], pw) ||
		after.Env["PGHOST"] != "/run/ownpanel/db/pg" {
		t.Fatalf("linked spec: %+v", after)
	}
	site, _ := svc.Site(ctx, admin, "acme")
	var shown []AppVariable
	for _, v := range site.App.Variables {
		if v.Database == "pg" {
			shown = append(shown, v)
		}
	}
	if len(shown) != 3 || shown[0].Name != "DATABASE_URL" || shown[0].Value != "" || !shown[0].Secret || shown[1].Value != "/run/ownpanel/db/pg" {
		t.Errorf("variables shown: %+v", shown)
	}
	// The link's names are its own.
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "DATABASE_URL", Value: ptr("x")}}); KindOf(err) != Invalid {
		t.Errorf("hand-set linked variable: %v", err)
	}
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "MODE", Value: ptr("prod")}}); err != nil {
		t.Fatal(err)
	}
	if sp := liveSpec(t, svc, r, "acme"); sp.Env["MODE"] != "prod" || !slices.Equal(sp.Uses, []string{"pg"}) {
		t.Errorf("variables changed, link kept: %+v", sp)
	}
	if _, err := svc.LinkDatabase(ctx, admin, "pg", "acme", nil); KindOf(err) != Conflict {
		t.Errorf("twice: %v", err)
	}

	// A new password goes into the database and to the linked app.
	reset, err := svc.ResetDatabasePassword(ctx, admin, "pg")
	if err != nil {
		t.Fatal(err)
	}
	if reset.Password == "" || reset.Password == pw || len(reset.Problems) != 0 {
		t.Fatalf("reset: %q %v", reset.Password, reset.Problems)
	}
	r.smu.Lock()
	inside := r.passwords["pg"]
	r.smu.Unlock()
	if inside != reset.Password {
		t.Errorf("inside %q", inside)
	}
	if sp := r.spec("pg", row.Version); sp.Secrets["POSTGRES_PASSWORD"] != reset.Password {
		t.Error("the database does not run with the new password")
	}
	if sp := liveSpec(t, svc, r, "acme"); sp.Secrets["PGPASSWORD"] != reset.Password || !strings.Contains(sp.Secrets["DATABASE_URL"], reset.Password) {
		t.Errorf("the app runs with the old password: %+v", sp)
	}
	acts, _ := svc.store.Activities(ctx, 200)
	for _, e := range acts {
		if strings.Contains(e.Detail, reset.Password) || strings.Contains(e.Detail, pw) {
			t.Errorf("activity has a password: %+v", e)
		}
	}

	// Deleting asks twice.
	if err := svc.DeleteDatabase(ctx, admin, "pg", DeleteDatabaseInput{}); KindOf(err) != Invalid {
		t.Errorf("without delete_data: %v", err)
	}
	err = svc.DeleteDatabase(ctx, admin, "pg", DeleteDatabaseInput{DeleteData: true})
	var pe *Error
	if KindOf(err) != Conflict || !asError(err, &pe) || pe.Code != DatabaseCodeLinked {
		t.Errorf("linked: %v", err)
	}
	if err := svc.DeleteDatabase(ctx, admin, "pg", DeleteDatabaseInput{DeleteData: true, Unlink: true}); err != nil {
		t.Fatal(err)
	}
	if sp := liveSpec(t, svc, r, "acme"); len(sp.Uses) != 0 || sp.Secrets["DATABASE_URL"] != "" || sp.Env["MODE"] != "prod" {
		t.Errorf("still linked: %+v", sp)
	}
	if _, err := svc.Database(ctx, admin, "pg"); KindOf(err) != NotFound {
		t.Errorf("still there: %v", err)
	}
	r.dmu.Lock()
	removed := slices.Contains(r.removed, "pg")
	r.dmu.Unlock()
	if !removed || r.keeps("pg", row.Version) {
		t.Error("the database's data or image is still there")
	}
	// The name is free again, for a site too.
	if _, err := svc.SaveSite(ctx, admin, "pg", nil); err != nil {
		t.Error(err)
	}
}

func asError(err error, target **Error) bool {
	e, ok := err.(*Error)
	if ok {
		*target = e
	}
	return ok
}

// The reconcile loop runs a database the app service lost, and never
// takes a database for an app whose site is gone.
func TestDatabaseReconcile(t *testing.T) {
	svc, r := dbService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	row, _ := svc.store.Database(ctx, "pg")
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	r.dmu.Lock()
	removed := slices.Contains(r.removed, "pg")
	r.dmu.Unlock()
	if !r.running("pg", row.Version) || !r.keeps("pg", row.Version) || removed {
		t.Fatal("the reconcile loop removed the database")
	}
	// The app service lost it.
	r.fakeRunner.mu.Lock()
	delete(r.fakeRunner.instances, "pg/"+row.Version)
	r.fakeRunner.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.running("pg", row.Version) {
		t.Fatal("not run again")
	}
	// A linked app runs again after the database.
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LinkDatabase(ctx, admin, "pg", "acme", nil); err != nil {
		t.Fatal(err)
	}
	inst, _ := svc.appLiveInstance(ctx, "acme")
	r.fakeRunner.mu.Lock()
	r.fakeRunner.instances = map[string]*apps.Instance{}
	r.fakeRunner.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.running("pg", row.Version) || !r.running("acme", inst) {
		t.Fatal("not both run again")
	}
	if sp := r.spec("acme", inst); !slices.Equal(sp.Uses, []string{"pg"}) {
		t.Errorf("app runs without its database: %+v", sp)
	}
	// Deleting the site takes its links along.
	if err := svc.DeleteSite(ctx, admin, "acme"); err != nil {
		t.Fatal(err)
	}
	if d, _ := svc.Database(ctx, admin, "pg"); len(d.Links) != 0 {
		t.Errorf("links of a deleted site: %+v", d.Links)
	}
	if err := svc.DeleteDatabase(ctx, admin, "pg", DeleteDatabaseInput{DeleteData: true}); err != nil {
		t.Fatal(err)
	}
}

// A database's owner sees and changes it; tokens limited to sites see it
// only by name and never create or delete one.
func TestDatabasePermissions(t *testing.T) {
	svc, _ := dbService(t)
	ctx := context.Background()
	addUser(t, svc, "bob", store.RoleMember)
	createDB(t, svc, bob, "bobs")
	if d, err := svc.Database(ctx, bob, "bobs"); err != nil || !d.CanChange || d.CanSetLimits {
		t.Fatalf("%+v %v", d, err)
	}
	if d, err := svc.Database(ctx, admin, "bobs"); err != nil || d.Owner != "bob" {
		t.Fatalf("admin: %+v %v", d, err)
	}
	limited := Actor{UserID: "2", Name: "bob", Via: ViaToken, Sites: []string{"other"}}
	if _, err := svc.Database(ctx, limited, "bobs"); KindOf(err) != NotFound {
		t.Errorf("limited token: %v", err)
	}
	named := Actor{UserID: "2", Name: "bob", Via: ViaToken, Sites: []string{"bobs"}}
	if _, err := svc.Database(ctx, named, "bobs"); err != nil {
		t.Errorf("token naming it: %v", err)
	}
	if err := svc.DeleteDatabase(ctx, named, "bobs", DeleteDatabaseInput{DeleteData: true}); KindOf(err) != Forbidden {
		t.Errorf("limited token deletes: %v", err)
	}
	if _, err := svc.CreateDatabase(ctx, named, DatabaseInput{Name: "x"}); KindOf(err) != Forbidden {
		t.Errorf("limited token creates: %v", err)
	}
	mem := int64(256)
	if _, err := svc.SetDatabaseLimits(ctx, bob, "bobs", DatabaseLimitsInput{MemoryMB: &mem}); KindOf(err) != Forbidden {
		t.Errorf("bob sets limits: %v", err)
	}
	if d, err := svc.SetDatabaseLimits(ctx, admin, "bobs", DatabaseLimitsInput{MemoryMB: &mem}); err != nil || d.MemoryBytes != 0 && d.MemoryBytes != 256<<20 {
		t.Errorf("admin sets limits: %+v %v", d, err)
	}
	// bob cannot link bob's database to the admin's site.
	if _, err := svc.LinkDatabase(ctx, bob, "bobs", "acme", nil); KindOf(err) != NotFound {
		t.Errorf("link to a site bob does not see: %v", err)
	}
	// A user who owns databases is not deleted.
	users, _ := svc.store.Users(ctx)
	for _, u := range users {
		if u.Name == "bob" {
			if err := svc.store.DeleteUser(ctx, u.ID, ""); err == nil {
				t.Error("deleted a user who owns a database")
			}
		}
	}
	if err := svc.DeleteDatabase(ctx, bob, "bobs", DeleteDatabaseInput{DeleteData: true}); err != nil {
		t.Fatal(err)
	}
}

// dbTargets are fake backup targets that hold dumps of databases.
type dbTargets struct {
	*fakeTargets
	rows    []BackupDatabaseRow
	streams map[string][]byte // backup → the part's entries
}

func (d *dbTargets) DatabaseBackups(_ context.Context, c target.Config, key, name, backupID string) (BackupDatabaseScan, error) {
	var out BackupDatabaseScan
	for _, r := range d.rows {
		if backupID == "" || r.Snapshot == backupID {
			out.Backups = append(out.Backups, r)
		}
	}
	return out, nil
}

func (d *dbTargets) RestoreDatabase(_ context.Context, c target.Config, key, backupID, name string, w io.Writer) error {
	s, ok := d.streams[backupID]
	if !ok {
		return &worker.TargetError{Code: worker.CodeNotFound, Msg: "not in the backup"}
	}
	_, err := w.Write(s)
	return err
}

// dumpEntries is a database's part as a backup holds it.
func dumpEntries(t *testing.T, name, key, dump string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	src := backup.DatabaseSource{
		List: func(context.Context) ([]backup.DatabaseInfo, error) {
			return []backup.DatabaseInfo{{Name: name, Engine: "postgres", Key: key}}, nil
		},
		Dump: func(context.Context, string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(dump)), nil
		},
	}
	if _, err := backup.WriteDatabases(context.Background(), tw, src, nil); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	return buf.Bytes()
}

// Restoring a database stops its linked apps, reads the dump into it and
// starts them again; dumps of another database of the name are refused.
func TestRestoreDatabase(t *testing.T) {
	svc, r := dbService(t)
	ctx := context.Background()
	dt := &dbTargets{fakeTargets: &fakeTargets{places: map[string]fakePlace{}}, streams: map[string][]byte{}}
	svc.backups = newBackups(BackupConfig{Dir: t.TempDir(), Targets: dt})
	added, err := svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "Box", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	createDB(t, svc, admin, "pg")
	row, _ := svc.store.Database(ctx, "pg")
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LinkDatabase(ctx, admin, "pg", "acme", nil); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	const mine, other = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	dt.rows = []BackupDatabaseRow{
		{Snapshot: mine, SnapshotTime: later, Bytes: 9, Engine: "postgres", Key: row.ID},
		{Snapshot: other, SnapshotTime: later, Bytes: 9, Engine: "postgres", Key: "someone-else"},
	}
	dt.streams[mine] = dumpEntries(t, "pg", row.ID, "-- mine\n\n")
	list, err := svc.DatabaseBackupList(ctx, admin, "pg")
	if err != nil || len(list.Backups) != 1 || list.Backups[0].Backup != mine {
		t.Fatalf("%+v %v", list, err)
	}
	if _, err := svc.RestoreDatabase(ctx, admin, "pg", RestoreDatabaseInput{Target: added.Target.ID, Backup: other}); KindOf(err) != NotFound {
		t.Errorf("another database's dump: %v", err)
	}
	r.smu.Lock()
	r.order = nil
	r.smu.Unlock()
	if _, err := svc.RestoreDatabase(ctx, admin, "pg", RestoreDatabaseInput{Target: added.Target.ID, Backup: mine}); err != nil {
		t.Fatal(err)
	}
	r.smu.Lock()
	got := string(r.restores["pg"])
	order := slices.Clone(r.order)
	r.smu.Unlock()
	if got != "-- mine\n\n" || !slices.Equal(order, []string{"stop acme", "restore pg", "password pg", "start acme"}) {
		t.Errorf("restored %q %v", got, order)
	}
	inst, _ := svc.appLiveInstance(ctx, "acme")
	if !r.running("acme", inst) {
		t.Error("the linked app does not run again")
	}
	// The current password is set again (a dump carries the one it had).
	pw, _ := svc.openDatabasePassword(row.Password)
	r.smu.Lock()
	inside := r.passwords["pg"]
	r.smu.Unlock()
	if inside != pw {
		t.Error("the restored database keeps the password of the dump")
	}
}

// The app service lost the image of a ready database (its state was lost,
// or the server was restored onto another machine): the reconcile loop
// fetches it again and runs the database with the same id, so its data and
// backups stay its own.
func TestDatabaseImageLost(t *testing.T) {
	svc, r := dbService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	row, _ := svc.store.Database(ctx, "pg")
	r.fakeRunner.mu.Lock()
	r.fakeRunner.instances = map[string]*apps.Instance{}
	r.fakeRunner.kept = map[string]string{}
	r.fakeRunner.mu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	svc.dbWork.waitCreated(wctx, "pg")
	got, err := svc.store.Database(ctx, "pg")
	if err != nil || got.ID != row.ID || got.State != store.DatabaseReady || got.Image == "" {
		t.Fatalf("%+v %v", got, err)
	}
	if !r.running("pg", row.Version) || !r.keeps("pg", row.Version) || r.spec("pg", row.Version).DataKey != row.ID {
		t.Fatal("the database does not run again with its own data")
	}
}

// A password reset that fails inside the database leaves the stored
// password as it was (no login is needed to take the change back); one
// while a restore runs is refused.
func TestResetDatabasePasswordFails(t *testing.T) {
	svc, r := dbService(t)
	ctx := context.Background()
	created := createDB(t, svc, admin, "pg")
	r.smu.Lock()
	r.passwordErr = &apps.Error{Status: 409, Message: "changing the password of pg failed (exit code 2, 1 errors)"}
	r.smu.Unlock()
	if _, err := svc.ResetDatabasePassword(ctx, admin, "pg"); KindOf(err) != Conflict || !strings.Contains(errorMessage(err), "nothing was changed") {
		t.Fatalf("%v", err)
	}
	row, _ := svc.store.Database(ctx, "pg")
	if pw, err := svc.openDatabasePassword(row.Password); err != nil || pw != created.Password {
		t.Fatal("the stored password changed although the database kept the old one")
	}
	r.smu.Lock()
	r.passwordErr = nil
	r.smu.Unlock()
	svc.siteJobs.start(databaseRestoreJob("pg"))
	if _, err := svc.ResetDatabasePassword(ctx, admin, "pg"); KindOf(err) != Conflict {
		t.Errorf("reset during a restore: %v", err)
	}
	svc.siteJobs.done(databaseRestoreJob("pg"))
	if _, err := svc.ResetDatabasePassword(ctx, admin, "pg"); err != nil {
		t.Fatal(err)
	}
}

// A link made while a new password is set gives the app the new one: it
// reads the password under the database's lock.
func TestLinkDatabaseReadsPasswordUnderLock(t *testing.T) {
	svc, r := dbService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	unlock := svc.appLock("pg")
	done := make(chan error, 1)
	go func() {
		_, err := svc.LinkDatabase(ctx, admin, "pg", "acme", map[string]string{"PGPASSWORD": "password"})
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	// A reset in flight stores the new password under the lock.
	const newPW = "new-password-0123456789-abcdefghijkl"
	sealed, _ := svc.sealDatabasePassword(newPW)
	if _, err := svc.store.UpdateDatabase(ctx, "pg", store.DatabaseChange{Password: sealed}); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if sp := liveSpec(t, svc, r, "acme"); sp.Secrets["PGPASSWORD"] != newPW {
		t.Errorf("the link gives the old password")
	}
}

// A creation whose database was deleted (and made again with the same
// name) meanwhile neither runs nor changes the new one.
func TestCreateDatabaseDeletedMeanwhile(t *testing.T) {
	svc, r := dbService(t)
	ctx := context.Background()
	unlock := svc.appLock("pg")
	if _, err := svc.CreateDatabase(ctx, admin, DatabaseInput{Name: "pg"}); err != nil {
		unlock()
		t.Fatal(err)
	}
	old, _ := svc.store.Database(ctx, "pg")
	// The creation fetched the image and waits for the lock to run it.
	deadline := time.Now().Add(10 * time.Second)
	for {
		d, _ := svc.store.Database(ctx, "pg")
		if d.Image != "" {
			break
		}
		if time.Now().After(deadline) {
			unlock()
			t.Fatal("the image was not fetched")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := svc.store.DeleteDatabase(ctx, "pg"); err != nil {
		unlock()
		t.Fatal(err)
	}
	cur, err := svc.store.CreateDatabase(ctx, store.Database{Name: "pg", OwnerID: old.OwnerID, Engine: old.Engine, Major: old.Major,
		Version: old.Version, Password: old.Password})
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	svc.dbWork.waitCreated(wctx, "pg")
	got, _ := svc.store.Database(ctx, "pg")
	if got.ID != cur.ID || got.State != store.DatabaseCreating || got.Image != "" {
		t.Fatalf("the old creation changed the new database: %+v", got)
	}
	r.dmu.Lock()
	runs := slices.Clone(r.runs)
	r.dmu.Unlock()
	for _, run := range runs {
		if strings.HasSuffix(run, " "+old.ID) {
			t.Fatalf("the deleted database was run: %v", runs)
		}
	}
}

// A restore that fails still sets the current password again, and a
// password that cannot be set again is told, never only logged.
func TestRestoreDatabasePasswordProblems(t *testing.T) {
	svc, r := dbService(t)
	ctx := context.Background()
	dt := &dbTargets{fakeTargets: &fakeTargets{places: map[string]fakePlace{}}, streams: map[string][]byte{}}
	svc.backups = newBackups(BackupConfig{Dir: t.TempDir(), Targets: dt})
	added, err := svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "Box", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	createDB(t, svc, admin, "pg")
	row, _ := svc.store.Database(ctx, "pg")
	const snap = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	dt.rows = []BackupDatabaseRow{{Snapshot: snap, SnapshotTime: time.Now().Add(time.Hour), Bytes: 9, Engine: "postgres", Key: row.ID}}
	dt.streams[snap] = dumpEntries(t, "pg", row.ID, "-- mine\n\n")
	in := RestoreDatabaseInput{Target: added.Target.ID, Backup: snap}

	// The restore fails: the password is set again all the same.
	r.smu.Lock()
	r.restoreErr = &apps.Error{Status: 400, Message: "restoring the dump into pg failed (exit code 3, 2 errors)"}
	r.order = nil
	r.smu.Unlock()
	if _, err := svc.RestoreDatabase(ctx, admin, "pg", in); err == nil || strings.Contains(errorMessage(err), "password") {
		t.Fatalf("%v", err)
	}
	r.smu.Lock()
	order := slices.Clone(r.order)
	r.smu.Unlock()
	if !slices.Equal(order, []string{"restore pg", "password pg"}) {
		t.Errorf("order %v", order)
	}
	// It cannot be set: the failed restore says so.
	r.smu.Lock()
	r.passwordErr = &apps.Error{Status: 409, Message: "changing the password of pg failed"}
	r.smu.Unlock()
	if _, err := svc.RestoreDatabase(ctx, admin, "pg", in); err == nil || !strings.Contains(errorMessage(err), "reset the password") {
		t.Fatalf("%v", err)
	}
	// The restore works, the password does not: it is a problem shown.
	r.smu.Lock()
	r.restoreErr = nil
	r.smu.Unlock()
	view, err := svc.RestoreDatabase(ctx, admin, "pg", in)
	if err != nil || len(view.Problems) != 1 || !strings.Contains(view.Problems[0], "reset the password") {
		t.Fatalf("%+v %v", view.Problems, err)
	}
}

// Deleting a database names only the linked sites the person sees.
func TestDeleteDatabaseNamesVisibleSitesOnly(t *testing.T) {
	svc, _ := dbService(t)
	ctx := context.Background()
	addUser(t, svc, "bob", store.RoleMember)
	createDB(t, svc, bob, "bobs")
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LinkDatabase(ctx, admin, "bobs", "acme", nil); err != nil {
		t.Fatal(err)
	}
	err := svc.DeleteDatabase(ctx, bob, "bobs", DeleteDatabaseInput{DeleteData: true})
	if KindOf(err) != Conflict || strings.Contains(errorMessage(err), "acme") || !strings.Contains(errorMessage(err), "1 app is linked") {
		t.Fatalf("bob: %v", err)
	}
	err = svc.DeleteDatabase(ctx, admin, "bobs", DeleteDatabaseInput{DeleteData: true})
	if KindOf(err) != Conflict || !strings.Contains(errorMessage(err), "acme is linked") {
		t.Fatalf("admin: %v", err)
	}
}

func TestLinkedAppsText(t *testing.T) {
	for _, c := range []struct {
		names  []string
		others int
		want   string
	}{
		{[]string{"shop"}, 0, "shop is"},
		{[]string{"shop", "blog"}, 0, "shop and blog are"},
		{[]string{"shop", "blog"}, 1, "shop, blog and 1 other app are"},
		{nil, 1, "1 app is"},
		{nil, 3, "3 apps are"},
		{[]string{"shop"}, 2, "shop and 2 other apps are"},
	} {
		if got := linkedAppsText(c.names, c.others); got != c.want {
			t.Errorf("%v %d: %q", c.names, c.others, got)
		}
	}
}
