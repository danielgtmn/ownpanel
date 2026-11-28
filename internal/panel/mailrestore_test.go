package panel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/mail/config"
)

const restoreZip = "PK pretend this is the zip of a mailbox"

// RestoreMailbox makes fakeTargets a BackupMailboxes: it writes a small
// "zip" where the child would, or fails with mailboxFail; mailboxGate, when
// set, holds it until closed.
func (f *fakeTargets) RestoreMailbox(ctx context.Context, c target.Config, key string, req BackupMailboxRequest, progress func(BackupMailboxProgress)) (BackupMailboxArchive, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "mailbox "+req.Snapshot+" "+req.StorageID+" "+req.Folder)
	gate, fail, leave := f.mailboxGate, f.mailboxFail, f.mailboxLeave
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return BackupMailboxArchive{}, ctx.Err()
		}
	}
	if fail != nil {
		if leave {
			os.MkdirTemp(req.WorkDir, "mailbox-") // a child that stopped halfway
		}
		return BackupMailboxArchive{}, fail
	}
	progress(BackupMailboxProgress{Messages: 3, Bytes: 300})
	dir, err := os.MkdirTemp(req.WorkDir, "mailbox-")
	if err != nil {
		return BackupMailboxArchive{}, err
	}
	zip := filepath.Join(dir, "restore.zip")
	if err := os.WriteFile(zip, []byte(restoreZip), 0o600); err != nil {
		return BackupMailboxArchive{}, err
	}
	return BackupMailboxArchive{Zip: zip, Size: int64(len(restoreZip)), Messages: 3, Bytes: 300, Folders: 1, Deleted: 1, Renamed: 2}, nil
}

// restoreMail is the mail service whose import of an upload gets checked
// and then done when it is looked at. The zip holds INBOX below the new
// folder, a folder too deep, and names that would lead elsewhere.
type restoreMail struct {
	*transferMail
	targets *fakeTargets
}

