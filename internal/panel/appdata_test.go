package panel

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/panzerschrank"
)

// dataRunner is the fake app service with the apps' data.
type dataRunner struct {
	*fakeRunner
	dmu      sync.Mutex
	data     map[string]apps.Data
	keys     map[string]string // app → key of the last Run
	runs     []string          // "version key" of every Run
	restored map[string][]byte // app → the stream restored
	removed  []string
}

func newDataRunner(r *fakeRunner) *dataRunner {
	return &dataRunner{fakeRunner: r, data: map[string]apps.Data{}, keys: map[string]string{}, restored: map[string][]byte{}}
}

func (d *dataRunner) Run(ctx context.Context, app, version string, spec apps.Spec) (apps.Instance, error) {
	d.dmu.Lock()
	d.keys[app] = spec.DataKey
	d.runs = append(d.runs, version+" "+spec.DataKey)
	if _, ok := d.data[app]; !ok {
		d.data[app] = apps.Data{App: app, Key: spec.DataKey, LimitBytes: 1 << 30, UsedBytes: 5 << 20, State: apps.DataReady}
	}
	d.dmu.Unlock()
	return d.fakeRunner.Run(ctx, app, version, spec)
}

func (d *dataRunner) Status(ctx context.Context) (apps.Status, error) {
	st, err := d.fakeRunner.Status(ctx)
	st.DataBytes, st.DataAssignedBytes = 4<<30, 1<<30
	return st, err
}

func (d *dataRunner) DataList(context.Context) ([]apps.Data, error) {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	var out []apps.Data
	for _, v := range d.data {
		out = append(out, v)
	}
	return out, nil
}

func (d *dataRunner) Data(_ context.Context, app string) (apps.Data, error) {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	v, ok := d.data[app]
	if !ok {
		return apps.Data{}, &apps.Error{Status: 404, Message: "no data"}
	}
	return v, nil
}

func (d *dataRunner) SetDataLimit(_ context.Context, app string, bytes int64) (apps.Data, error) {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	v := d.data[app]
	if bytes > 3<<30 {
		return apps.Data{}, &apps.Error{Status: 507, Message: "the room for the data of apps has 3072 MB left for this app"}
	}
	v.LimitBytes = bytes
	d.data[app] = v
	return v, nil
}

func (d *dataRunner) RemoveData(_ context.Context, app string) error {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	d.removed = append(d.removed, app)
	delete(d.data, app)
	return nil
}

func (d *dataRunner) RestoreData(_ context.Context, app string, r io.Reader) (apps.Data, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return apps.Data{}, &apps.Error{Status: 400, Message: "the data is not readable: " + err.Error()}
	}
	d.dmu.Lock()
	defer d.dmu.Unlock()
	d.restored[app] = b
	return d.data[app], nil
}

func dataService(t *testing.T) (*Service, *dataRunner) {
	t.Helper()
	svc, runner, _ := appSiteService(t)
	dr := newDataRunner(runner)
	svc.apps = dr
	if svc.secrets == nil {
		key := make([]byte, panzerschrank.KeySize)
		rand.Read(key)
		box, err := panzerschrank.New(key)
		if err != nil {
			t.Fatal(err)
		}
		svc.secrets = box
	}
	return svc, dr
}

