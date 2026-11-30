package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/panzerschrank"
)

// The worker package repeats the names of the parts of a snapshot.
func TestRepoPartNames(t *testing.T) {
	if worker.RepoDB != backup.DBFile || worker.RepoKey != panzerschrank.KeyFile || worker.RepoCaddy != backup.CaddyDir ||
		worker.RepoMail != backup.MailDir || worker.RepoSites != backup.SitesDir || worker.RepoMailTLS != backup.MailTLSDir || worker.RepoAppData != backup.AppDataDir ||
		worker.RepoDatabases != backup.DatabasesDir {
		t.Fatal("the names of the parts differ")
	}
}

func TestProgressTracker(t *testing.T) {
	now := time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)
	var got []worker.Progress
	pt := &progressTracker{names: []string{"ownpanel.db", "secret.key", "sites", "caddy", "mail-tls", "mail"},
		now: func() time.Time { return now }, every: 2 * time.Second, write: func(p worker.Progress) { got = append(got, p) }}
	pt.line([]byte(`{"part":"ownpanel.db","files":1,"bytes":10,"new_bytes":10,"uploaded":5}`))
	// Within 2 s: not written.
	now = now.Add(time.Second)
	pt.line([]byte(`{"part":"secret.key","files":2,"bytes":20,"new_bytes":20,"uploaded":5}`))
	now = now.Add(time.Second)
	pt.line([]byte(`{"part":"mail-tls","files":9,"bytes":90,"new_bytes":30,"uploaded":7}`))
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	if p := got[0]; p.Part != "panel" || len(p.Done) != 0 || p.Files != 1 || !p.Valid() {
		t.Fatalf("%+v", p)
	}
	if p := got[1]; p.Part != "certificates" || !slices.Equal(p.Done, []string{"panel", "sites"}) || p.Files != 9 || p.Uploaded != 7 ||
		!p.UpdatedAt.Equal(now) || !p.Valid() {
		t.Fatalf("%+v", p)
	}
	now = now.Add(time.Minute)
	pt.line([]byte(`{"part":"mail","files":10,"bytes":91,"new_bytes":31,"uploaded":8}`))
	if p := got[2]; p.Part != "mail" || !slices.Equal(p.Done, []string{"panel", "sites", "certificates"}) {
		t.Fatalf("%+v", p)
	}
	// Lines from the child that are not right are ignored.
	for _, bad := range []string{
		`{"part":"photos","files":1,"bytes":1,"new_bytes":1,"uploaded":1}`,
		`{"part":"mail","files":-1,"bytes":1,"new_bytes":1,"uploaded":1}`,
		`{"part":"mail","files":1,"bytes":1,"new_bytes":1,"uploaded":1,"extra":1}`,
		`{"part":"mail","files":1,"bytes":1,"new_bytes":1,"uploaded":1} {}`,
		`{"part":"mail","files":1e30,"bytes":1,"new_bytes":1,"uploaded":1}`,
		`{"part":"mail","files":1,"bytes":1,"new_bytes":1,"uploaded":2000000000000000000}`,
		`not json`,
	} {
		now = now.Add(time.Minute)
		pt.line([]byte(bad))
	}
	if len(got) != 3 {
		t.Fatalf("took a bad line: %+v", got[3:])
	}
}

func TestPartResults(t *testing.T) {
	sent := []string{"ownpanel.db", "secret.key", "caddy", "mail-tls", "mail", "app-data", "databases"}
	got := partResults([]backuprepo.PartSummary{
		{Name: "ownpanel.db", Files: 1, Bytes: 100, NewBytes: 100}, {Name: "secret.key", Files: 1, Bytes: 32},
		{Name: "caddy", Files: 3, Bytes: 30, NewBytes: 3}, {Name: "mail-tls", Files: 2, Bytes: 20}, {Name: "mail", Files: 5, Bytes: 50, NewBytes: 1},
		{Name: "databases", Files: 2, Bytes: 70}, {Name: "app-data", Files: 4, Bytes: 40, NewBytes: 4},
	}, sent)
	want := []worker.PartResult{{Name: "panel", Files: 2, Bytes: 132, NewBytes: 100}, {Name: "app-data", Files: 4, Bytes: 40, NewBytes: 4},
		{Name: "databases", Files: 2, Bytes: 70}, {Name: "mail", Files: 5, Bytes: 50, NewBytes: 1}, {Name: "certificates", Files: 5, Bytes: 50, NewBytes: 3}}
	if !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	for _, bad := range [][]backuprepo.PartSummary{
		{{Name: "sites", Files: 1}},
		{{Name: "mail", Files: -1}},
		{{Name: "mail", Files: 1}, {Name: "mail", Files: 1}},
	} {
		if got := partResults(bad, sent); got != nil {
			t.Errorf("kept %+v", got)
		}
	}
}

