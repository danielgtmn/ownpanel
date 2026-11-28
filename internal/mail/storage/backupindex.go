package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/danielgtmn/ablage"
	"github.com/danielgtmn/ablage/sqlstore"
)

// Reading the index of one mailbox from a copy of mail.db that came out of
// a backup (the restore of a mailbox, #164). The copy is untrusted like
// everything from a backup target: it is opened read-only and immutable, only
// the rows of the one mailbox are read, page by page, every folder name and
// flag is checked as if a client had sent it, and the amounts are bounded.

// Limits of ReadBackupIndex.
const (
	MaxBackupIndexFolders  = 10_000
	MaxBackupIndexMessages = 5_000_000
	backupIndexPage        = 10_000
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
	dsn := (&url.URL{Scheme: "file", Path: file, RawQuery: "mode=ro&immutable=1&_pragma=query_only(1)&_pragma=foreign_keys(1)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	st, err := sqlstore.New(db, sqlstore.SQLite)
	if err != nil {
		return nil, err
	}
	r, err := newRepos(st)
	if err != nil {
		return nil, err
	}

	folders, err := r.folders.Find(ctx, ablage.Query{Where: ablage.Eq("storage_id", sid), Limit: MaxBackupIndexFolders + 1})
	if err != nil {
		return nil, fmt.Errorf("read the folders: %w", err)
	}
	if len(folders) > MaxBackupIndexFolders {
		return nil, ErrBackupIndexTooLarge
	}
	idx := &BackupIndex{Messages: map[string][]BackupMessage{}}
	byName := map[string]bool{}
	for _, f := range folders {
		name, err := NormalizeFolderName(f.Name)
		if err != nil || byName[strings.ToLower(name)] {
			continue
		}
		byName[strings.ToLower(name)] = true
		use := f.SpecialUse
		if !validSpecialUse(use) {
			use = ""
		}
		idx.Folders = append(idx.Folders, BackupFolder{Name: name, SpecialUse: use, Subscribed: f.Subscribed})
	}
	slices.SortFunc(idx.Folders, func(a, b BackupFolder) int { return strings.Compare(a.Name, b.Name) })
	folderOf := map[string]int{}
	for _, f := range folders {
		name, err := NormalizeFolderName(f.Name)
		if err != nil {
			continue
		}
		if i, ok := slices.BinarySearchFunc(idx.Folders, name, func(a BackupFolder, n string) int { return strings.Compare(a.Name, n) }); ok {
			if _, dup := folderOf[f.ID]; !dup {
				folderOf[f.ID] = i
			}
		}
	}

	count, last := 0, ""
	for {
		where := ablage.Eq("storage_id", sid)
		if last != "" {
			where = ablage.And(where, ablage.Gt("id", last))
		}
		page, err := r.messages.Find(ctx, ablage.Query{Where: where, OrderBy: []ablage.Order{ablage.Asc("id")}, Limit: backupIndexPage})
		if err != nil {
			return nil, fmt.Errorf("read the messages: %w", err)
		}
		for _, m := range page {
			count++
			if count > MaxBackupIndexMessages {
				return nil, ErrBackupIndexTooLarge
			}
			fi, ok := folderOf[m.FolderID]
			if !ok || !ValidFileName(m.File) || m.StorageID != sid {
				continue
			}
			idx.Messages[m.File] = append(idx.Messages[m.File], BackupMessage{Folder: fi, Date: m.InternalDate, Flags: backupFlags(m)})
		}
		if len(page) < backupIndexPage {
			break
		}
		next := page[len(page)-1].ID
		if next <= last {
			return nil, errors.New("the index is not in order")
		}
		last = next
	}
	return idx, nil
}

// backupFlags returns a message's flags, keeping only keywords that are
// valid here.
func backupFlags(m messageRec) []string {
	kws := m.Keywords
	m.Keywords = nil
	out := flagsOf(m)
	for _, k := range kws {
		if validKeyword(k) && len(out) < 60 {
			out = append(out, k)
		}
	}
	if n, err := NormalizeFlags(out); err == nil {
		return n
	}
	return flagsOf(messageRec{Seen: m.Seen, Answered: m.Answered, Flagged: m.Flagged, Deleted: m.Deleted, Draft: m.Draft})
}

func validSpecialUse(use string) bool {
	switch use {
	case "", SpecialSent, SpecialDrafts, SpecialJunk, SpecialTrash, SpecialArchive:
		return true
	}
	return false
}
