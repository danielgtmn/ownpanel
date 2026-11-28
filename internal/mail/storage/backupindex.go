package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlitelib "modernc.org/sqlite/lib"
)

// Reading the index of one mailbox from a copy of mail.db that came out of
// a backup (the restore of a mailbox, #164). The copy is untrusted like
// everything from a backup target:
//
//   - it is opened read-only and immutable, with the schema not trusted
//     (no functions from it run), temporary data in memory, a bound on
//     the size of one value (backupIndexValue) and on the time
//     (backupIndexTime), so a crafted file cannot fill the disk or the
//     memory or keep the work busy for long;
//   - "folders" and "messages" must be plain tables (not views or virtual
//     tables) and the file may hold no views or triggers;
//   - only the columns read here are named, so a backup made before a
//     column was added still reads;
//   - only the rows of the one mailbox are read, page by page, every folder
//     name and flag is checked as if a client had sent it, identical flag
//     lists are kept once, and the amounts are bounded.

// Limits of ReadBackupIndex.
const (
	MaxBackupIndexFolders  = 10_000
	MaxBackupIndexMessages = 2_000_000
	backupIndexPage        = 1_000
	// maxBackupIndexFlagBytes bounds the distinct flag lists kept; past it
	// messages keep only their system flags.
	maxBackupIndexFlagBytes = 16 << 20
	// maxBackupKeywordsField: a longer keyword list of one message is not
	// read (a client can set at most 60 keywords of 100 bytes).
	maxBackupKeywordsField = 8 << 10
	// backupIndexValue bounds one value (and one row) SQLite reads from the
	// file. Real values are far smaller (names up to 255 bytes, keyword
	// lists up to maxBackupKeywordsField); a sort of a page keeps up to
	// backupIndexPage rows in memory, so this also bounds that.
	backupIndexValue = 64 << 10
	// backupIndexTime bounds reading the index (a file without the usual
	// indexes would make every page a full scan).
	backupIndexTime = 10 * time.Minute
)

// ErrBackupIndexTooLarge: the mailbox has more folders or messages than
// ReadBackupIndex reads.
var ErrBackupIndexTooLarge = errors.New("the mailbox in the backup has too many folders or messages")

// BackupIndex is what a copy of mail.db says about one mailbox.
type BackupIndex struct {
	// Folders are the mailbox's folders with a valid name, sorted by name.
	Folders []BackupFolder
	// Messages are the messages by the name of their file in
	// messages/<storage id>/. A file can be in several folders (a copy
	// shares it).
	Messages map[string][]BackupMessage
}

// BackupFolder is one folder of a mailbox in a backup.
type BackupFolder struct {
	Name       string
	SpecialUse string
	Subscribed bool
}

// BackupMessage is one message: its folder (an index into Folders), the
// received date and the flags (checked and canonical, \Deleted included).
// Messages with the same flags share the Flags slice: it must not be
// changed.
type BackupMessage struct {
	Folder int
	Date   time.Time
	Flags  []string
}

// Deleted tells whether the message was flagged \Deleted.
func (m BackupMessage) Deleted() bool { return slices.Contains(m.Flags, FlagDeleted) }

// ValidFileName tells whether name has the form of a message file.
func ValidFileName(name string) bool { return fileNameRe.MatchString(name) }