// The worker backs up the target's parts, leaves out the sites and
// mailboxes of the job, reports progress in status.json while it runs and
// the size of each part afterwards.
func TestBackupWorkerPartsAndProgress(t *testing.T) {
	e := newWorkerEnv(t)
	e.w.progressEvery = time.Nanosecond
	sealed, err := worker.SealJob(e.box, worker.Job{Version: worker.JobVersion, Key: e.key,
		ExcludeSites: []string{"blog"}, ExcludeMailboxes: []string{strings.Repeat("ab", 16), strings.Repeat("cd", 16)},
		Targets: []worker.JobTarget{{
			ID: "t1", Name: "S3", RepositoryID: e.repo, Retention: worker.Retention{Daily: 3}, Parts: []string{"panel", "mail"},
			Target: target.Config{Kind: target.S3, Region: "eu", Bucket: "b", AccessKeyID: "a", SecretAccessKey: "very-secret-key"},
		}}})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(e.panel, worker.JobFile), sealed, 0o600)
	e.w.parts = func(_ context.Context, sel partSelection) ([]sourcePart, error) {
		e.sels = append(e.sels, sel)
		return []sourcePart{{name: "ownpanel.db", file: true}, {name: "secret.key", file: true}, {name: "mail"}}, nil
	}
	var during worker.Status
	e.progress = func(onProgress func([]byte)) {
		onProgress([]byte(`{"part":"mail","files":3,"bytes":30,"new_bytes":4,"uploaded":2}`))
		during = e.status(t)
	}
	e.summary = &backuprepo.BackupSummary{SnapshotID: "snap1", Files: 5, Bytes: 50, Parts: []backuprepo.PartSummary{
		{Name: "ownpanel.db", Files: 1, Bytes: 10}, {Name: "secret.key", Files: 1, Bytes: 32}, {Name: "mail", Files: 3, Bytes: 8, NewBytes: 8}}}
	body, _ := worker.FormatRequest(worker.NewRunID(), "t1")
	os.WriteFile(filepath.Join(e.panel, worker.RequestFile), body, 0o640)
	if err := e.run(t); err != nil {
		t.Fatal(err)
	}
	if len(e.sels) != 1 || !slices.Equal(e.sels[0].parts, []string{"panel", "mail"}) || !slices.Equal(e.sels[0].excludeSites, []string{"blog"}) ||
		len(e.sels[0].excludeMailboxes) != 2 {
		t.Fatalf("selection %+v", e.sels)
	}
	if len(e.reqs) == 0 || !e.reqs[0].Progress {
		t.Fatal("the child was not asked for progress")
	}
	p := during.Running
	if p == nil || p.Progress == nil || p.Progress.Part != "mail" || !slices.Equal(p.Progress.Done, []string{"panel"}) || p.Progress.Files != 3 {
		t.Fatalf("status during the run: %+v", p)
	}
	st := e.status(t)
	if st.Running != nil || len(st.Runs) != 1 {
		t.Fatalf("%+v", st)
	}
	r := st.Runs[0]
	want := []worker.PartResult{{Name: "panel", Files: 2, Bytes: 42}, {Name: "mail", Files: 3, Bytes: 8, NewBytes: 8}}
	// The sites are not backed up, so none counts as left out.
	if r.Status != worker.Succeeded || !slices.Equal(r.Parts, want) || r.ExcludedSites != 0 || r.ExcludedMailboxes != 2 {
		t.Fatalf("%+v", r)
	}
}

