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
	// busy: how many RemoveData calls answer "busy" first.
	busy int
	// refuse: RestoreData stops reading after a few bytes and answers
	// with this (as the app service does when the data does not fit).
	refuse *apps.Error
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
	if d.busy > 0 {
		d.busy--
		return &apps.Error{Status: 409, Message: "the data of " + app + " is being copied, restored or removed; try again in a moment"}
	}
	d.removed = append(d.removed, app)
	delete(d.data, app)
	return nil
}

func (d *dataRunner) RestoreData(_ context.Context, app string, r io.Reader) (apps.Data, error) {
	d.dmu.Lock()
	refuse := d.refuse
	d.dmu.Unlock()
	if refuse != nil {
		io.ReadFull(r, make([]byte, 10))
		return apps.Data{}, refuse
	}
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

	// Deleting the site removes its data, also when the app service is
	// busy with it for a moment (the reconcile loop removing it too).
	dr.dmu.Lock()
	dr.busy = 3
	dr.dmu.Unlock()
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

// dataTargets are fake backup targets that also hold apps' data: rows
// are what a scan finds, streams what a restore sends by backup id.
type dataTargets struct {
	*fakeTargets
	rows    []BackupAppDataRow
	streams map[string][]byte // backup → stream
	// asked are the backups single scans were asked for.
	asked []string
}

func (d *dataTargets) AppDataBackups(_ context.Context, c target.Config, key, app, backup string) (BackupAppDataScan, error) {
	if backup == "" {
		return BackupAppDataScan{Backups: d.rows}, nil
	}
	d.asked = append(d.asked, backup)
	var out BackupAppDataScan
	for _, r := range d.rows {
		if r.Snapshot == backup {
			out.Backups = append(out.Backups, r)
		}
	}
	return out, nil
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

// dataBackupService is an app site "acme" with a version, a backup
// target holding rows and streams, and a panel with a secret key.
func dataBackupService(t *testing.T) (*Service, *dataRunner, *dataTargets, string, store.SiteApp) {
	t.Helper()
	svc, dr := dataService(t)
	ctx := context.Background()
	dt := &dataTargets{fakeTargets: &fakeTargets{places: map[string]fakePlace{}}, streams: map[string][]byte{}}
	svc.backups = newBackups(BackupConfig{Dir: t.TempDir(), Targets: dt})
	added, err := svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "Box", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	set, err := svc.store.SiteApp(ctx, "acme")
	if err != nil || set.ID == "" || set.CreatedAt.IsZero() {
		t.Fatalf("%+v %v", set, err)
	}
	return svc, dr, dt, added.Target.ID, set
}

func TestRestoreAppData(t *testing.T) {
	svc, dr, dt, target, set := dataBackupService(t)
	ctx := context.Background()
	later := time.Now().Add(time.Hour)
	dt.rows = []BackupAppDataRow{
		{Snapshot: "20990101T030000Z-0001", SnapshotTime: later, Files: 2, Bytes: 10, Key: set.ID},
		{Snapshot: "20990102T030000Z-0002", SnapshotTime: later.Add(time.Hour), Files: 3, Bytes: 20, Key: set.ID},
		// Before the site existed, of an earlier site of the name, without
		// a key, a bad id: not offered.
		{Snapshot: "20000101T030000Z-0003", SnapshotTime: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), Files: 1, Bytes: 1, Key: set.ID},
		{Snapshot: "20990103T030000Z-0004", SnapshotTime: later, Files: 1, Bytes: 1, Key: "earliersite"},
		{Snapshot: "20990104T030000Z-0005", SnapshotTime: later, Files: 1, Bytes: 1},
		{Snapshot: "bad id/x", SnapshotTime: later, Files: 1, Bytes: 1, Key: set.ID},
	}
	dt.streams["20990102T030000Z-0002"] = appStream("acme", set.ID, &tar.Header{Name: "db", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
	dt.streams["20990101T030000Z-0001"] = appStream("other", set.ID)
	// The list says one thing, the stream another: the stream's key wins.
	dt.streams["20990103T030000Z-0004"] = appStream("acme", set.ID)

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
	if _, err := svc.RestoreSiteAppData(ctx, ro, "acme", RestoreAppDataInput{Target: target, Backup: "20990102T030000Z-0002"}); KindOf(err) != Forbidden {
		t.Errorf("read-only restores: %v", err)
	}

	if _, err := svc.RestoreSiteAppData(ctx, admin, "acme", RestoreAppDataInput{Target: target, Backup: "20990102T030000Z-0002"}); err != nil {
		t.Fatal(err)
	}
	dr.dmu.Lock()
	got := dr.restored["acme"]
	dr.dmu.Unlock()
	if !bytes.Contains(got, []byte("app-data/acme/files/db")) || !bytes.Contains(got, []byte("/etc/passwd")) {
		t.Errorf("restored %q", got)
	}
	// The restore read only the backup it was asked for (#147 re-check L-c).
	if strings.Join(dt.asked, ",") != "20990102T030000Z-0002" {
		t.Errorf("scanned for the restore: %v", dt.asked)
	}
	if acts := activities(t, svc, "site.app-data-restored"); len(acts) != 1 || !strings.Contains(acts[0].Detail, "Box") {
		t.Errorf("activity %+v", acts)
	}
	// Backups the list does not offer cannot be restored by their id
	// (#147 review H2), and a stream of another app is refused before it
	// reaches the app service.
	dr.dmu.Lock()
	delete(dr.restored, "acme")
	dr.dmu.Unlock()
	for _, b := range []string{"20000101T030000Z-0003", "20990103T030000Z-0004", "20990104T030000Z-0005", "20990109T030000Z-0009"} {
		if _, err := svc.RestoreSiteAppData(ctx, admin, "acme", RestoreAppDataInput{Target: target, Backup: b}); KindOf(err) != NotFound {
			t.Errorf("%s: %v", b, err)
		}
	}
	if _, err := svc.RestoreSiteAppData(ctx, admin, "acme", RestoreAppDataInput{Target: target, Backup: "20990101T030000Z-0001"}); KindOf(err) != Invalid && KindOf(err) != Unavailable {
		t.Errorf("another app's data: %v", err)
	}
	if _, err := svc.RestoreSiteAppData(ctx, admin, "acme", RestoreAppDataInput{Target: target, Backup: "../x"}); KindOf(err) != Invalid {
		t.Errorf("bad id: %v", err)
	}
	dr.dmu.Lock()
	n := len(dr.restored)
	dr.dmu.Unlock()
	if n != 0 {
		t.Error("data that is not the site's reached the app service")
	}
}

// A new site with the name of a deleted one never gets the deleted one's
// data back: not offered, not restorable by its id, also when the new
// owner knows the backup (#147 review H2).
func TestAppDataOfAnEarlierSite(t *testing.T) {
	svc, dr, dt, target, old := dataBackupService(t)
	ctx := context.Background()
	dt.rows = []BackupAppDataRow{{Snapshot: "20990101T030000Z-0001", SnapshotTime: time.Now().Add(time.Hour), Files: 1, Bytes: 1, Key: old.ID}}
	dt.streams["20990101T030000Z-0001"] = appStream("acme", old.ID)
	if err := svc.DeleteSite(ctx, admin, "acme"); err != nil {
		t.Fatal(err)
	}
	bob := addUser(t, svc, "bob", store.RoleMember)
	bobActor := Actor{UserID: bob.ID, Name: "bob", Via: ViaSession}
	if _, err := svc.CreateAppSite(ctx, bobActor, "acme", nil, AppSettings{}); err != nil {
		t.Fatal(err)
	}
	set, _ := svc.store.SiteApp(ctx, "acme")
	if set.ID == old.ID {
		t.Fatal("the new site has the old key")
	}
	for _, who := range []Actor{bobActor, admin} {
		list, err := svc.SiteAppDataBackups(ctx, who, "acme")
		if err != nil || len(list.Backups) != 0 {
			t.Errorf("%s sees %+v %v", who.Name, list, err)
		}
		if _, err := svc.RestoreSiteAppData(ctx, who, "acme", RestoreAppDataInput{Target: target, Backup: "20990101T030000Z-0001"}); KindOf(err) != NotFound {
			t.Errorf("%s restores: %v", who.Name, err)
		}
	}
	dr.dmu.Lock()
	n := len(dr.restored)
	dr.dmu.Unlock()
	if n != 0 {
		t.Error("the earlier site's data was restored")
	}
}

// Data without a key that is older than the site is an earlier site's: the
// reconcile loop removes it (#147 review L5).
func TestKeylessDataOlderThanTheSite(t *testing.T) {
	svc, dr := dataService(t)
	ctx := context.Background()
	set, _ := svc.store.SiteApp(ctx, "acme")
	dr.dmu.Lock()
	dr.data["acme"] = apps.Data{App: "acme", CreatedAt: set.CreatedAt.Add(-time.Hour).Format(time.RFC3339)}
	dr.dmu.Unlock()
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	dr.dmu.Lock()
	removed := slices.Clone(dr.removed)
	dr.data["acme"] = apps.Data{App: "acme", CreatedAt: set.CreatedAt.Add(time.Hour).Format(time.RFC3339)}
	dr.removed = nil
	dr.dmu.Unlock()
	if !slices.Equal(removed, []string{"acme"}) {
		t.Errorf("older keyless data kept: %v", removed)
	}
	if err := svc.reconcileApps(ctx); err != nil {
		t.Fatal(err)
	}
	dr.dmu.Lock()
	removed = slices.Clone(dr.removed)
	dr.dmu.Unlock()
	if len(removed) != 0 {
		t.Errorf("newer keyless data removed: %v", removed)
	}
}

// What the app service says about a failed restore reaches site owners
// only in plain words; administrators get the detail (#147 review L2).
func TestAppDataMessagesForOwners(t *testing.T) {
	svc, dr := dataService(t)
	ctx := context.Background()
	bob := addUser(t, svc, "bob", store.RoleMember)
	bobActor := Actor{UserID: bob.ID, Name: "bob", Via: ViaSession}
	if _, err := svc.CreateAppSite(ctx, bobActor, "bobapp", nil, AppSettings{}); err != nil {
		t.Fatal(err)
	}
	raw := "restoring the data failed: making the folder for the data: mkdir /var/lib/ownpanel-apps/work/data/bobapp/restore: file exists (OWNPANEL_APPS_DATA_SIZE)"
	dr.dmu.Lock()
	dr.data["bobapp"] = apps.Data{App: "bobapp", State: apps.DataReady, LimitBytes: 1 << 30, Message: raw}
	dr.dmu.Unlock()
	d, err := svc.SiteAppData(ctx, bobActor, "bobapp")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(d.Message, "/var/lib") || strings.Contains(d.Message, "OWNPANEL_") || d.Message == "" {
		t.Errorf("owner sees %q", d.Message)
	}
	if d, _ := svc.SiteAppData(ctx, admin, "bobapp"); !strings.Contains(d.Message, "file exists") {
		t.Errorf("admin sees %q", d.Message)
	}
	for msg, want := range map[string]string{
		"the data does not fit within the app's limit (it needs room)": "does not fit",
		"the data of bobapp is being copied, restored or removed":      "right now",
		"podman unshare: exit status 1 /run/ownpanel-apps-runtime":     "could not be changed",
	} {
		if got := dataMessage(bobActor, msg); !strings.Contains(got, want) || strings.Contains(got, "/run") {
			t.Errorf("%q → %q", msg, got)
		}
	}
}

// When the app service refuses the data (it does not fit), that is what
// the person is told, not that the backup target failed (found in the
// re-test of #147).
func TestRestoreAppDataRefusedByTheAppService(t *testing.T) {
	svc, dr, dt, target, set := dataBackupService(t)
	ctx := context.Background()
	dt.rows = []BackupAppDataRow{{Snapshot: "20990101T030000Z-0001", SnapshotTime: time.Now().Add(time.Hour), Files: 1, Bytes: 1, Key: set.ID}}
	big := &tar.Header{Name: "big", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1 << 20}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	top := "app-data/acme"
	tw.WriteHeader(&tar.Header{Name: top + "/", Typeflag: tar.TypeDir, Mode: 0o700})
	tw.WriteHeader(&tar.Header{Name: top + "/files/", Typeflag: tar.TypeDir, Mode: 0o777})
	big.Name = top + "/files/big"
	tw.WriteHeader(big)
	tw.Write(make([]byte, 1<<20))
	tw.WriteHeader(&tar.Header{Name: top + "/format-1", Typeflag: tar.TypeReg, Mode: 0o600})
	tw.WriteHeader(&tar.Header{Name: top + "/key-" + set.ID, Typeflag: tar.TypeReg, Mode: 0o600})
	tw.WriteHeader(&tar.Header{Name: top + "/owners", Typeflag: tar.TypeReg, Mode: 0o600})
	tw.Close()
	dt.streams["20990101T030000Z-0001"] = b.Bytes()
	dr.dmu.Lock()
	dr.refuse = &apps.Error{Status: 400, Message: "the data does not fit within the app's limit (it needs room next to the data the app has now until it replaces it)"}
	dr.dmu.Unlock()
	_, err := svc.RestoreSiteAppData(ctx, admin, "acme", RestoreAppDataInput{Target: target, Backup: "20990101T030000Z-0001"})
	if err == nil || !strings.Contains(err.Error(), "does not fit") {
		t.Fatalf("err %v", err)
	}
	if acts := activities(t, svc, "site.app-data-restore-failed"); len(acts) != 1 {
		t.Errorf("activity %+v", acts)
	}
}