// ReadBackupIndex reads the folders and messages of the mailbox sid from
// the mail.db at file. The file is never written.
func ReadBackupIndex(ctx context.Context, file, sid string) (*BackupIndex, error) {
	if sid == "" || strings.ContainsAny(sid, "/\\\x00") {
		return nil, errors.New("not a valid storage id")
	}
	ctx, cancel := context.WithTimeout(ctx, backupIndexTime)
	defer cancel()
	q := "mode=ro&immutable=1&_pragma=query_only(1)&_pragma=trusted_schema(0)&_pragma=temp_store(2)&_pragma=cache_size(-8192)"
	dsn := (&url.URL{Scheme: "file", Path: file, RawQuery: q}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	// No single value (a name, a keyword list) larger than this is read.
	if _, err := sqlite.Limit(conn, sqlitelib.SQLITE_LIMIT_LENGTH, backupIndexValue); err != nil {
		return nil, err
	}
	if err := checkBackupSchema(ctx, conn); err != nil {
		return nil, err
	}
	folders, err := readBackupFolders(ctx, conn, sid)
	if err != nil {
		return nil, err
	}

	idx := &BackupIndex{Messages: map[string][]BackupMessage{}}
	byName := map[string]bool{}
	for _, f := range folders {
		name, err := NormalizeFolderName(f.name)
		if err != nil || byName[strings.ToLower(name)] {
			continue
		}
		byName[strings.ToLower(name)] = true
		use := f.use
		if !validSpecialUse(use) {
			use = ""
		}
		idx.Folders = append(idx.Folders, BackupFolder{Name: name, SpecialUse: use, Subscribed: f.subscribed})
	}
	slices.SortFunc(idx.Folders, func(a, b BackupFolder) int { return strings.Compare(a.Name, b.Name) })
	folderOf := map[string]int{}
	for _, f := range folders {
		name, err := NormalizeFolderName(f.name)
		if err != nil {
			continue
		}
		if i, ok := slices.BinarySearchFunc(idx.Folders, name, func(a BackupFolder, n string) int { return strings.Compare(a.Name, n) }); ok {
			if _, dup := folderOf[f.id]; !dup {
				folderOf[f.id] = i
			}
		}
	}

	fl := newFlagSets()
	count, last := 0, ""
	for {
		n, next, err := readBackupMessages(ctx, conn, sid, last, func(m backupMessageRow) error {
			count++
			if count > MaxBackupIndexMessages {
				return ErrBackupIndexTooLarge
			}
			fi, ok := folderOf[m.folderID]
			if !ok || !ValidFileName(m.file) {
				return nil
			}
			idx.Messages[m.file] = append(idx.Messages[m.file], BackupMessage{Folder: fi, Date: m.date, Flags: fl.of(m)})
			return nil
		})
		if err != nil {
			return nil, err
		}
		if n < backupIndexPage {
			break
		}
		if next <= last {
			return nil, errors.New("the index is not in order")
		}
		last = next
	}
	return idx, nil
}

// checkBackupSchema makes sure "folders" and "messages" are plain tables
// and nothing in the file runs code of its own when they are read.
func checkBackupSchema(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, `SELECT type, lower(name), coalesce(sql, '') FROM sqlite_master
		WHERE type IN ('view', 'trigger') OR lower(name) IN ('folders', 'messages')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	tables := 0
	for rows.Next() {
		var typ, name, def string
		if err := rows.Scan(&typ, &name, &def); err != nil {
			return err
		}
		if typ != "table" || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(def)), "CREATE VIRTUAL") {
			return fmt.Errorf("the index holds a %s %q, which is not read", typ, name)
		}
		tables++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if tables != 2 {
		return errors.New("the index has no table of folders or messages")
	}
	// Generated (hidden) columns would compute values on every read: the
	// real index has none.
	for _, t := range []string{"folders", "messages"} {
		var n int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_xinfo(?) WHERE hidden <> 0`, t).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("the index has computed columns in %q, which are not read", t)
		}
	}
	return nil
}

type backupFolderRow struct {
	id, name, use string
	subscribed    bool
}

func readBackupFolders(ctx context.Context, conn *sql.Conn, sid string) ([]backupFolderRow, error) {
	rows, err := conn.QueryContext(ctx, `SELECT id, name, special_use, subscribed FROM folders WHERE storage_id = ? LIMIT ?`,
		sid, MaxBackupIndexFolders+1)
	if err != nil {
		return nil, fmt.Errorf("read the folders: %w", err)
	}
	defer rows.Close()
	var out []backupFolderRow
	for rows.Next() {
		var f backupFolderRow
		var use sql.NullString
		var sub sql.NullInt64
		if err := rows.Scan(&f.id, &f.name, &use, &sub); err != nil {
			return nil, fmt.Errorf("read the folders: %w", err)
		}
		f.use, f.subscribed = use.String, sub.Int64 != 0
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the folders: %w", err)
	}
	if len(out) > MaxBackupIndexFolders {
		return nil, ErrBackupIndexTooLarge
	}
	return out, nil
}

