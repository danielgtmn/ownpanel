package panel

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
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

// The switches are offered where they apply: a target backs up sites (or
// mail) and the person may change the site (or mailbox), or it is left
// out already. Site keeps Backups for any target.
func TestBackupExclusionOffered(t *testing.T) {
	ctx := context.Background()
	w := newRestoreWorld(t)
	site := func(a Actor) Site {
		t.Helper()
		v, err := w.svc.Site(ctx, a, "bobsite")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	listed := func(a Actor) Site {
		t.Helper()
		list, err := w.svc.Sites(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range list {
			if v.Name == "bobsite" {
				return v
			}
		}
		t.Fatal("bobsite not listed")
		return Site{}
	}
	box := func(a Actor) (one, inList bool) {
		t.Helper()
		m, err := w.svc.MailboxOf(ctx, a, w.bobBox)
		if err != nil {
			t.Fatal(err)
		}
		list, err := w.svc.Mailboxes(ctx, a, "bobsite.example.com")
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range list {
			if v.ID == w.bobBox {
				return m.BackupExclusionOffered, v.BackupExclusionOffered
			}
		}
		t.Fatal("mailbox not listed")
		return
	}
	want := func(name string, sites, mail bool) {
		t.Helper()
		for _, a := range []Actor{bob, admin} {
			if v := site(a); v.BackupExclusionOffered != sites || listed(a).BackupExclusionOffered != sites {
				t.Fatalf("%s: site offered for %s %v, want %v", name, a.Name, v.BackupExclusionOffered, sites)
			}
			if one, inList := box(a); one != mail || inList != mail {
				t.Fatalf("%s: mailbox offered for %s %v/%v, want %v", name, a.Name, one, inList, mail)
			}
		}
		// Who may not change them is never offered the switches.
		if site(bobRead).BackupExclusionOffered || listed(bobRead).BackupExclusionOffered {
			t.Fatalf("%s: offered to a read-only token", name)
		}
		if one, inList := box(bobRead); one || inList {
			t.Fatalf("%s: mailbox offered to a read-only token", name)
		}
	}

	// A target that backs up everything.
	want("all parts", true, true)
	if !site(bob).Backups {
		t.Fatal("backups not available")
	}
	// Only mail: no switch for sites, but versions can still be looked for.
	if _, err := w.svc.UpdateBackupTarget(ctx, admin, w.target, BackupTargetChange{Parts: &[]string{"mail"}}); err != nil {
		t.Fatal(err)
	}
	want("mail only", false, true)
	if !site(bob).Backups {
		t.Fatal("backups no longer available with a target that does not back up sites")
	}
	// Only sites.
	if _, err := w.svc.UpdateBackupTarget(ctx, admin, w.target, BackupTargetChange{Parts: &[]string{"sites"}}); err != nil {
		t.Fatal(err)
	}
	want("sites only", true, false)
	// What is left out already keeps its switch, to be taken in again.
	if _, err := w.svc.SetMailboxBackupExcluded(ctx, bob, w.bobBox, true); err != nil {
		t.Fatal(err)
	}
	want("mailbox left out", true, true)
	// No target: nothing, except what is left out.
	if err := w.svc.RemoveBackupTarget(ctx, admin, w.target); err != nil {
		t.Fatal(err)
	}
	if site(bob).Backups {
		t.Fatal("backups available without targets")
	}
	want("no target, mailbox left out", false, true)
	v, err := w.svc.SetSiteBackupExcluded(ctx, bob, "bobsite", true)
	if err != nil || !v.BackupExclusionOffered {
		t.Fatalf("site left out %+v %v", v, err)
	}
	want("no target, both left out", true, true)
	m, err := w.svc.SetMailboxBackupExcluded(ctx, bob, w.bobBox, false)
	if err != nil || m.BackupExcluded || m.BackupExclusionOffered {
		t.Fatalf("mailbox taken in %+v %v", m, err)
	}
	want("no target, site left out", true, false)
}

// Leaving out is refused in plain words when the backup job could not take
// one more; taking in again always works. Sites and mailboxes are counted
// separately.
func TestBackupExclusionCap(t *testing.T) {
	ctx := context.Background()
	w := newRestoreWorld(t)
	old := maxExcluded
	maxExcluded = 1
	t.Cleanup(func() { maxExcluded = old })
	if _, err := w.svc.SetSiteBackupExcluded(ctx, bob, "bobsite", true); err != nil {
		t.Fatal(err)
	}
	_, err := w.svc.SetSiteBackupExcluded(ctx, bob, "bobother", true)
	if KindOf(err) != Conflict || !strings.Contains(err.Error(), "1 sites are left out of backups already") {
		t.Fatalf("%v", err)
	}
	// Repeating one that is left out already is no change.
	if _, err := w.svc.SetSiteBackupExcluded(ctx, bob, "bobsite", true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.SetMailboxBackupExcluded(ctx, bob, w.bobBox, true); err != nil {
		t.Fatalf("mailboxes counted with sites: %v", err)
	}
	_, err = w.svc.SetMailboxBackupExcluded(ctx, admin, w.rootBox, true)
	if KindOf(err) != Conflict || !strings.Contains(err.Error(), "mailboxes are left out of backups already") {
		t.Fatalf("%v", err)
	}
	if _, err := w.svc.SetSiteBackupExcluded(ctx, bob, "bobsite", false); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.SetSiteBackupExcluded(ctx, bob, "bobother", true); err != nil {
		t.Fatal(err)
	}
}

// A change that would make the job too large for the backup service is
// refused before it is stored (#194): what is stored and the job the
// backup service has stay as they were.
func TestBackupJobTooLarge(t *testing.T) {
	w := newSiteBackupWorld(t)
	ctx := context.Background()
	path := filepath.Join(w.svc.backups.cfg.Dir, worker.JobFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := maxJobSize
	maxJobSize = len(before)
	t.Cleanup(func() { maxJobSize = old })

	_, err = w.svc.SetSiteBackupExcluded(ctx, bob, "bobsite", true)
	if KindOf(err) != Conflict || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("%v", err)
	}
	if site, _ := w.svc.store.Site(ctx, "bobsite"); site.BackupExcluded {
		t.Fatal("left out although refused")
	}
	_, err = w.svc.SetBackupSchedule(ctx, admin, w.target, BackupSchedule{Times: []string{"01:00", "02:00", "03:00"}})
	if KindOf(err) != Conflict {
		t.Fatalf("%v", err)
	}
	if tg, _ := w.svc.store.BackupTarget(ctx, w.target); tg.Schedule != backupDefaultTime {
		t.Fatalf("schedule %q stored although refused", tg.Schedule)
	}
	_, err = w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "Second", Settings: s3Settings("b2")})
	if KindOf(err) != Conflict {
		t.Fatalf("%v", err)
	}
	if list, _ := w.svc.store.BackupTargets(ctx); len(list) != 1 {
		t.Fatalf("%d targets", len(list))
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("the job changed")
	}

	// A change that keeps it as large (or makes it smaller) goes through.
	if _, err := w.svc.SetBackupSchedule(ctx, admin, w.target, BackupSchedule{Times: []string{"04:00"}}); err != nil {
		t.Fatal(err)
	}
	maxJobSize = old
	if _, err := w.svc.SetSiteBackupExcluded(ctx, bob, "bobsite", true); err != nil {
		t.Fatal(err)
	}

	// A job that is too large already can still be made smaller: taking
	// the site in again goes through even though the job stays too large.
	grown, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	maxJobSize = len(grown) - 100
	if _, err := w.svc.SetSiteBackupExcluded(ctx, bob, "bobsite", false); err != nil {
		t.Fatal(err)
	}
	if site, _ := w.svc.store.Site(ctx, "bobsite"); site.BackupExcluded {
		t.Fatal("still left out")
	}
}

// The same for a mailbox left out of backups.
func TestBackupJobTooLargeMailbox(t *testing.T) {
	ctx := context.Background()
	w := newRestoreWorld(t)
	before, err := os.ReadFile(filepath.Join(w.svc.backups.cfg.Dir, worker.JobFile))
	if err != nil {
		t.Fatal(err)
	}
	old := maxJobSize
	maxJobSize = len(before)
	t.Cleanup(func() { maxJobSize = old })
	if _, err := w.svc.SetMailboxBackupExcluded(ctx, bob, w.bobBox, true); KindOf(err) != Conflict {
		t.Fatalf("%v", err)
	}
	if m, _ := w.svc.store.Mailbox(ctx, w.bobBox); m.BackupExcluded {
		t.Fatal("left out although refused")
	}
}
