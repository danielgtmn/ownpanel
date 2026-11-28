package panel

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup/worker"
)

// A site left out of backups: the list of versions says so, and a version
// not found in a backup says why.
func TestSiteBackupVersionsExcluded(t *testing.T) {
	w := newSiteBackupWorld(t)
	ctx := context.Background()
	if got, _ := w.svc.SiteBackupVersions(ctx, bob, "bobsite"); got.Excluded {
		t.Fatal("excluded before it was")
	}
	if _, err := w.svc.SetSiteBackupExcluded(ctx, bob, "bobsite", true); err != nil {
		t.Fatal(err)
	}
	got, err := w.svc.SiteBackupVersions(ctx, bob, "bobsite")
	if err != nil || !got.Excluded || len(got.Versions) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	w.targets.sites.restoreErr = &worker.TargetError{Code: worker.CodeNotFound, Msg: "nothing selected"}
	_, err = w.svc.RestoreSiteVersion(ctx, bob, "bobsite", RestoreSiteVersionInput{Target: w.target, Backup: "20260102T030000Z-0001", Version: w.old})
	if KindOf(err) != NotFound || !strings.Contains(err.Error(), "left out of backups") {
		t.Fatalf("%v", err)
	}

	// A target that does not back up sites, and holds no versions: said.
	w.targets.sites.versions = nil
	if _, err := w.svc.UpdateBackupTarget(ctx, admin, w.target, BackupTargetChange{Parts: &[]string{"mail"}}); err != nil {
		t.Fatal(err)
	}
	got, err = w.svc.SiteBackupVersions(ctx, bob, "bobsite")
	if err != nil || len(got.Problems) != 1 || !strings.Contains(got.Problems[0].Error, "does not back up the files of sites") {
		t.Fatalf("%+v %v", got, err)
	}
}

// A mailbox left out of backups: a restore that finds none of its mail
// says why.
func TestMailRestoreExcluded(t *testing.T) {
	ctx := context.Background()
	w := newRestoreWorld(t)
	m, _ := w.svc.store.Mailbox(ctx, w.bobBox)
	snap := snapID(m.CreatedAt.Add(time.Hour))
	w.targets.mailboxFail = &worker.TargetError{Code: worker.CodeNoMail, Msg: "this backup holds no mail of this mailbox"}
	if _, err := w.svc.RestoreMailbox(ctx, bob, w.bobBox, MailRestoreInput{Target: w.target, Snapshot: snap}); err != nil {
		t.Fatal(err)
	}
	if r := w.wait(t, bob, w.bobBox); r.State != RestoreFailed || strings.Contains(r.Error, "left out") {
		t.Fatalf("restore %+v", r)
	}
	if _, err := w.svc.SetMailboxBackupExcluded(ctx, bob, w.bobBox, true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.RestoreMailbox(ctx, bob, w.bobBox, MailRestoreInput{Target: w.target, Snapshot: snap}); err != nil {
		t.Fatal(err)
	}
	if r := w.wait(t, bob, w.bobBox); r.State != RestoreFailed || !strings.Contains(r.Error, "the mailbox is left out of backups") {
		t.Fatalf("restore %+v", r)
	}
}
