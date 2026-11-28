package panel

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/deploy"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/panzerschrank"
)

// What the fake targets hold of sites: versions per backup, the files of
// each version and what a restore fails with.
type fakeSiteBackups struct {
	versions   map[string][]BackupSiteVersion // site -> rows
	files      map[string]map[string]string   // backup/site/version -> files
	restoreErr error
	raw        []byte // a stream to send as it is
	unread     int
	// block, when set, holds a restore until it is closed.
	block chan struct{}
}

func (f *fakeTargets) SiteVersions(_ context.Context, c target.Config, key, site string) (BackupSiteScan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "site-versions "+place(c)+" "+site)
	if f.fail != nil {
		return BackupSiteScan{}, f.fail
	}
	return BackupSiteScan{Versions: f.sites.versions[site], Unread: f.sites.unread}, nil
}

func (f *fakeTargets) RestoreSiteVersion(_ context.Context, c target.Config, key, backup, site, version string, w io.Writer) error {
	f.mu.Lock()
	f.calls = append(f.calls, "restore "+place(c)+" "+backup+" "+site+" "+version)
	sb := f.sites
	f.mu.Unlock()
	if sb.block != nil {
		<-sb.block
	}
	if sb.restoreErr != nil {
		return sb.restoreErr
	}
	if sb.raw != nil {
		_, err := w.Write(sb.raw)
		return err
	}
	files, ok := sb.files[backup+"/"+site+"/"+version]
	if !ok {
		return &worker.TargetError{Code: worker.CodeNotFound, Msg: "this version is not in the backup"}
	}
	tw := tar.NewWriter(w)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			return err
		}
	}
	return tw.Close()
}

type siteBackupWorld struct {
	world
	targets *fakeTargets
	target  string
	old     string // a version of bobsite only in the backup
}

func newSiteBackupWorld(t *testing.T) *siteBackupWorld {
	t.Helper()
	w := newWorld(t)
	if w.svc.secrets == nil {
		key := make([]byte, panzerschrank.KeySize)
		rand.Read(key)
		box, err := panzerschrank.New(key)
		if err != nil {
			t.Fatal(err)
		}
		w.svc.secrets = box
	}
	ft := &fakeTargets{places: map[string]fakePlace{}}
	w.svc.backups = newBackups(BackupConfig{Dir: t.TempDir(), Targets: ft})
	added, err := w.svc.AddBackupTarget(context.Background(), admin, BackupTargetInput{Name: "Box", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	// After the sites were created (versions of a site are those published
	// since it exists).
	old := time.Now().UTC().Add(time.Hour).Format("20060102T150405.000Z") + "-aaaaaa"
	t1 := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	t2 := t1.AddDate(0, 0, 1)
	ft.sites = fakeSiteBackups{
		versions: map[string][]BackupSiteVersion{"bobsite": {
			{Snapshot: "20260101T030000Z-0001", SnapshotTime: t1, Release: old, Files: 1, Bytes: 3},
			{Snapshot: "20260102T030000Z-0002", SnapshotTime: t2, Release: old, Files: 1, Bytes: 3},
			// On the server: not offered.
			{Snapshot: "20260102T030000Z-0002", SnapshotTime: t2, Release: w.release, Files: 1, Bytes: 1},
			// Not valid: left out.
			{Snapshot: "20260102T030000Z-0002", SnapshotTime: t2, Release: "../evil", Files: 1, Bytes: 1},
			{Snapshot: "bad id/x", SnapshotTime: t2, Release: "20250101T000000.000Z-bbbbbb", Files: 1, Bytes: 1},
		}},
		files: map[string]map[string]string{
			"20260102T030000Z-0002/bobsite/" + old: {"index.html": "old", "about/index.html": "about"},
		},
	}
	return &siteBackupWorld{world: w, targets: ft, target: added.Target.ID, old: old}
}

func TestSiteBackupVersions(t *testing.T) {
	w := newSiteBackupWorld(t)
	ctx := context.Background()
	got, err := w.svc.SiteBackupVersions(ctx, bob, "bobsite")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Versions) != 1 || len(got.Problems) != 0 {
		t.Fatalf("%+v", got)
	}
	v := got.Versions[0]
	if v.ID != w.old || v.Backup != "20260102T030000Z-0002" || v.Target != w.target || v.TargetName != "Box" ||
		v.PublishedAt == nil || !v.PublishedAt.Equal(deploy.ReleaseTime(w.old)) || v.Files != 1 || v.Bytes != 3 {
		t.Fatalf("%+v", v)
	}

	// A target that cannot be reached is reported, without its secrets.
	w.targets.fail = errors.New("dial tcp: very-secret-key refused")
	got, err = w.svc.SiteBackupVersions(ctx, bob, "bobsite")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Versions) != 0 || len(got.Problems) != 1 || got.Problems[0].TargetName != "Box" ||
		strings.Contains(got.Problems[0].Error, "very-secret-key") {
		t.Fatalf("%+v", got)
	}
}