// Every version of an app site runs with the key of the site's data; the
// data is shown to whoever sees the site, its limit changed by admins
// only, and it goes with the site.
func TestAppData(t *testing.T) {
	svc, dr := dataService(t)
	ctx := context.Background()
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	set, err := svc.store.SiteApp(ctx, "acme")
	if err != nil || set.ID == "" {
		t.Fatalf("%+v %v", set, err)
	}
	dr.dmu.Lock()
	key := dr.keys["acme"]
	dr.dmu.Unlock()
	if key != set.ID {
		t.Errorf("run with key %q, want %q", key, set.ID)
	}

	// A settings copy (#144, "<version>-s<n>") runs with the same data.
	val := "1"
	if _, err := svc.SetSiteAppVariables(ctx, admin, "acme", []AppVariableInput{{Name: "MODE", Value: &val}}); err != nil {
		t.Fatal(err)
	}
	dr.dmu.Lock()
	runs := slices.Clone(dr.runs)
	dr.dmu.Unlock()
	copied := false
	for _, r := range runs {
		v, k, _ := strings.Cut(r, " ")
		if k != set.ID {
			t.Errorf("run %s with key %q", v, k)
		}
		copied = copied || strings.Contains(v, "-s")
	}
	if !copied {
		t.Errorf("no settings copy ran: %v", runs)
	}
	d, err := svc.SiteAppData(ctx, admin, "acme")
	if err != nil || d.State != apps.DataReady || d.LimitBytes != 1<<30 || !d.CanSetLimit || d.MaxLimitBytes != 4<<30 || d.Path != "/data" || d.CanRestore {
		t.Fatalf("%+v %v", d, err)
	}
	// Another member sees nothing; a read-only token sees, but changes
	// nothing.
	bob := addUser(t, svc, "bob", store.RoleMember)
	bobActor := Actor{UserID: bob.ID, Name: "bob", Via: ViaSession}
	if _, err := svc.SiteAppData(ctx, bobActor, "acme"); KindOf(err) != NotFound {
		t.Errorf("other member: %v", err)
	}
	ro := Actor{UserID: admin.UserID, Name: "root", Admin: true, ReadOnly: true, Via: ViaToken}
	if d, err := svc.SiteAppData(ctx, ro, "acme"); err != nil || d.CanSetLimit || d.CanRestore {
		t.Errorf("read-only: %+v %v", d, err)
	}
	if _, err := svc.SetSiteAppDataLimit(ctx, ro, "acme", 2<<30); KindOf(err) != Forbidden {
		t.Errorf("read-only sets the limit: %v", err)
	}
	limited := Actor{UserID: admin.UserID, Name: "root", Admin: true, Sites: []string{"acme"}, Via: ViaToken}
	if _, err := svc.SetSiteAppDataLimit(ctx, limited, "acme", 2<<30); KindOf(err) != Forbidden {
		t.Errorf("a token limited to the site sets the limit: %v", err)
	}
	for limit, kind := range map[int64]Kind{1 << 20: Invalid, 5 << 30: Invalid} {
		if _, err := svc.SetSiteAppDataLimit(ctx, admin, "acme", limit); KindOf(err) != kind {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
	if d, err := svc.SetSiteAppDataLimit(ctx, admin, "acme", 2<<30); err != nil || d.LimitBytes != 2<<30 {
		t.Fatalf("%+v %v", d, err)
	}
	if acts := activities(t, svc, "site.app-data-limit"); len(acts) != 1 || acts[0].Detail != "2048 MB" {
		t.Errorf("activity %+v", acts)
	}
	// A site of files has no data.
	if _, err := svc.SaveSite(ctx, admin, "files", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SiteAppData(ctx, admin, "files"); KindOf(err) != NotFound {
		t.Errorf("site of files: %v", err)
	}

	// Deleting the site removes its data.
	if err := svc.DeleteSite(ctx, admin, "acme"); err != nil {
		t.Fatal(err)
	}
	dr.dmu.Lock()
	removed := slices.Clone(dr.removed)
	dr.dmu.Unlock()
	if !slices.Contains(removed, "acme") {
		t.Errorf("removed %v", removed)
	}
}

// The reconcile loop removes data whose site is gone or that belongs to
// an earlier site of the same name, and keeps the rest (also data without
// a key, from before keys existed).
func TestReconcileAppData(t *testing.T) {
	svc, dr := dataService(t)
	ctx := context.Background()
	set, _ := svc.store.SiteApp(ctx, "acme")
	if _, err := svc.CreateAppSite(ctx, admin, "blog", nil, AppSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateAppSite(ctx, admin, "shop", nil, AppSettings{}); err != nil {
		t.Fatal(err)
	}
	dr.dmu.Lock()
	dr.data["acme"] = apps.Data{App: "acme", Key: set.ID}
	dr.data["blog"] = apps.Data{App: "blog", Key: "oldkey"}
	dr.data["shop"] = apps.Data{App: "shop"}
	dr.data["gone"] = apps.Data{App: "gone", Key: "k"}
	dr.data["back"] = apps.Data{App: "back", Key: "k", State: apps.DataRestoring}
	dr.dmu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	dr.dmu.Lock()
	removed := slices.Clone(dr.removed)
	dr.dmu.Unlock()
	slices.Sort(removed)
	if !slices.Equal(removed, []string{"blog", "gone"}) {
		t.Errorf("removed %v", removed)
	}
}

// dataTargets are fake backup targets that also hold apps' data.
type dataTargets struct {
	*fakeTargets
	streams map[string][]byte // backup → stream
}

func (d *dataTargets) AppDataBackups(_ context.Context, c target.Config, key, app string) (BackupAppDataScan, error) {
	return BackupAppDataScan{Backups: []BackupAppDataRow{
		{Snapshot: "20990101T030000Z-0001", SnapshotTime: time.Now().Add(time.Hour), Files: 2, Bytes: 10},
		{Snapshot: "20990102T030000Z-0002", SnapshotTime: time.Now().Add(2 * time.Hour), Files: 3, Bytes: 20},
		// Before the site existed: of an earlier site of the name.
		{Snapshot: "20000101T030000Z-0003", SnapshotTime: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), Files: 1, Bytes: 1},
		{Snapshot: "bad id/x", SnapshotTime: time.Now(), Files: 1, Bytes: 1},
	}}, nil
}

func (d *dataTargets) RestoreAppData(_ context.Context, c target.Config, key, backup, app string, w io.Writer) error {
	s, ok := d.streams[backup]
	if !ok {
		return &worker.TargetError{Code: worker.CodeNotFound, Msg: "the data of this app is not in the backup"}
	}
	_, err := w.Write(s)
	return err
}

// appStream is an app's data stream (format 1) with entries below files/
// and the key key ("" for none).
func appStream(app, key string, entries ...*tar.Header) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	top := "app-data/" + app
	tw.WriteHeader(&tar.Header{Name: top + "/", Typeflag: tar.TypeDir, Mode: 0o700})
	tw.WriteHeader(&tar.Header{Name: top + "/files/", Typeflag: tar.TypeDir, Mode: 0o777})
	for _, h := range entries {
		h.Name = top + "/files/" + h.Name
		tw.WriteHeader(h)
	}
	tw.WriteHeader(&tar.Header{Name: top + "/format-1", Typeflag: tar.TypeReg, Mode: 0o600})
	if key != "" {
		tw.WriteHeader(&tar.Header{Name: top + "/key-" + key, Typeflag: tar.TypeReg, Mode: 0o600})
	}
	tw.WriteHeader(&tar.Header{Name: apps.DataOwnersName(app), Typeflag: tar.TypeReg, Mode: 0o600})
	tw.Close()
	return b.Bytes()
}

func TestRestoreAppData(t *testing.T) {
	svc, dr := dataService(t)
	ctx := context.Background()
	key := make([]byte, panzerschrank.KeySize)
	rand.Read(key)
	box, err := panzerschrank.New(key)
	if err != nil {
		t.Fatal(err)
	}
	svc.secrets = box
	dt := &dataTargets{fakeTargets: &fakeTargets{places: map[string]fakePlace{}}, streams: map[string][]byte{
		"20990102T030000Z-0002": appStream("acme", "", &tar.Header{Name: "db", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}),
		"20990101T030000Z-0001": appStream("other", ""),
	}}
	svc.backups = newBackups(BackupConfig{Dir: t.TempDir(), Targets: dt})
	added, err := svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "Box", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	if d, err := svc.SiteAppData(ctx, admin, "acme"); err != nil || !d.CanRestore {
		t.Errorf("restore not offered with a target: %+v %v", d, err)
	}
	list, err := svc.SiteAppDataBackups(ctx, admin, "acme")
	if err != nil || len(list.Backups) != 2 || list.Backups[0].Backup != "20990102T030000Z-0002" {
		t.Fatalf("%+v %v", list, err)
	}
	ro := Actor{UserID: admin.UserID, Name: "root", Admin: true, ReadOnly: true, Via: ViaToken}
	if _, err := svc.SiteAppDataBackups(ctx, ro, "acme"); KindOf(err) != Forbidden {
		t.Errorf("read-only lists: %v", err)
	}
	if _, err := svc.RestoreSiteAppData(ctx, ro, "acme", RestoreAppDataInput{Target: added.Target.ID, Backup: "20990102T030000Z-0002"}); KindOf(err) != Forbidden {
		t.Errorf("read-only restores: %v", err)
	}

	if _, err := svc.RestoreSiteAppData(ctx, admin, "acme", RestoreAppDataInput{Target: added.Target.ID, Backup: "20990102T030000Z-0002"}); err != nil {
		t.Fatal(err)
	}
	dr.dmu.Lock()
	got := dr.restored["acme"]
	dr.dmu.Unlock()
	if !bytes.Contains(got, []byte("app-data/acme/files/db")) || !bytes.Contains(got, []byte("/etc/passwd")) {
		t.Errorf("restored %q", got)
	}
	if acts := activities(t, svc, "site.app-data-restored"); len(acts) != 1 || !strings.Contains(acts[0].Detail, "Box") {
		t.Errorf("activity %+v", acts)
	}
	// The data of another app in the stream is refused before it reaches
	// the app service.
	dr.dmu.Lock()
	delete(dr.restored, "acme")
	dr.dmu.Unlock()
	_, err = svc.RestoreSiteAppData(ctx, admin, "acme", RestoreAppDataInput{Target: added.Target.ID, Backup: "20990101T030000Z-0001"})
	if KindOf(err) != Invalid && KindOf(err) != Unavailable {
		t.Errorf("another app's data: %v", err)
	}
	if _, err := svc.RestoreSiteAppData(ctx, admin, "acme", RestoreAppDataInput{Target: added.Target.ID, Backup: "20990103T030000Z-0009"}); KindOf(err) != NotFound {
		t.Errorf("not in the backup: %v", err)
	}
	if _, err := svc.RestoreSiteAppData(ctx, admin, "acme", RestoreAppDataInput{Target: added.Target.ID, Backup: "../x"}); KindOf(err) != Invalid {
		t.Errorf("bad id: %v", err)
	}
}
