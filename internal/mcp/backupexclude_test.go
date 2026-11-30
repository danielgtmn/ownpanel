package mcp

import (
	"context"
	"crypto/rand"
	"testing"

	"github.com/danielgtmn/panzerschrank"

	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/panel"
)

// The tools of backupexclude.go and their annotations (see TestToolsAndAnnotations).
var _ = expectTools(map[string]toolWant{
	"set_site_backup_excluded": {destructive: true, idempotent: true},
})

func TestBackupExclusionTools(t *testing.T) {
	key := make([]byte, panzerschrank.KeySize)
	rand.Read(key)
	box, _ := panzerschrank.New(key)
	e := newEnvWith(t, "", func(c *panel.Config) {
		c.Secrets = box
		c.Backups = panel.BackupConfig{Dir: t.TempDir(), Targets: &mcpTargets{id: worker.NewRunID()}}
	})
	ctx := context.Background()
	cs := e.connect(t, e.write)
	var site siteOutput
	ok(t, call_(t, cs, "create_site", map[string]any{"name": "blog", "domains": []string{}}), &site)

	// No backup target: nothing to offer.
	ok(t, call_(t, cs, "get_site", map[string]any{"site": "blog"}), &site)
	if site.Site.BackupExcluded || site.Site.BackupExclusionOffered {
		t.Fatalf("without targets %+v", site.Site)
	}

	// A target that backs up only sites.
	if _, err := e.svc.AddBackupTarget(ctx, e.admin, panel.BackupTargetInput{Name: "S3", Parts: []string{"sites"}, Settings: panel.BackupTargetSettings{
		Type: "s3", Region: "eu", Bucket: "b", AccessKeyID: "AKID", SecretAccessKey: "very-secret-key"}}); err != nil {
		t.Fatal(err)
	}
	var sites sitesOutput
	ok(t, call_(t, cs, "list_sites", nil), &sites)
	if len(sites.Sites) != 1 || !sites.Sites[0].BackupExclusionOffered {
		t.Fatalf("sites %+v", sites)
	}

	ok(t, call_(t, cs, "set_site_backup_excluded", map[string]any{"site": "blog", "excluded": true}), &site)
	if !site.Site.BackupExcluded || !site.Site.BackupExclusionOffered {
		t.Fatalf("left out %+v", site.Site)
	}

	// The same permission checks as the web: a read-only token changes nothing.
	ro := e.connect(t, e.read)
	refused(t, call_(t, ro, "set_site_backup_excluded", map[string]any{"site": "blog", "excluded": false}), "can only read")
	refused(t, call_(t, cs, "set_site_backup_excluded", map[string]any{"site": "nope", "excluded": true}), "not found")
	ok(t, call_(t, ro, "get_site", map[string]any{"site": "blog"}), &site)
	if !site.Site.BackupExcluded || site.Site.BackupExclusionOffered {
		t.Fatalf("read token %+v", site.Site)
	}
}