func TestRestoreSiteVersion(t *testing.T) {
	w := newSiteBackupWorld(t)
	ctx := context.Background()
	p, err := w.svc.RestoreSiteVersion(ctx, bob, "bobsite", RestoreSiteVersionInput{Target: w.target, Backup: "20260102T030000Z-0002", Version: w.old})
	if err != nil {
		t.Fatal(err)
	}
	if p.Live || p.Release == "" || p.Release == w.old || p.Current != w.release {
		t.Fatalf("%+v", p)
	}
	var found *Version
	for i := range p.Versions {
		if p.Versions[i].ID == p.Release {
			found = &p.Versions[i]
		}
	}
	if found == nil || !found.Pending || found.Live || found.RestoredFrom != w.old {
		t.Fatalf("versions %+v", p.Versions)
	}
	if acts := activities(t, w.svc, "site.restore-version"); len(acts) != 1 || !strings.Contains(acts[0].Detail, w.old) {
		t.Fatalf("%+v", acts)
	}
	// It is no longer offered, and restoring it again is refused.
	got, err := w.svc.SiteBackupVersions(ctx, bob, "bobsite")
	if err != nil || len(got.Versions) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	_, err = w.svc.RestoreSiteVersion(ctx, bob, "bobsite", RestoreSiteVersionInput{Target: w.target, Backup: "20260102T030000Z-0002", Version: w.old})
	wantKind(t, err, Conflict)

	// It is made live like any other version and served.
	site, err := w.svc.MakeLive(ctx, bob, "bobsite", p.Release)
	if err != nil || site.Current != p.Release {
		t.Fatalf("%+v %v", site, err)
	}
	b, err := os.ReadFile(filepath.Join(w.svc.deploys.Root("bobsite"), "about", "index.html"))
	if err != nil || string(b) != "about" {
		t.Fatalf("%q %v", b, err)
	}
}