func TestPartSelection(t *testing.T) {
	sel, err := selectionOf([]string{"sites"}, false, []string{"blog"}, []string{strings.Repeat("ab", 16)})
	if err != nil || !slices.Equal(sel.parts, []string{"panel", "sites"}) || sel.excludedSites() != 1 || sel.excludedMailboxes() != 0 {
		t.Fatalf("%+v %v", sel, err)
	}
	sel, _ = selectionOf(nil, true, nil, nil)
	if sel.has(worker.PartMail) || !sel.has(worker.PartCertificates) {
		t.Fatalf("%+v", sel)
	}
	if _, err := selectionOf([]string{"x"}, false, nil, nil); err == nil {
		t.Fatal("unknown part accepted")
	}
	// What backupParts reads for a choice of parts.
	data := t.TempDir()
	for _, d := range []string{"sites/blog", "mail-tls"} {
		os.MkdirAll(filepath.Join(data, d), 0o755)
	}
	os.WriteFile(filepath.Join(data, panzerschrank.KeyFile), make([]byte, 32), 0o600)
	names := func(sel partSelection) []string {
		t.Helper()
		parts, err := backupParts(context.Background(), data, filepath.Join(data, "no-mail"), filepath.Join(data, "no-caddy"), sel)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range parts {
			out = append(out, p.name)
		}
		return out
	}
	if got := names(partSelection{}); !slices.Equal(got, []string{"ownpanel.db", "secret.key", "sites", "mail-tls"}) {
		t.Fatalf("all: %v", got)
	}
	if got := names(partSelection{parts: []string{"panel", "certificates"}}); !slices.Equal(got, []string{"ownpanel.db", "secret.key", "mail-tls"}) {
		t.Fatalf("panel and certificates: %v", got)
	}
	if _, err := backupParts(context.Background(), data, "", "", partSelection{excludeSites: []string{"../x"}}); err == nil {
		t.Fatal("bad site name accepted")
	}
}

// The real child writes a progress line at the start of every part when
// asked; the worker's tracker takes them.
func TestRunChildProgressLines(t *testing.T) {
	ctx := context.Background()
	c := target.Config{Kind: target.Local, Dir: t.TempDir()}
	key := backuprepo.NewRecoveryKey().Reveal()
	if _, err := runTargetChild(ctx, targetRequest{Op: "init", Target: c, Key: key}, nil); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	writeFile(t, filepath.Join(data, "sites", "blog", "index.html"), "<h1>blog</h1>")
	writeFile(t, filepath.Join(data, "mail-tls", "cert.pem"), "CERT")
	writeFile(t, filepath.Join(data, "db"), "SQLite format 3\x00")
	parts := []sourcePart{
		{name: "ownpanel.db", file: true, write: func(w io.Writer) error { return readPath(w, filepath.Join(data, "db"), "", nil) }},
		{name: "sites", write: func(w io.Writer) error { return readPath(w, filepath.Join(data, "sites"), "sites", nil) }},
		{name: "mail-tls", write: func(w io.Writer) error { return readPath(w, filepath.Join(data, "mail-tls"), "mail-tls", nil) }},
	}
	req := targetRequest{Op: "run", Target: c, Key: key, Progress: true}
	for _, p := range parts {
		req.Parts = append(req.Parts, partSpec{Name: p.name, File: p.file})
	}
	var lines []string
	var got []worker.Progress
	pt := &progressTracker{names: []string{"ownpanel.db", "sites", "mail-tls"}, now: time.Now, every: time.Nanosecond,
		write: func(p worker.Progress) { got = append(got, p) }}
	resp, err := runTargetChildProgress(ctx, req, parts, func(b []byte) {
		lines = append(lines, string(b))
		time.Sleep(time.Millisecond) // each line its own time
		pt.line(b)
	})
	if err != nil || resp.Backup == nil {
		t.Fatalf("%+v %v", resp, err)
	}
	if len(lines) < 3 || len(got) != len(lines) {
		t.Fatalf("lines %q, taken %+v", lines, got)
	}
	last := got[len(got)-1]
	if last.Part != "certificates" || !slices.Equal(last.Done, []string{"panel", "sites"}) || last.Files != 3 {
		t.Fatalf("%+v", last)
	}
	if len(resp.Backup.Parts) != 3 || resp.Backup.Parts[1].Name != "sites" || resp.Backup.Parts[1].Files != 1 {
		t.Fatalf("%+v", resp.Backup.Parts)
	}
}