type backupMessageRow struct {
	id, folderID, file                      string
	date                                    time.Time
	seen, answered, flagged, deleted, draft bool
	keywords                                string
}

// readBackupMessages reads one page of messages after the id last and
// calls fn for each; it returns how many it read and the last id.
func readBackupMessages(ctx context.Context, conn *sql.Conn, sid, last string, fn func(backupMessageRow) error) (int, string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT id, folder_id, file, internal_date, seen, answered, flagged, deleted, draft,
		CASE WHEN length(CAST(keywords AS BLOB)) <= ? THEN keywords ELSE NULL END
		FROM messages WHERE storage_id = ? AND id > ? ORDER BY id LIMIT ?`, maxBackupKeywordsField, sid, last, backupIndexPage)
	if err != nil {
		return 0, "", fmt.Errorf("read the messages: %w", err)
	}
	defer rows.Close()
	n, next := 0, last
	for rows.Next() {
		var m backupMessageRow
		var date sql.NullInt64
		var bits [5]sql.NullInt64
		var kws sql.NullString
		if err := rows.Scan(&m.id, &m.folderID, &m.file, &date, &bits[0], &bits[1], &bits[2], &bits[3], &bits[4], &kws); err != nil {
			return 0, "", fmt.Errorf("read the messages: %w", err)
		}
		m.date = time.UnixMicro(date.Int64).UTC()
		m.seen, m.answered, m.flagged, m.deleted, m.draft = bits[0].Int64 != 0, bits[1].Int64 != 0, bits[2].Int64 != 0, bits[3].Int64 != 0, bits[4].Int64 != 0
		m.keywords = kws.String
		n++
		next = m.id
		if err := fn(m); err != nil {
			return 0, "", err
		}
	}
	if err := rows.Err(); err != nil {
		return 0, "", fmt.Errorf("read the messages: %w", err)
	}
	return n, next, nil
}

// flagSets keeps each distinct flag list once, up to
// maxBackupIndexFlagBytes in all.
type flagSets struct {
	sets  map[string][]string
	bytes int
}

func newFlagSets() *flagSets { return &flagSets{sets: map[string][]string{}} }

// of returns a message's flags, keeping only keywords that are valid here.
func (s *flagSets) of(m backupMessageRow) []string {
	rec := messageRec{Seen: m.seen, Answered: m.answered, Flagged: m.flagged, Deleted: m.deleted, Draft: m.draft}
	system := flagsOf(rec)
	var kws []string
	if m.keywords != "" && m.keywords != "null" && json.Unmarshal([]byte(m.keywords), &kws) != nil {
		kws = nil
	}
	out := system
	for _, k := range kws {
		if validKeyword(k) && len(out) < 60 {
			out = append(out, k)
		}
	}
	if n, err := NormalizeFlags(out); err == nil {
		out = n
	} else {
		out = system
	}
	key := strings.Join(out, " ")
	if got, ok := s.sets[key]; ok {
		return got
	}
	if s.bytes+len(key) > maxBackupIndexFlagBytes {
		key = strings.Join(system, " ")
		if got, ok := s.sets[key]; ok {
			return got
		}
		out = system
	}
	out = slices.Clip(out)
	s.sets[key] = out
	s.bytes += len(key) + 16*len(out)
	return out
}

func validSpecialUse(use string) bool {
	switch use {
	case "", SpecialSent, SpecialDrafts, SpecialJunk, SpecialTrash, SpecialArchive:
		return true
	}
	return false
}