func activities(t *testing.T, svc *Service, action string) []struct{ Detail string } {
	t.Helper()
	list, err := svc.store.Activities(context.Background(), 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []struct{ Detail string }
	for _, a := range list {
		if a.Action == action {
			out = append(out, struct{ Detail string }{a.Detail})
		}
	}
	return out
}

func TestRestoreSiteVersionFailures(t *testing.T) {
	ctx := context.Background()
	in := func(w *siteBackupWorld) RestoreSiteVersionInput {
		return RestoreSiteVersionInput{Target: w.target, Backup: "20260102T030000Z-0002", Version: w.old}
	}
	t.Run("not in the backup", func(t *testing.T) {
		w := newSiteBackupWorld(t)
		_, err := w.svc.RestoreSiteVersion(ctx, bob, "bobsite", RestoreSiteVersionInput{Target: w.target, Backup: "20260101T030000Z-0001", Version: w.old})
		wantKind(t, err, NotFound)
	})
	t.Run("unknown target", func(t *testing.T) {
		w := newSiteBackupWorld(t)
		x := in(w)
		x.Target = "nope"
		_, err := w.svc.RestoreSiteVersion(ctx, bob, "bobsite", x)
		wantKind(t, err, NotFound)
	})
	t.Run("bad input", func(t *testing.T) {
		w := newSiteBackupWorld(t)
		for _, x := range []RestoreSiteVersionInput{{Target: w.target, Backup: "20260102T030000Z-0002", Version: "../x"},
			{Target: w.target, Backup: "a/b", Version: w.old}, {Target: w.target, Backup: "x", Version: ""}} {
			_, err := w.svc.RestoreSiteVersion(ctx, bob, "bobsite", x)
			wantKind(t, err, Invalid)
		}
	})
	t.Run("target fails", func(t *testing.T) {
		w := newSiteBackupWorld(t)
		w.targets.sites.restoreErr = errors.New("connection reset; password very-secret-key")
		_, err := w.svc.RestoreSiteVersion(ctx, bob, "bobsite", in(w))
		wantKind(t, err, Unavailable)
		if strings.Contains(err.Error(), "very-secret-key") || strings.Contains(err.Error(), "connection reset") {
			t.Fatalf("leaked a secret: %v", err)
		}
		if n := len(w.svc.deploys.Releases("bobsite")); n != 1 {
			t.Fatalf("%d releases", n)
		}
	})
	t.Run("unsafe stream", func(t *testing.T) {
		w := newSiteBackupWorld(t)
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Name: "index.html", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
		tw.Close()
		w.targets.sites.raw = buf.Bytes()
		_, err := w.svc.RestoreSiteVersion(ctx, bob, "bobsite", in(w))
		wantKind(t, err, Invalid)
		if strings.Contains(err.Error(), "/etc/passwd") || strings.Contains(err.Error(), "archive") {
			t.Fatalf("technical text shown: %v", err)
		}
		if n := len(w.svc.deploys.Releases("bobsite")); n != 1 {
			t.Fatalf("%d releases", n)
		}
	})
	t.Run("endless stream", func(t *testing.T) {
		w := newSiteBackupWorld(t)
		w.targets.sites.raw = bytes.Repeat([]byte("x"), 1<<20)
		_, err := w.svc.RestoreSiteVersion(ctx, bob, "bobsite", in(w))
		wantKind(t, err, Invalid)
	})
}

func TestSiteBackupPermissions(t *testing.T) {
	w := newSiteBackupWorld(t)
	ctx := context.Background()
	ops := map[string]func(a Actor, site string) error{
		"list": func(a Actor, site string) error { _, err := w.svc.SiteBackupVersions(ctx, a, site); return err },
		"restore": func(a Actor, site string) error {
			_, err := w.svc.RestoreSiteVersion(ctx, a, site, RestoreSiteVersionInput{Target: w.target, Backup: "20260102T030000Z-0002", Version: w.old})
			return err
		},
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			// A site someone may not see is not found; one they may only
			// read is forbidden, like publishing.
			wantKind(t, op(bob, "rootsite"), NotFound)
			wantKind(t, op(rootLimited, "bobsite"), NotFound)
			wantKind(t, op(bobLimited, "bobother"), NotFound)
			wantKind(t, op(bobRead, "bobsite"), Forbidden)
			wantKind(t, op(rootRead, "bobsite"), Forbidden)
			wantKind(t, op(nobody, "bobsite"), Unauthenticated)
		})
	}
	// Only those who may restore are told the site has backups to look in.
	if v, err := w.svc.Site(ctx, bob, "bobsite"); err != nil || !v.Backups {
		t.Fatalf("%+v %v", v, err)
	}
	for _, a := range []Actor{bobRead, rootRead} {
		if v, err := w.svc.Site(ctx, a, "bobsite"); err != nil || v.Backups {
			t.Fatalf("%s: %+v %v", a.tokenName, v, err)
		}
	}
	// Nothing reached the target for them.
	for _, c := range w.targets.calls {
		if strings.HasPrefix(c, "site-versions") || strings.HasPrefix(c, "restore") {
			t.Fatalf("called the target: %v", w.targets.calls)
		}
	}
}