func (r restoreMail) ImportJob(ctx context.Context, sid, id string) (config.ImportJob, error) {
	j, err := r.transferMail.ImportJob(ctx, sid, id)
	if err != nil {
		return j, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch j.State {
	case config.ImportUploading:
		r.targets.mu.Lock()
		last := r.targets.calls[len(r.targets.calls)-1]
		r.targets.mu.Unlock()
		top := strings.SplitN(last, " ", 4)[3]
		j.State = config.ImportReady
		j.Check = &config.ImportCheck{Messages: 3, Folders: []config.ImportFolder{
			{Remote: top + "/INBOX", Local: top + "/INBOX", Messages: 3, Selected: true},
			{Remote: top + "/Deep", Local: "", Note: config.ImportNoteTooMany},
			{Remote: "[Gmail]/Sent", Local: "Sent", Messages: 1, Selected: true},
			{Remote: top + "x/INBOX", Local: top + "x/INBOX", Messages: 1, Selected: true},
		}}
	case config.ImportWaiting:
		j.State, j.Messages, j.Copied, j.Skipped = config.ImportDone, 3, 2, 1
	}
	r.jobs[id] = j
	return j, nil
}

type restoreWorld struct {
	*mailWorld
	tm      *transferMail
	targets *fakeTargets
	target  string
	work    string
}

func newRestoreWorld(t *testing.T) *restoreWorld {
	t.Helper()
	w, tm := newTransferWorld(t)
	ft := &fakeTargets{places: map[string]fakePlace{}}
	w.svc.mail = restoreMail{tm, ft}
	w.svc.backups = newBackups(BackupConfig{Dir: t.TempDir(), Targets: ft})
	work := t.TempDir()
	w.svc.gitTempDir = work
	old := mailRestorePoll
	mailRestorePoll = time.Millisecond
	t.Cleanup(func() { mailRestorePoll = old })
	added, err := w.svc.AddBackupTarget(context.Background(), admin, BackupTargetInput{Name: "Storage box", Settings: sftpSettings()})
	if err != nil {
		t.Fatal(err)
	}
	return &restoreWorld{mailWorld: w, tm: tm, targets: ft, target: added.Target.ID, work: work}
}

func snapID(t time.Time) string { return t.UTC().Format("20060102T150405Z") + "-0123456789abcdef" }

func (w *restoreWorld) wait(t *testing.T, a Actor, box string) MailRestore {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := w.svc.MailRestoreOf(context.Background(), a, box)
		if err != nil {
			t.Fatal(err)
		}
		if r != nil && r.FinishedAt != nil {
			return *r
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the restore did not finish")
	return MailRestore{}
}

func (w *restoreWorld) activity(t *testing.T, action string) []string {
	t.Helper()
	list, err := w.svc.store.Activities(context.Background(), 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range list {
		if a.Action == action {
			out = append(out, a.Actor+"|"+a.Target+"|"+a.Detail)
		}
	}
	return out
}

func TestMailRestore(t *testing.T) {
	ctx := context.Background()
	w := newRestoreWorld(t)
	m, _ := w.svc.store.Mailbox(ctx, w.bobBox)
	after, before := m.CreatedAt.Add(24*time.Hour), m.CreatedAt.Add(-24*time.Hour)
	w.targets.snaps = []BackupSnapshot{
		{ID: snapID(before), Time: before, Parts: []string{"ownpanel.db", "mail"}},
		{ID: snapID(after), Time: after, Parts: []string{"ownpanel.db", "mail"}},
		{ID: snapID(after.Add(time.Hour)), Time: after.Add(time.Hour), Parts: []string{"ownpanel.db"}},
		{ID: snapID(after.Add(2 * time.Hour)), Time: after.Add(2 * time.Hour), Parts: []string{"mail"}, Error: "damaged"},
	}

	list, err := w.svc.MailboxBackupList(ctx, bob, w.bobBox)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Backups) != 1 || list.Backups[0].Snapshot != snapID(after) || list.Backups[0].TargetName != "Storage box" || len(list.Unavailable) != 0 {
		t.Fatalf("backups %+v", list)
	}

	// Bad choices.
	for _, in := range []MailRestoreInput{
		{Target: w.target, Snapshot: snapID(after), Folder: "a/b"},
		{Target: w.target, Snapshot: snapID(after), Folder: "inbox"},
		{Target: w.target, Snapshot: snapID(after), Folder: "x\x01y"},
		{Target: w.target, Snapshot: snapID(after), Folder: strings.Repeat("x", 101)},
		{Target: w.target, Snapshot: snapID(after), Folder: strings.Repeat("€", 70)}, // 70 characters, 210 bytes
		{Target: w.target, Snapshot: snapID(before)},
		{Target: w.target, Snapshot: "not-a-snapshot"},
		{Target: "nope", Snapshot: snapID(after)},
		{Snapshot: snapID(after)},
	} {
		if _, err := w.svc.RestoreMailbox(ctx, bob, w.bobBox, in); err == nil {
			t.Errorf("%+v was accepted", in)
		}
	}

	r, err := w.svc.RestoreMailbox(ctx, bob, w.bobBox, MailRestoreInput{Target: w.target, Snapshot: snapID(after)})
	if err != nil {
		t.Fatal(err)
	}
	if r.Folder != "Restored 2026-11-25" || r.Address != "info@bobsite.example.com" || r.TargetName != "Storage box" {
		t.Fatalf("restore %+v", r)
	}
	done := w.wait(t, bob, w.bobBox)
	if done.State != RestoreDone || done.Copied != 2 || done.Skipped != 1 || done.Messages != 3 || done.LeftOut != 1 || done.Renamed != 2 ||
		done.Sent != int64(len(restoreZip)) || done.Import == nil || done.Error != "" {
		t.Fatalf("restore %+v", done)
	}
	w.tm.mu.Lock()
	parts, resumes := strings.Join(w.tm.parts, ""), w.tm.resumes
	w.tm.mu.Unlock()
	if parts != restoreZip {
		t.Errorf("handed over %q", parts)
	}
	if len(resumes) != 1 || !slices.Equal(resumes[0].Choices.Folders, []string{"Restored 2026-11-25/INBOX"}) {
		t.Errorf("import started with %+v", resumes)
	}
	if !slices.Contains(w.targets.calls, "mailbox "+snapID(after)+" "+m.StorageID+" Restored 2026-11-25") {
		t.Errorf("calls %v", w.targets.calls)
	}
	if entries, _ := os.ReadDir(w.work); len(entries) != 0 {
		t.Errorf("the work folder was not cleaned up: %v", entries)
	}
	if got := w.activity(t, "mail.mailbox.restored"); len(got) != 1 || !strings.Contains(got[0], "info@bobsite.example.com") ||
		!strings.Contains(got[0], "2 copied, 1 already there, 0 failed") || !strings.Contains(got[0], "Storage box") {
		t.Errorf("activity %v", got)
	}
	if got := w.activity(t, "mail.mailbox.restore-started"); len(got) != 1 {
		t.Errorf("activity %v", got)
	}

	// Cancelling a finished restore does not change it.
	wantKind(t, w.svc.CancelMailRestore(ctx, bob, w.bobBox), NotFound)
	if r, _ := w.svc.MailRestoreOf(ctx, bob, w.bobBox); r.State != RestoreDone || r.Error != "" {
		t.Fatalf("restore after cancel %+v", r)
	}

	// A chosen folder name is kept.
	r, err = w.svc.RestoreMailbox(ctx, bob, w.bobBox, MailRestoreInput{Target: w.target, Snapshot: snapID(after), Folder: "  From the backup  "})
	if err != nil || r.Folder != "From the backup" {
		t.Fatalf("%+v %v", r, err)
	}
	w.wait(t, bob, w.bobBox)
}

// The list of backups is made once for a while per mailbox.
func TestMailboxBackupListIsKept(t *testing.T) {
	ctx := context.Background()
	w := newRestoreWorld(t)
	m, _ := w.svc.store.Mailbox(ctx, w.bobBox)
	after := m.CreatedAt.Add(time.Hour)
	w.targets.snaps = []BackupSnapshot{{ID: snapID(after), Time: after, Parts: []string{"mail"}}}
	lists := func() int {
		w.targets.mu.Lock()
		defer w.targets.mu.Unlock()
		n := 0
		for _, c := range w.targets.calls {
			if strings.HasPrefix(c, "list ") {
				n++
			}
		}
		return n
	}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if l, err := w.svc.MailboxBackupList(ctx, bob, w.bobBox); err != nil || len(l.Backups) != 1 {
				t.Errorf("%+v %v", l, err)
			}
		})
	}
	wg.Wait()
	if n := lists(); n != 1 {
		t.Errorf("targets listed %d times", n)
	}
	// An admin has a list of their own; a while later it is made again.
	if _, err := w.svc.MailboxBackupList(ctx, admin, w.bobBox); err != nil || lists() != 2 {
		t.Fatalf("admin: %v, %d lists", err, lists())
	}
	w.now = w.now.Add(mailboxBackupListFresh)
	if _, err := w.svc.MailboxBackupList(ctx, bob, w.bobBox); err != nil || lists() != 3 {
		t.Fatalf("later: %v, %d lists", err, lists())
	}
}

