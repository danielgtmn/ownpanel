package panel

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/store"
)

func TestBackupTargetParts(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	added, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(added.Target.Parts, worker.AllParts) {
		t.Fatalf("default parts %v", added.Target.Parts)
	}
	second, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "Box", Settings: s3Settings("b2"), Parts: []string{"mail"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(second.Target.Parts, []string{"panel", "mail"}) {
		t.Fatalf("panel is always backed up: %v", second.Target.Parts)
	}
	_, err = w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "Bad", Settings: s3Settings("b3"), Parts: []string{"mail", "photos"}})
	wantKind(t, err, Invalid)

	id := second.Target.ID
	tg, err := w.svc.UpdateBackupTarget(ctx, admin, id, BackupTargetChange{Parts: &[]string{"certificates", "sites"}})
	if err != nil || !slices.Equal(tg.Parts, []string{"panel", "sites", "certificates"}) {
		t.Fatalf("%v %v", tg.Parts, err)
	}
	_, err = w.svc.UpdateBackupTarget(ctx, admin, id, BackupTargetChange{Parts: &[]string{"x"}})
	wantKind(t, err, Invalid)
	_, err = w.svc.UpdateBackupTarget(ctx, bob, id, BackupTargetChange{Parts: &[]string{"mail"}})
	wantKind(t, err, Forbidden)
	// A change of the name only keeps the parts.
	name := "Box 2"
	if tg, err = w.svc.UpdateBackupTarget(ctx, admin, id, BackupTargetChange{Name: &name}); err != nil || len(tg.Parts) != 3 {
		t.Fatalf("%v %v", tg.Parts, err)
	}
	if a := w.activity(t, "backup.target_update"); len(a) != 2 || !strings.Contains(a[len(a)-1].Detail+a[0].Detail, "backs up panel, sites, certificates") {
		t.Fatalf("%+v", a)
	}
	job := w.job(t)
	for _, jt := range job.Targets {
		want := worker.AllParts
		if jt.ID == id {
			want = []string{"panel", "sites", "certificates"}
		}
		if !slices.Equal(jt.Parts, want) {
			t.Errorf("job parts of %s: %v", jt.Name, jt.Parts)
		}
	}
}

func TestBackupExclusions(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	if _, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1")}); err != nil {
		t.Fatal(err)
	}
	// Sites: like changing the site's settings.
	for _, c := range []struct {
		a    Actor
		site string
		want Kind
	}{
		{bobRead, "bobsite", Forbidden}, {rootRead, "bobsite", Forbidden}, {bobLimited, "bobother", NotFound},
		{bob, "rootsite", NotFound}, {nobody, "bobsite", Unauthenticated}, {bob, "nope", NotFound},
	} {
		_, err := w.svc.SetSiteBackupExcluded(ctx, c.a, c.site, true)
		wantKind(t, err, c.want)
	}
	site, err := w.svc.SetSiteBackupExcluded(ctx, bobLimited, "bobsite", true)
	if err != nil || !site.BackupExcluded {
		t.Fatalf("%+v %v", site, err)
	}
	if _, err := w.svc.SetSiteBackupExcluded(ctx, admin, "bobother", true); err != nil {
		t.Fatal(err)
	}
	// Again: no change, no second entry.
	if _, err := w.svc.SetSiteBackupExcluded(ctx, bob, "bobsite", true); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.svc.Site(ctx, bob, "bobsite"); !got.BackupExcluded {
		t.Fatal("not shown on the site")
	}
	if a := w.activity(t, "site.backup_excluded"); len(a) != 2 || !strings.HasPrefix(a[0].Detail, "on") {
		t.Fatalf("%+v", a)
	}

	// Mailboxes: like managing the mailbox.
	box, err := w.svc.CreateMailbox(ctx, bob, "bobsite.example.com", MailboxInput{LocalPart: "anna", Password: "mailbox-password-2"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		a    Actor
		want Kind
	}{{bobRead, Forbidden}, {rootRead, Forbidden}, {nobody, Unauthenticated}} {
		_, err := w.svc.SetMailboxBackupExcluded(ctx, c.a, box.ID, true)
		if KindOf(err) != c.want && KindOf(err) != NotFound {
			t.Errorf("%+v: %v", c.a, err)
		}
	}
	if _, err := w.svc.SetMailboxBackupExcluded(ctx, admin, "nope", true); KindOf(err) != NotFound {
		t.Fatal(err)
	}
	mb, err := w.svc.SetMailboxBackupExcluded(ctx, bob, box.ID, true)
	if err != nil || !mb.BackupExcluded {
		t.Fatalf("%+v %v", mb, err)
	}
	list, _ := w.svc.Mailboxes(ctx, bob, "bobsite.example.com")
	if i := slices.IndexFunc(list, func(m Mailbox) bool { return m.ID == box.ID }); i < 0 || !list[i].BackupExcluded {
		t.Fatal("not shown in the list")
	}
	if a := w.activity(t, "mailbox.backup_excluded"); len(a) != 1 || a[0].Target != "anna@bobsite.example.com" {
		t.Fatalf("%+v", a)
	}
	m, _ := w.svc.store.Mailbox(ctx, box.ID)
	job := w.job(t)
	if !slices.Equal(job.ExcludeSites, []string{"bobother", "bobsite"}) || !slices.Equal(job.ExcludeMailboxes, []string{m.StorageID}) {
		t.Fatalf("job %v %v", job.ExcludeSites, job.ExcludeMailboxes)
	}

	// Off again; a deleted site is no longer left out.
	if _, err := w.svc.SetMailboxBackupExcluded(ctx, bob, box.ID, false); err != nil {
		t.Fatal(err)
	}
	// (The web server of this world cannot be updated: NotSynced.)
	if err := w.svc.DeleteSite(ctx, bob, "bobother"); err != nil && KindOf(err) != NotSynced {
		t.Fatal(err)
	}
	job = w.job(t)
	if !slices.Equal(job.ExcludeSites, []string{"bobsite"}) || len(job.ExcludeMailboxes) != 0 {
		t.Fatalf("job %v %v", job.ExcludeSites, job.ExcludeMailboxes)
	}
	if a := w.activity(t, "mailbox.backup_excluded"); len(a) != 2 || !strings.HasPrefix(a[0].Detail, "off") {
		t.Fatalf("%+v", a)
	}
}

