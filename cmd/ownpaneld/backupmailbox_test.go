package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/depot/local"
	"github.com/danielgtmn/ownpanel/internal/backup"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
	"github.com/danielgtmn/ownpanel/internal/panel"
)

const (
	restoreSID   = "0123456789abcdef0123456789abcdef"
	restoreOther = "fedcba9876543210fedcba9876543210"
)

// A mailbox goes into a backup and comes out of it, through the child
// process, as a zip in the form of the mail service's export: every folder
// below the new one, flags and dates kept, deleted messages and other
// mailboxes left out, a file without an index entry in INBOX.
func TestRestoreMailboxChild(t *testing.T) {
	ctx := context.Background()
	mailDir := t.TempDir()
	st, err := storage.Open(mailDir, storage.Options{})
	if err != nil {
		t.Fatal(err)
	}
	date := time.Date(2026, 5, 1, 8, 30, 0, 0, time.UTC)
	add := func(sid, folder, body string, flags ...string) {
		t.Helper()
		if _, err := st.Append(ctx, sid, folder, strings.NewReader(body), storage.AppendOptions{Flags: flags, Date: date}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateFolder(ctx, restoreSID, "Projects/Alpha"); err != nil {
		t.Fatal(err)
	}
	add(restoreSID, "INBOX", "Subject: hello\r\n\r\nFrom here on\r\nbody\r\n", storage.FlagSeen, "$Forwarded")
	add(restoreSID, "Projects/Alpha", "Subject: alpha\r\n\r\nalpha\r\n", storage.FlagFlagged)
	add(restoreSID, "INBOX", "Subject: gone\r\n\r\nflagged deleted\r\n", storage.FlagDeleted)
	add(restoreOther, "INBOX", "Subject: not yours\r\n\r\nother mailbox\r\n")
	st.Close()
	// A message file the index does not know (arrived after its copy).
	stray := filepath.Join(mailDir, "messages", restoreSID, "1700000000000000000.0123456789abcdef")
	if err := os.WriteFile(stray, []byte("Subject: stray\r\n\r\nstray\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// And something that is not a message file.
	os.WriteFile(filepath.Join(mailDir, "messages", restoreSID, "notes.txt"), []byte("x"), 0o600)

	targetDir := t.TempDir()
	cfg := target.Config{Kind: target.Local, Dir: targetDir}
	key := backuprepo.NewRecoveryKey()
	s, _ := local.New(targetDir)
	r, err := backuprepo.Init(ctx, s, key, backuprepo.Options{})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := r.Backup(ctx, []backuprepo.Part{{Name: backup.MailDir, Tar: func(w io.Writer) error { return backup.WriteMail(w, mailDir) }}}, backuprepo.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}

	work := t.TempDir()
	var progress []panel.BackupMailboxProgress
	arch, err := childTargets{}.RestoreMailbox(ctx, cfg, key.Reveal(), panel.BackupMailboxRequest{
		Snapshot: sum.SnapshotID, StorageID: restoreSID, Folder: "Restored 2026-11-28", WorkDir: work,
	}, func(p panel.BackupMailboxProgress) { progress = append(progress, p) })
	if err != nil {
		t.Fatal(err)
	}
	if arch.Messages != 3 || arch.Deleted != 1 || arch.Unindexed != 1 || arch.NoIndex || arch.Folders != 3 {
		t.Fatalf("archive %+v", arch)
	}
	if len(progress) == 0 || progress[len(progress)-1].Messages != 3 {
		t.Errorf("progress %+v", progress)
	}
	if filepath.Dir(filepath.Dir(arch.Zip)) != work {
		t.Fatalf("zip at %s, not in a folder in %s", arch.Zip, work)
	}

	zr, err := zip.OpenReader(arch.Zip)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	files := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = string(b)
	}
	var man struct {
		Format  string `json:"format"`
		Folders []struct {
			Name, Path, SpecialUse string
			Subscribed             bool
			Messages               int
		} `json:"folders"`
	}
	if err := json.Unmarshal([]byte(files["manifest.json"]), &man); err != nil || man.Format != "ownpanel-mail-export" {
		t.Fatalf("manifest %q: %v", files["manifest.json"], err)
	}
	byName := map[string]int{}
	for _, f := range man.Folders {
		byName[f.Name] = f.Messages
		if f.SpecialUse != "" || !f.Subscribed {
			t.Errorf("folder %+v", f)
		}
		if !strings.HasPrefix(f.Name+"/", "Restored 2026-11-28/") {
			t.Errorf("folder %q is not below the new folder", f.Name)
		}
	}
	for name, n := range map[string]int{"Restored 2026-11-28": 0, "Restored 2026-11-28/INBOX": 1, "Restored 2026-11-28/Projects/Alpha": 1,
		"Restored 2026-11-28/Sent": 0, "Restored 2026-11-28/INBOX (2)": 1} {
		if got, ok := byName[name]; !ok || got != n {
			t.Errorf("folder %q: %d messages (present %v); manifest %+v", name, got, ok, man.Folders)
		}
	}
	inbox := files["Restored 2026-11-28/INBOX.mbox"]
	for _, want := range []string{"From MAILER-DAEMON Fri May  1 08:30:00 2026\r\n", "Status: RO\r\n", "X-Keywords: $Forwarded\r\n", ">From here on\r\n"} {
		if !strings.Contains(inbox, want) {
			t.Errorf("INBOX lacks %q:\n%s", want, inbox)
		}
	}
	if !strings.Contains(files["Restored 2026-11-28/Projects/Alpha.mbox"], "X-Status: F\r\n") {
		t.Error("the flag of the alpha message is lost")
	}
	all := strings.Join([]string{inbox, files["Restored 2026-11-28/Projects/Alpha.mbox"], files["Restored 2026-11-28/INBOX (2).mbox"]}, "")
	if strings.Contains(all, "not yours") || strings.Contains(all, "flagged deleted") || !strings.Contains(all, "Subject: stray") {
		t.Errorf("wrong messages in the zip:\n%s", all)
	}

	// Another mailbox that has no mail in the backup.
	_, err = childTargets{}.RestoreMailbox(ctx, cfg, key.Reveal(), panel.BackupMailboxRequest{
		Snapshot: sum.SnapshotID, StorageID: "00000000000000000000000000000001", Folder: "Restored", WorkDir: work,
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "holds no mail of this mailbox") {
		t.Fatalf("mailbox without mail: %v", err)
	}
	// Bad requests are refused before anything is read.
	for _, req := range []panel.BackupMailboxRequest{
		{Snapshot: sum.SnapshotID, StorageID: "../x", Folder: "Restored", WorkDir: work},
		{Snapshot: sum.SnapshotID, StorageID: restoreSID, Folder: "a/b", WorkDir: work},
		{Snapshot: sum.SnapshotID, StorageID: restoreSID, Folder: "INBOX", WorkDir: work},
		{Snapshot: sum.SnapshotID, StorageID: restoreSID, Folder: "Restored", WorkDir: "relative"},
	} {
		if _, err := (childTargets{}).RestoreMailbox(ctx, cfg, key.Reveal(), req, nil); err == nil {
			t.Errorf("%+v was accepted", req)
		}
	}
	// Only the folder of the first restore is left in the work folder.
	if entries, _ := os.ReadDir(work); len(entries) != 1 {
		t.Errorf("%d entries in the work folder", len(entries))
	}
}