// The work folder goes, whatever happens: a child that stopped halfway, or
// a mail server that does not take the mail.
func TestMailRestoreCleansUp(t *testing.T) {
	ctx := context.Background()
	w := newRestoreWorld(t)
	m, _ := w.svc.store.Mailbox(ctx, w.bobBox)
	snap := snapID(m.CreatedAt.Add(time.Hour))
	w.targets.mailboxFail, w.targets.mailboxLeave = errors.New("killed"), true
	if _, err := w.svc.RestoreMailbox(ctx, bob, w.bobBox, MailRestoreInput{Target: w.target, Snapshot: snap}); err != nil {
		t.Fatal(err)
	}
	if r := w.wait(t, bob, w.bobBox); r.State != RestoreFailed {
		t.Fatalf("restore %+v", r)
	}
	if entries, _ := os.ReadDir(w.work); len(entries) != 0 {
		t.Errorf("after a failed child: %v", entries)
	}
	w.targets.mu.Lock()
	w.targets.mailboxFail, w.targets.mailboxLeave = nil, false
	w.targets.mu.Unlock()
	w.tm.mu.Lock()
	w.tm.err = errors.New("mail server down")
	w.tm.mu.Unlock()
	if _, err := w.svc.RestoreMailbox(ctx, bob, w.bobBox, MailRestoreInput{Target: w.target, Snapshot: snap}); err != nil {
		t.Fatal(err)
	}
	if r := w.wait(t, bob, w.bobBox); r.State != RestoreFailed {
		t.Fatalf("restore %+v", r)
	}
	if entries, _ := os.ReadDir(w.work); len(entries) != 0 {
		t.Errorf("after the mail server failed: %v", entries)
	}
}