func TestBackupProgressAndPartSizes(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	added, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	id := added.Target.ID
	start := w.now.Add(-time.Hour)
	ok := worker.Result{ID: worker.NewRunID(), Target: id, Trigger: worker.TriggerManual, Status: worker.Succeeded, StartedAt: start,
		FinishedAt: start.Add(time.Minute), SnapshotID: "20261125T110000Z-0123456789abcdef", Files: 10, Bytes: 4096,
		Parts:         []worker.PartResult{{Name: "panel", Files: 2, Bytes: 96, NewBytes: 96}, {Name: "mail", Files: 8, Bytes: 4000, NewBytes: 10}},
		ExcludedSites: 1, ExcludedMailboxes: 2}
	// Right after the start: no progress yet, no backup worked before.
	run := &worker.Running{ID: worker.NewRunID(), Target: id, Trigger: worker.TriggerSchedule, StartedAt: w.now.Add(-time.Minute)}
	w.writeStatus(t, worker.Status{Running: run})
	tg, err := w.svc.BackupTarget(ctx, admin, id)
	if err != nil || tg.Running == nil || tg.Running.Progress != nil || tg.Running.ExpectedFiles != nil {
		t.Fatalf("%+v %v", tg.Running, err)
	}
	run.Progress = &worker.Progress{Part: "mail", Done: []string{"panel"}, Files: 4, Bytes: 100, NewBytes: 5, Uploaded: 3, UpdatedAt: w.now}
	w.writeStatus(t, worker.Status{Running: run, Runs: []worker.Result{ok}})
	if _, err := w.svc.BackupStatus(ctx, admin); err != nil { // takes the results in
		t.Fatal(err)
	}
	tg, _ = w.svc.BackupTarget(ctx, admin, id)
	p := tg.Running.Progress
	if p == nil || p.Part != "mail" || !slices.Equal(p.Done, []string{"panel"}) || p.Files != 4 || tg.Running.ExpectedFiles == nil || *tg.Running.ExpectedFiles != 10 {
		t.Fatalf("%+v", tg.Running)
	}
	last := tg.LastRun
	if last == nil || len(last.Parts) != 2 || last.Parts[1].Name != "mail" || last.Parts[1].Bytes != 4000 || last.ExcludedSites != 1 || last.ExcludedMailboxes != 2 {
		t.Fatalf("%+v", last)
	}
	runs, _ := w.svc.BackupRuns(ctx, admin, id, 0)
	if len(runs) != 1 || len(runs[0].Parts) != 2 {
		t.Fatalf("%+v", runs)
	}
	if a := w.activity(t, "backup.run"); len(a) != 1 || !strings.Contains(a[0].Detail, "parts panel, mail") || !strings.Contains(a[0].Detail, "2 mailboxes left out") {
		t.Fatalf("%+v", a)
	}
	// A progress the worker should not have written is not shown.
	run.Progress = &worker.Progress{Part: "photos", UpdatedAt: w.now}
	w.writeStatus(t, worker.Status{Running: run})
	if tg, _ = w.svc.BackupTarget(ctx, admin, id); tg.Running == nil || tg.Running.Progress != nil {
		t.Fatalf("%+v", tg.Running)
	}
	// A failed run has no part sizes: an empty list, not null.
	if v := backupRunView(&store.BackupRun{Status: store.BackupFailed}); v.Parts == nil {
		t.Fatal("nil parts")
	}
}
