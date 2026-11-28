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
	"github.com/danielgtmn/panzerschrank"
)

// What the fake targets hold of sites: versions per backup, the files of
// each version and what a restore fails with.
type fakeSiteBackups struct {
	versions   map[string][]BackupSiteVersion // site -> rows
	files      map[string]map[string]string   // backup/site/version -> files
	restoreErr error
	raw        []byte // a stream to send as it is
}

func (f *fakeTargets) SiteVersions(_ context.Context, c target.Config, key, site string) ([]BackupSiteVersion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "site-versions "+place(c)+" "+site)
	if f.fail != nil {
		return nil, f.fail
	}
	return f.sites.versions[site], nil
}

func (f *fakeTargets) RestoreSiteVersion(_ context.Context, c target.Config, key, backup, site, version string, w io.Writer) error {
	f.mu.Lock()
	f.calls = append(f.calls, "restore "+place(c)+" "+backup+" "+site+" "+version)
	sb := f.sites
	f.mu.Unlock()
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
	old := "20250101T000000.000Z-aaaaaa"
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
		v.PublishedAt == nil || v.PublishedAt.Year() != 2025 || v.Files != 1 || v.Bytes != 3 {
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
	// Nothing reached the target for them.
	for _, c := range w.targets.calls {
		if strings.HasPrefix(c, "site-versions") || strings.HasPrefix(c, "restore") {
			t.Fatalf("called the target: %v", w.targets.calls)
		}
	}
}