// A site name used again does not offer the versions of the earlier site
// that are in the backups.
func TestSiteBackupVersionsOfReusedName(t *testing.T) {
	w := newSiteBackupWorld(t)
	ctx := context.Background()
	if err := w.svc.DeleteSite(ctx, bob, "bobsite"); err != nil {
		t.Fatal(err)
	}
	u := addUser(t, w.svc, "carol", store.RoleMember)
	carol := Actor{UserID: u.ID, Name: "carol", Via: ViaSession}
	later := time.Now().Add(2 * time.Hour)
	w.svc.store.Now = func() time.Time { return later }
	if _, err := w.svc.SaveSite(ctx, carol, "bobsite", nil); err != nil {
		t.Fatal(err)
	}
	for _, a := range []Actor{carol, admin} {
		got, err := w.svc.SiteBackupVersions(ctx, a, "bobsite")
		if err != nil || len(got.Versions) != 0 {
			t.Fatalf("%s: %+v %v", a.Name, got, err)
		}
		_, err = w.svc.RestoreSiteVersion(ctx, a, "bobsite", RestoreSiteVersionInput{Target: w.target, Backup: "20260102T030000Z-0002", Version: w.old})
		wantKind(t, err, NotFound)
	}
	for _, c := range w.targets.calls {
		if strings.HasPrefix(c, "restore") {
			t.Fatalf("restored a version of the earlier site: %v", w.targets.calls)
		}
	}

	// A version without a time in its id is not offered either.
	w.targets.sites.versions["bobsite"] = []BackupSiteVersion{{Snapshot: "20260102T030000Z-0002", SnapshotTime: later, Release: "undated", Files: 1, Bytes: 1}}
	got, err := w.svc.SiteBackupVersions(ctx, carol, "bobsite")
	if err != nil || len(got.Versions) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	_, err = w.svc.RestoreSiteVersion(ctx, carol, "bobsite", RestoreSiteVersionInput{Target: w.target, Backup: "20260102T030000Z-0002", Version: "undated"})
	wantKind(t, err, NotFound)
}

