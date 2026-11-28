package storage

import (
	"context"
	"database/sql"
	"fmt"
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

// backupDB makes a mail.db by hand with the given statements.
func backupDB(t *testing.T, stmts ...string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "mail.db")
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	return file
}

// An index of an older version, with only the columns that are read, still
// reads; flags that are no longer valid are dropped.
func TestReadBackupIndexOlderSchema(t *testing.T) {
	date := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	file := backupDB(t,
		`CREATE TABLE folders (id TEXT PRIMARY KEY, storage_id TEXT, name TEXT, special_use TEXT, subscribed INTEGER)`,
		`CREATE TABLE messages (id TEXT PRIMARY KEY, folder_id TEXT, storage_id TEXT, file TEXT, internal_date INTEGER,
			seen INTEGER, answered INTEGER, flagged INTEGER, deleted INTEGER, draft INTEGER, keywords TEXT)`,
		`INSERT INTO folders VALUES ('f1', '`+idA+`', 'INBOX', '', 1), ('f2', '`+idA+`', 'Old', '\Bogus', 0)`,
		fmt.Sprintf(`INSERT INTO messages VALUES ('m1', 'f1', '%s', '%s', %d, 1, 0, 0, 0, 0, '["$Work","bad keyword"]'),
			('m2', 'f2', '%s', '%s', %d, 0, 0, 0, 0, 0, NULL)`,
			idA, "1.0123456789abcdef", date.UnixMicro(), idA, "2.fedcba9876543210", date.UnixMicro()),
	)
	idx, err := ReadBackupIndex(context.Background(), file, idA)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Folders) != 2 || idx.Folders[1].SpecialUse != "" {
		t.Fatalf("folders = %+v", idx.Folders)
	}
	ms := idx.Messages["1.0123456789abcdef"]
	if len(ms) != 1 || !ms[0].Date.Equal(date) || !slices.Equal(ms[0].Flags, []string{"$Work", FlagSeen}) {
		t.Fatalf("messages = %+v", idx.Messages)
	}
}

// Views, virtual tables and triggers are not read.
func TestReadBackupIndexRefusesCraftedSchemas(t *testing.T) {
	msgs := `CREATE TABLE messages (id TEXT PRIMARY KEY, folder_id TEXT, storage_id TEXT, file TEXT, internal_date INTEGER,
		seen INTEGER, answered INTEGER, flagged INTEGER, deleted INTEGER, draft INTEGER, keywords TEXT)`
	folders := `CREATE TABLE folders (id TEXT PRIMARY KEY, storage_id TEXT, name TEXT, special_use TEXT, subscribed INTEGER)`
	for name, stmts := range map[string][]string{
		"view": {msgs, `CREATE VIEW folders AS WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r)
			SELECT 'x' AS id, '` + idA + `' AS storage_id, 'INBOX' AS name, '' AS special_use, 0 AS subscribed FROM r`},
		"trigger":           {msgs, folders, `CREATE TABLE other (x)`, `CREATE TRIGGER t AFTER INSERT ON other BEGIN SELECT 1; END`},
		"other view":        {msgs, folders, `CREATE VIEW v AS SELECT 1`},
		"missing":           {folders},
		"huge value":        {msgs, folders, `INSERT INTO folders VALUES ('f', '` + idA + `', hex(randomblob(600000)), '', 0)`},
		"value over 64 KiB": {msgs, folders, `INSERT INTO folders VALUES ('f', '` + idA + `', hex(randomblob(40000)), '', 0)`},
		"generated column": {folders, `CREATE TABLE messages (rid TEXT, id TEXT GENERATED ALWAYS AS (printf('%.*c', 900, 'a') || rid) VIRTUAL,
			folder_id TEXT, storage_id TEXT, file TEXT, internal_date INTEGER,
			seen INTEGER, answered INTEGER, flagged INTEGER, deleted INTEGER, draft INTEGER, keywords TEXT)`},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ReadBackupIndex(context.Background(), backupDB(t, stmts...), idA); err == nil {
				t.Error("read")
			}
		})
	}
}

// Many messages with the same flags share one flag list, and an over-long
// keyword list is not read.
func TestReadBackupIndexFlagLists(t *testing.T) {
	stmts := []string{
		`CREATE TABLE folders (id TEXT PRIMARY KEY, storage_id TEXT, name TEXT, special_use TEXT, subscribed INTEGER)`,
		`CREATE TABLE messages (id TEXT PRIMARY KEY, folder_id TEXT, storage_id TEXT, file TEXT, internal_date INTEGER,
			seen INTEGER, answered INTEGER, flagged INTEGER, deleted INTEGER, draft INTEGER, keywords TEXT)`,
		`INSERT INTO folders VALUES ('f1', '` + idA + `', 'INBOX', '', 1)`,
	}
	for i := range 3 {
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO messages VALUES ('m%d', 'f1', '%s', '%d.0123456789abcdef', 0, 1, 0, 0, 0, 0, '["$A"]')`, i, idA, i))
	}
	stmts = append(stmts, fmt.Sprintf(`INSERT INTO messages VALUES ('m9', 'f1', '%s', '%d.0123456789abcdef', 0, 1, 0, 0, 0, 0, '["%s"]')`,
		idA, 9, strings.Repeat("x", maxBackupKeywordsField)))
	idx, err := ReadBackupIndex(context.Background(), backupDB(t, stmts...), idA)
	if err != nil {
		t.Fatal(err)
	}
	a, b := idx.Messages[fmt.Sprintf("%d.0123456789abcdef", 0)][0].Flags, idx.Messages[fmt.Sprintf("%d.0123456789abcdef", 2)][0].Flags
	if !slices.Equal(a, []string{"$A", FlagSeen}) || &a[0] != &b[0] {
		t.Errorf("flags %v %v not shared", a, b)
	}
	if long := idx.Messages[fmt.Sprintf("%d.0123456789abcdef", 9)][0].Flags; !slices.Equal(long, []string{FlagSeen}) {
		t.Errorf("long keywords: %v", long)
	}
}