func TestMailRestoreFailsAndCancels(t *testing.T) {
	ctx := context.Background()
	w := newRestoreWorld(t)
	m, _ := w.svc.store.Mailbox(ctx, w.bobBox)
	snap := snapID(m.CreatedAt.Add(time.Hour))

	// The child fails; the target's password never shows.
	w.targets.mailboxFail = &worker.TargetError{Code: worker.CodeUnreachable, Msg: "sftp: connect: dial tcp with hunter2-pass: connection refused"}
	if _, err := w.svc.RestoreMailbox(ctx, bob, w.bobBox, MailRestoreInput{Target: w.target, Snapshot: snap}); err != nil {
		t.Fatal(err)
	}
	r := w.wait(t, bob, w.bobBox)
	if r.State != RestoreFailed || strings.Contains(r.Error, "hunter2") || strings.Contains(r.Error, "dial") || !strings.Contains(r.Error, "cannot be reached") {
		t.Fatalf("restore %+v", r)
	}
	if got := w.activity(t, "mail.mailbox.restore-failed"); len(got) != 1 || strings.Contains(got[0], "hunter2") {
		t.Errorf("activity %v", got)
	}

	// Technical text the panel cannot sort stays in the log.
	w.targets.mailboxFail = errors.New("fetch the mail index: sqlite: 0xdeadbeef")
	if _, err := w.svc.RestoreMailbox(ctx, bob, w.bobBox, MailRestoreInput{Target: w.target, Snapshot: snap}); err != nil {
		t.Fatal(err)
	}
	if r := w.wait(t, bob, w.bobBox); r.State != RestoreFailed || strings.Contains(r.Error, "0xdeadbeef") || !strings.Contains(r.Error, "server log") {
		t.Fatalf("restore %+v", r)
	}

	// One restore per mailbox at a time; it can be cancelled.
	w.targets.mu.Lock()
	w.targets.mailboxFail, w.targets.mailboxGate = nil, make(chan struct{})
	w.targets.mu.Unlock()
	if _, err := w.svc.RestoreMailbox(ctx, bob, w.bobBox, MailRestoreInput{Target: w.target, Snapshot: snap}); err != nil {
		t.Fatal(err)
	}
	_, err := w.svc.RestoreMailbox(ctx, bob, w.bobBox, MailRestoreInput{Target: w.target, Snapshot: snap})
	wantKind(t, err, Conflict)
	if err := w.svc.CancelMailRestore(ctx, bob, w.bobBox); err != nil {
		t.Fatal(err)
	}
	r = w.wait(t, bob, w.bobBox)
	if r.State != RestoreCancelled {
		t.Fatalf("restore %+v", r)
	}
	wantKind(t, w.svc.CancelMailRestore(ctx, bob, w.bobBox), NotFound)
	if got := w.activity(t, "mail.mailbox.restore-cancelled"); len(got) != 1 {
		t.Errorf("activity %v", got)
	}
}

func TestMailRestorePermissions(t *testing.T) {
	ctx := context.Background()
	F, N, U := Forbidden, NotFound, Unauthenticated
	actors := []struct {
		name string
		a    Actor
		own  Kind // on bob's mailbox
		root Kind // on the admin's mailbox
	}{
		{"admin", admin, ok, ok},
		{"admin write token", rootWriteTok, ok, ok},
		{"member", bob, ok, N},
		{"member read token", bobRead, F, N},
		{"member site token", bobLimited, F, F},
		{"admin read token", rootRead, F, F},
		{"nobody", nobody, U, U},
		{"system", System, F, F},
	}
	for _, ac := range actors {
		for _, other := range []bool{false, true} {
			name := ac.name
			want := ac.own
			if other {
				name, want = name+"/admin's mailbox", ac.root
			}
			t.Run(name, func(t *testing.T) {
				w := newRestoreWorld(t)
				box := w.bobBox
				if other {
					box = w.rootBox
				}
				m, _ := w.svc.store.Mailbox(ctx, box)
				snap := snapID(m.CreatedAt.Add(time.Hour))
				w.targets.snaps = []BackupSnapshot{{ID: snap, Time: m.CreatedAt.Add(time.Hour), Parts: []string{"mail"}}}
				check := func(what string, err error) {
					t.Helper()
					if want == ok {
						if err != nil {
							t.Fatalf("%s: want success, got %v", what, err)
						}
						return
					}
					if KindOf(err) != want {
						t.Fatalf("%s: want %v, got %v (%v)", what, want, KindOf(err), err)
					}
				}
				_, err := w.svc.MailboxBackupList(ctx, ac.a, box)
				check("list", err)
				_, err = w.svc.RestoreMailbox(ctx, ac.a, box, MailRestoreInput{Target: w.target, Snapshot: snap})
				check("restore", err)
				if want == ok {
					w.wait(t, ac.a, box)
				}
			})
		}
	}
}