// A site from before the panel kept the creation time offers its versions
// in the backups only to admins.
func TestSiteBackupVersionsWithoutCreationTime(t *testing.T) {
	w := newSiteBackupWorld(t)
	ctx := context.Background()
	if err := w.svc.DeleteSite(ctx, bob, "bobsite"); err != nil {
		t.Fatal(err)
	}
	w.svc.store.Now = func() time.Time { return time.Time{} }
	if _, err := w.svc.SaveSite(ctx, bob, "bobsite", nil); err != nil {
		t.Fatal(err)
	}
	w.svc.store.Now = time.Now
	if st, err := w.svc.store.Site(ctx, "bobsite"); err != nil || !st.CreatedAt.IsZero() {
		t.Fatalf("%+v %v", st, err)
	}
	in := RestoreSiteVersionInput{Target: w.target, Backup: "20260102T030000Z-0002", Version: w.old}

	// The owner: nothing, and the site does not offer the backups.
	got, err := w.svc.SiteBackupVersions(ctx, bob, "bobsite")
	if err != nil || len(got.Versions) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	_, err = w.svc.RestoreSiteVersion(ctx, bob, "bobsite", in)
	wantKind(t, err, NotFound)
	if v, err := w.svc.Site(ctx, bob, "bobsite"); err != nil || v.Backups {
		t.Fatalf("%+v %v", v, err)
	}
	// A site-limited admin token neither.
	limited := rootLimited
	limited.Sites = []string{"bobsite"}
	got, err = w.svc.SiteBackupVersions(ctx, limited, "bobsite")
	if err != nil || len(got.Versions) != 0 {
		t.Fatalf("%+v %v", got, err)
	}

	// An admin: every version, also the one published before the site was
	// deleted.
	if v, err := w.svc.Site(ctx, admin, "bobsite"); err != nil || !v.Backups {
		t.Fatalf("%+v %v", v, err)
	}
	got, err = w.svc.SiteBackupVersions(ctx, rootWriteTok, "bobsite")
	if err != nil || len(got.Versions) != 2 || got.Versions[0].ID != w.old || got.Versions[1].ID != w.release {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := w.svc.RestoreSiteVersion(ctx, admin, "bobsite", in); err != nil {
		t.Fatal(err)
	}
}

// Backups that could not be read through are reported along with what was
// found in the others.
func TestSiteBackupVersionsUnread(t *testing.T) {
	w := newSiteBackupWorld(t)
	w.targets.sites.unread = 1
	got, err := w.svc.SiteBackupVersions(context.Background(), bob, "bobsite")
	if err != nil || len(got.Versions) != 1 || len(got.Problems) != 1 || !strings.Contains(got.Problems[0].Error, "missing") {
		t.Fatalf("%+v %v", got, err)
	}
}

// One restore per site at a time: a second one, of the same version or
// another, is told to wait; after the first, the version is there.
func TestRestoreSiteVersionOneAtATime(t *testing.T) {
	w := newSiteBackupWorld(t)
	ctx := context.Background()
	block := make(chan struct{})
	w.targets.sites.block = block
	in := RestoreSiteVersionInput{Target: w.target, Backup: "20260102T030000Z-0002", Version: w.old}
	first := make(chan error, 1)
	go func() {
		_, err := w.svc.RestoreSiteVersion(ctx, bob, "bobsite", in)
		first <- err
	}()
	// Wait until the first restore reached the target.
	for deadline := time.Now().Add(5 * time.Second); ; {
		w.targets.mu.Lock()
		n := len(w.targets.calls)
		reached := n > 0 && strings.HasPrefix(w.targets.calls[n-1], "restore")
		w.targets.mu.Unlock()
		if reached {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first restore did not start")
		}
		time.Sleep(time.Millisecond)
	}
	_, err := w.svc.RestoreSiteVersion(ctx, bob, "bobsite", in)
	wantKind(t, err, Conflict)
	if !strings.Contains(err.Error(), "already") {
		t.Fatalf("%v", err)
	}
	close(block)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	_, err = w.svc.RestoreSiteVersion(ctx, bob, "bobsite", in)
	wantKind(t, err, Conflict) // on the server now
	if n := len(w.svc.deploys.Releases("bobsite")); n != 2 {
		t.Fatalf("%d releases", n)
	}
}

// The person going away during a restore is not a problem of the target.
func TestRestoreSiteVersionCanceled(t *testing.T) {
	w := newSiteBackupWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	w.targets.sites.restoreErr = context.Canceled
	cancel()
	_, err := w.svc.RestoreSiteVersion(ctx, bob, "bobsite", RestoreSiteVersionInput{Target: w.target, Backup: "20260102T030000Z-0002", Version: w.old})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

// A version that is in the backup but holds no files is told apart from
// one that is not there.
func TestRestoreSiteVersionEmpty(t *testing.T) {
	w := newSiteBackupWorld(t)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "sub/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.Close()
	w.targets.sites.raw = buf.Bytes()
	_, err := w.svc.RestoreSiteVersion(context.Background(), bob, "bobsite", RestoreSiteVersionInput{Target: w.target, Backup: "20260102T030000Z-0002", Version: w.old})
	wantKind(t, err, Invalid)
	if !strings.Contains(err.Error(), "no files") {
		t.Fatalf("%v", err)
	}
}

// A site offers its backups (and leaving it out of them) only while a
// target backs up the files of sites.
func TestSiteBackupsNeedATargetWithSites(t *testing.T) {
	w := newSiteBackupWorld(t)
	ctx := context.Background()
	backups := func() bool {
		t.Helper()
		v, err := w.svc.Site(ctx, bob, "bobsite")
		if err != nil {
			t.Fatal(err)
		}
		return v.Backups
	}
	if !backups() {
		t.Fatal("a target backing up everything: want backups")
	}
	mailOnly := []string{worker.PartMail}
	if _, err := w.svc.UpdateBackupTarget(ctx, admin, w.target, BackupTargetChange{Parts: &mailOnly}); err != nil {
		t.Fatal(err)
	}
	if backups() {
		t.Fatal("no target backs up sites: want no backups")
	}
	if _, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "Sites", Settings: s3Settings("b2"),
		Parts: []string{worker.PartSites}}); err != nil {
		t.Fatal(err)
	}
	if !backups() {
		t.Fatal("a second target backs up sites: want backups")
	}
}
