package panel

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	if _, err := w.svc.UpdateBackupTarget(ctx, admin, w.target, BackupTargetChange{Parts: &[]string{"certificates"}}); err != nil {
		t.Fatal(err)
	}
	got, err = w.svc.SiteBackupVersions(ctx, bob, "bobsite")
	if err != nil || len(got.Problems) != 1 || !strings.Contains(got.Problems[0].Error, "does not back up the files of sites") {
		t.Fatalf("%+v %v", got, err)
	}
}

// The switch is offered where it applies: a target backs up sites and the
// person may change the site, or it is left out already. Site keeps
// Backups for any target.
func TestBackupExclusionOffered(t *testing.T) {
	ctx := context.Background()
	w := newSiteBackupWorld(t)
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
	want := func(name string, sites bool) {
		t.Helper()
		for _, a := range []Actor{bob, admin} {
			if v := site(a); v.BackupExclusionOffered != sites || listed(a).BackupExclusionOffered != sites {
				t.Fatalf("%s: site offered for %s %v, want %v", name, a.Name, v.BackupExclusionOffered, sites)
			}
		}
		// Who may not change it is never offered the switch.
		if site(bobRead).BackupExclusionOffered || listed(bobRead).BackupExclusionOffered {
			t.Fatalf("%s: offered to a read-only token", name)
		}
	}

	// A target that backs up everything.
	want("all parts", true)
	if !site(bob).Backups {
		t.Fatal("backups not available")
	}
	// Only certificates: no switch for sites, but versions can still be
	// looked for.
	if _, err := w.svc.UpdateBackupTarget(ctx, admin, w.target, BackupTargetChange{Parts: &[]string{"certificates"}}); err != nil {
		t.Fatal(err)
	}
	want("certificates only", false)
	if !site(bob).Backups {
		t.Fatal("backups no longer available with a target that does not back up sites")
	}
	// Only sites.
	if _, err := w.svc.UpdateBackupTarget(ctx, admin, w.target, BackupTargetChange{Parts: &[]string{"sites"}}); err != nil {
		t.Fatal(err)
	}
	want("sites only", true)
	// No target: nothing, except what is left out.
	if err := w.svc.RemoveBackupTarget(ctx, admin, w.target); err != nil {
		t.Fatal(err)
	}
	if site(bob).Backups {
		t.Fatal("backups available without targets")
	}
	want("no target", false)
	v, err := w.svc.SetSiteBackupExcluded(ctx, bob, "bobsite", true)
	if err != nil || !v.BackupExclusionOffered {
		t.Fatalf("site left out %+v %v", v, err)
	}
	want("no target, site left out", true)
}

// Leaving out is refused in plain words when the backup job could not take
// one more; taking in again always works.
func TestBackupExclusionCap(t *testing.T) {
	ctx := context.Background()
	w := newSiteBackupWorld(t)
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
