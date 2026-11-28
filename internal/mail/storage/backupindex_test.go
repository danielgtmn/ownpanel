package storage

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/store"
)

func TestReadBackupIndex(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := open(t, dir, 0)
	date := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if err := s.CreateFolder(ctx, idA, "Projects/2026"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSubscribed(ctx, idA, "Projects/2026", true); err != nil {
		t.Fatal(err)
	}
	r1, err := s.Append(ctx, idA, "INBOX", strings.NewReader("Subject: one\r\n\r\nx\r\n"), AppendOptions{Flags: []string{FlagSeen, "$Forwarded"}, Date: date})
	if err != nil {
		t.Fatal(err)
	}
	appendMsg(t, s, idA, "Projects/2026", "Subject: two\r\n\r\ny\r\n", FlagFlagged, FlagDeleted)
	appendMsg(t, s, idB, "INBOX", "Subject: other mailbox\r\n\r\nz\r\n")
	// A copy shares the file between two folders.
	if _, err := s.Copy(ctx, idA, "INBOX", []uint32{r1.UID}, "Projects/2026"); err != nil {
		t.Fatal(err)
	}

	// Read a copy, as the backup makes it.
	cp := filepath.Join(t.TempDir(), "mail.db")
	if err := store.VacuumInto(filepath.Join(dir, dbName), cp); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(cp)
	idx, err := ReadBackupIndex(ctx, cp, idA)
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(cp); string(after) != string(before) {
		t.Error("reading the index changed the file")
	}
	var names []string
	for _, f := range idx.Folders {
		names = append(names, f.Name)
	}
	if !slices.Contains(names, "INBOX") || !slices.Contains(names, "Projects/2026") || !slices.Contains(names, "Sent") {
		t.Fatalf("folders = %v", names)
	}
	total, deleted, shared := 0, 0, 0
	for file, ms := range idx.Messages {
		if !ValidFileName(file) {
			t.Errorf("bad file name %q", file)
		}
		if len(ms) == 2 {
			shared++
		}
		for _, m := range ms {
			total++
			if m.Deleted() {
				deleted++
			}
			if idx.Folders[m.Folder].Name == "INBOX" {
				if !m.Date.Equal(date) || !slices.Equal(m.Flags, []string{"$Forwarded", FlagSeen}) {
					t.Errorf("INBOX message: %v %v", m.Date, m.Flags)
				}
			}
		}
	}
	if total != 3 || deleted != 1 || shared != 1 {
		t.Errorf("total %d, deleted %d, shared %d", total, deleted, shared)
	}
	for _, f := range idx.Folders {
		if f.Name == "Projects/2026" && !f.Subscribed {
			t.Error("subscription lost")
		}
		if f.Name == "Sent" && f.SpecialUse != SpecialSent {
			t.Error("special use lost")
		}
	}

	// The other mailbox sees only its own message.
	other, err := ReadBackupIndex(ctx, cp, idB)
	if err != nil || len(other.Messages) != 1 {
		t.Fatalf("other mailbox: %v %v", other, err)
	}
	// Unknown mailbox: empty, no error.
	none, err := ReadBackupIndex(ctx, cp, "00000000000000000000000000000000")
	if err != nil || len(none.Messages) != 0 || len(none.Folders) != 0 {
		t.Fatalf("unknown mailbox: %v %v", none, err)
	}
	if _, err := ReadBackupIndex(ctx, cp, "../x"); err == nil {
		t.Error("a bad storage id was accepted")
	}
	// Not a database.
	junk := filepath.Join(t.TempDir(), "junk.db")
	os.WriteFile(junk, []byte("not a database at all, just text"), 0o600)
	if _, err := ReadBackupIndex(ctx, junk, idA); err == nil {
		t.Error("junk was read as an index")
	}
}
