package mcp

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/panzerschrank"

	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/panel"
)

// The tools of backups.go and their annotations (see TestToolsAndAnnotations).
var _ = expectTools(map[string]toolWant{
	"backup_status":         {readOnly: true, idempotent: true},
	"list_backup_snapshots": {readOnly: true, idempotent: true},
	"run_backup_now":        {},

	"list_site_versions_in_backups":    {readOnly: true, idempotent: true},
	"restore_site_version_from_backup": {},
})

type mcpTargets struct{ id string }

func (f *mcpTargets) Init(context.Context, target.Config, string) (string, error) { return f.id, nil }

func (f *mcpTargets) Test(context.Context, target.Config, string) (panel.BackupTest, error) {
	return panel.BackupTest{SetUp: true, Opens: true, RepositoryID: f.id}, nil
}

func (f *mcpTargets) Snapshots(context.Context, target.Config, string) ([]panel.BackupSnapshot, error) {
	return []panel.BackupSnapshot{{ID: "20261128T030000Z-0123456789abcdef", Time: time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC),
		Host: "srv", Parts: []string{"sites"}, Files: 2, Bytes: 20}}, nil
}

func (f *mcpTargets) SiteVersions(_ context.Context, _ target.Config, _, site string) (panel.BackupSiteScan, error) {
	// Published after the site was created (only those are its own).
	return panel.BackupSiteScan{Versions: []panel.BackupSiteVersion{{Snapshot: "20261128T030000Z-0123456789abcdef", SnapshotTime: time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC),
		Release: "20991001T120000.000Z-abcdef", Files: 1, Bytes: 3}}}, nil
}

func (f *mcpTargets) RestoreSiteVersion(_ context.Context, _ target.Config, _, _, _, version string, w io.Writer) error {
	if version != "20991001T120000.000Z-abcdef" {
		return &worker.TargetError{Code: worker.CodeNotFound, Msg: "this version is not in the backup"}
	}
	tw := tar.NewWriter(w)
	tw.WriteHeader(&tar.Header{Name: "index.html", Typeflag: tar.TypeReg, Mode: 0o644, Size: 3})
	tw.Write([]byte("old"))
	return tw.Close()
}

func TestBackupTools(t *testing.T) {
	wdir := t.TempDir()
	key := make([]byte, panzerschrank.KeySize)
	rand.Read(key)
	box, _ := panzerschrank.New(key)
	e := newEnvWith(t, "panel.example.com", func(c *panel.Config) {
		c.Secrets = box
		c.Backups = panel.BackupConfig{Dir: wdir, Targets: &mcpTargets{id: worker.NewRunID()}}
	})
	ctx := context.Background()
	added, err := e.svc.AddBackupTarget(ctx, e.admin, panel.BackupTargetInput{Name: "S3", Settings: panel.BackupTargetSettings{
		Type: "s3", Region: "eu", Bucket: "b", AccessKeyID: "AKID", SecretAccessKey: "very-secret-key"}})
	if err != nil {
		t.Fatal(err)
	}
	cs := e.connect(t, e.write)

	res := call_(t, cs, "backup_status", nil)
	var st backupStatusOutput
	ok(t, res, &st)
	if !st.Scheduled || len(st.Targets) != 1 || st.Targets[0].ID != added.Target.ID || st.Targets[0].NextRun == "" ||
		st.Targets[0].Retention != "newest 0, 7 daily, 4 weekly, 6 monthly" {
		t.Fatalf("%+v", st)
	}
	if strings.Contains(text(res), "very-secret-key") || strings.Contains(text(res), added.RecoveryKey) {
		t.Fatal("secret in the tool's answer")
	}

	var snaps backupSnapshotsOutput
	ok(t, call_(t, cs, "list_backup_snapshots", map[string]any{"target": added.Target.ID}), &snaps)
	if len(snaps.Snapshots) != 1 || snaps.Snapshots[0].Time != "2026-11-28T03:00:00Z" {
		t.Fatalf("%+v", snaps)
	}

	var run runBackupOutput
	ok(t, call_(t, cs, "run_backup_now", map[string]any{"target": added.Target.ID}), &run)
	if !run.Target.Requested {
		t.Fatalf("%+v", run)
	}
	if _, err := os.Stat(filepath.Join(wdir, worker.RequestFile)); err != nil {
		t.Fatal(err)
	}
	refused(t, call_(t, cs, "run_backup_now", map[string]any{"target": added.Target.ID}), "already")
	refused(t, call_(t, cs, "list_backup_snapshots", map[string]any{"target": "nope"}), "not found")

	// Read-only tokens and members get nothing.
	ro := e.connect(t, e.read)
	refused(t, call_(t, ro, "backup_status", nil), "admins")
	refused(t, call_(t, ro, "run_backup_now", map[string]any{"target": added.Target.ID}), "admins")

	// A version of a site from a backup.
	var created siteOutput
	ok(t, call_(t, cs, "create_site", map[string]any{"name": "blog", "domains": []string{"blog.example.com"}}), &created)
	var found siteBackupVersionsOutput
	ok(t, call_(t, cs, "list_site_versions_in_backups", map[string]any{"site": "blog"}), &found)
	if len(found.Versions) != 1 || found.Versions[0].Version != "20991001T120000.000Z-abcdef" || found.Versions[0].PublishedAt != "2099-10-01T12:00:00Z" ||
		found.Versions[0].Target != added.Target.ID || found.Versions[0].Backup != "20261128T030000Z-0123456789abcdef" {
		t.Fatalf("%+v", found)
	}
	args := map[string]any{"site": "blog", "target": added.Target.ID, "backup": found.Versions[0].Backup, "version": found.Versions[0].Version}
	refused(t, call_(t, ro, "restore_site_version_from_backup", args), "only read")
	var pub publishOutput
	ok(t, call_(t, cs, "restore_site_version_from_backup", args), &pub)
	if pub.Live || pub.Version == "" || len(pub.Site.Versions) != 1 || !pub.Site.Versions[0].NeverLive ||
		pub.Site.Versions[0].RestoredFrom != "20991001T120000.000Z-abcdef" {
		t.Fatalf("%+v", pub)
	}
	refused(t, call_(t, cs, "restore_site_version_from_backup", args), "already")
	ok(t, call_(t, cs, "create_site", map[string]any{"name": "elsewhere", "domains": []string{}}), &created)
	other := e.connect(t, e.token(t, "write", "other-site", []string{"elsewhere"}))
	refused(t, call_(t, other, "list_site_versions_in_backups", map[string]any{"site": "blog"}), "not found")
	refused(t, call_(t, other, "restore_site_version_from_backup", args), "not found")
}
