package transfer

import (
	"bufio"
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// A zip built with ExportZip (what the restore of a mailbox from a backup
// hands over) imports below its new folder with flags and dates, never into
// the special folders, and a second import of it adds nothing.
func TestExportZipImport(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	mbox := func(msgs ...func(w *bufio.Writer)) *bytes.Buffer {
		var b bytes.Buffer
		w := bufio.NewWriter(&b)
		for _, m := range msgs {
			m(w)
		}
		w.Flush()
		return &b
	}
	msg := func(body string, flags ...string) func(w *bufio.Writer) {
		return func(w *bufio.Writer) {
			if err := WriteMboxMessage(w, strings.NewReader(body), d, flags); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Bob has mail of his own in INBOX and Sent: it stays as it is.
	_, err := e.store.Append(ctx, idBob, "INBOX", strings.NewReader("Subject: current\r\n\r\nnow\r\n"), storage.AppendOptions{})
	must(t, err)

	var buf bytes.Buffer
	z := NewExportZip(&buf, time.Now())
	must(t, z.Folder("Restored 2026-11-28", true, 0, nil))
	must(t, z.Folder("Restored 2026-11-28/INBOX", true, 2, mbox(
		msg("Subject: old\r\n\r\nFrom the start\r\n", storage.FlagSeen, "$Forwarded"),
		msg("Subject: unread\r\n\r\nx\r\n"))))
	must(t, z.Folder("Restored 2026-11-28/Sent", true, 1, mbox(msg("Subject: sent\r\n\r\nx\r\n", storage.FlagSeen, storage.FlagAnswered))))
	must(t, z.Folder("Restored 2026-11-28/Junk", true, 1, mbox(msg("Subject: junk\r\n\r\nx\r\n"))))
	must(t, z.Folder("Restored 2026-11-28/Empty", true, 0, nil))
	must(t, z.Close())

	j := e.upload(idBob, "restore.zip", buf.Bytes())
	if j.State != config.ImportReady || j.Check == nil {
		t.Fatalf("scan %+v", j)
	}
	var folders []string
	for _, f := range j.Check.Folders {
		if f.SpecialUse != "" || !strings.HasPrefix(f.Local, "Restored 2026-11-28") {
			t.Errorf("folder %+v", f)
		}
		folders = append(folders, f.Remote)
	}
	if _, err := e.m.Resume(ctx, idBob, j.ID, config.ImportResume{Choices: config.ImportChoices{Folders: folders}}); err != nil {
		t.Fatal(err)
	}
	j = e.wait(idBob, j.ID, config.ImportDone, config.ImportFailed)
	if j.State != config.ImportDone || j.Copied != 4 || j.Failed != 0 {
		t.Fatalf("import %+v", j)
	}
	got := e.messages(idBob)
	if len(got["INBOX"]) != 1 || len(got["Sent"]) != 0 || len(got["Junk"]) != 0 {
		t.Errorf("special folders changed: %v", got)
	}
	if len(got["Restored 2026-11-28/INBOX"]) != 2 || len(got["Restored 2026-11-28/Junk"]) != 1 || len(got["Restored 2026-11-28/Sent"]) != 1 {
		t.Errorf("restored folders: %v", got)
	}
	m := e.message(idBob, "Restored 2026-11-28/INBOX", 0)
	if !slices.Equal(m.Flags, []string{"$Forwarded", storage.FlagSeen}) || !m.InternalDate.Equal(d) {
		t.Errorf("flags %v, date %v", m.Flags, m.InternalDate)
	}
	if body := e.body(m); body != "Subject: old\r\n\r\nFrom the start\r\n" {
		t.Errorf("body %q", body)
	}
	fs, _ := e.store.ListFolders(ctx, idBob)
	found := map[string]bool{}
	for _, f := range fs {
		found[f.Name] = f.Subscribed
	}
	if !found["Restored 2026-11-28"] || !found["Restored 2026-11-28/Empty"] {
		t.Errorf("folders %v", found)
	}

	// The same restore again adds nothing.
	j = e.upload(idBob, "restore.zip", buf.Bytes())
	if _, err := e.m.Resume(ctx, idBob, j.ID, config.ImportResume{Choices: config.ImportChoices{Folders: folders}}); err != nil {
		t.Fatal(err)
	}
	j = e.wait(idBob, j.ID, config.ImportDone, config.ImportFailed)
	if j.Copied != 0 || j.Skipped != 4 {
		t.Fatalf("again %+v", j)
	}
}
