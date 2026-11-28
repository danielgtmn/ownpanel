package mcp

import (
	"context"
	"crypto/rand"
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
}
