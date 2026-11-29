package client

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// ID names one message: a mailbox's address, a folder's name, the folder's
// UIDVALIDITY and the message's UID.
type ID struct {
	Mailbox     string
	Folder      string
	UIDValidity uint32
	UID         uint32
}

// String is the opaque form "<mailbox>/<folder id>/<uidvalidity>/<uid>";
// the folder id is the folder's name in unpadded URL-safe base64 (folder
// names may contain "/").
func (id ID) String() string {
	return id.Mailbox + "/" + FolderID(id.Folder) + "/" + strconv.FormatUint(uint64(id.UIDValidity), 10) + "/" +
		strconv.FormatUint(uint64(id.UID), 10)
}

// FolderID is the opaque id of a folder name.
func FolderID(name string) string { return base64.RawURLEncoding.EncodeToString([]byte(name)) }

// ParseID reads an id made by ID.String. Addresses may contain "/", so the
// last three parts are taken from the right.
func ParseID(s string) (ID, error) {
	bad := invalid("%q is not a message id; use the ids search_messages and get_message return", cut(s, 80))
	if len(s) > 1024 {
		return ID{}, bad
	}
	parts := strings.Split(s, "/")
	if len(parts) < 4 {
		return ID{}, bad
	}
	n := len(parts)
	uid, err1 := strconv.ParseUint(parts[n-1], 10, 32)
	uv, err2 := strconv.ParseUint(parts[n-2], 10, 32)
	folder, err3 := base64.RawURLEncoding.DecodeString(parts[n-3])
	mailbox := strings.Join(parts[:n-3], "/")
	if err1 != nil || err2 != nil || err3 != nil || uid == 0 || mailbox == "" || len(folder) == 0 {
		return ID{}, bad
	}
	name, err := storage.NormalizeFolderName(string(folder))
	if err != nil {
		return ID{}, bad
	}
	return ID{Mailbox: strings.ToLower(mailbox), Folder: name, UIDValidity: uint32(uv), UID: uint32(uid)}, nil
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Folder roles.
const (
	RoleInbox   = "inbox"
	RoleSent    = "sent"
	RoleDrafts  = "drafts"
	RoleTrash   = "trash"
	RoleJunk    = "junk"
	RoleArchive = "archive"
)

func roleOf(f storage.Folder) string {
	if f.Name == storage.Inbox {
		return RoleInbox
	}
	switch f.SpecialUse {
	case storage.SpecialSent:
		return RoleSent
	case storage.SpecialDrafts:
		return RoleDrafts
	case storage.SpecialTrash:
		return RoleTrash
	case storage.SpecialJunk:
		return RoleJunk
	case storage.SpecialArchive:
		return RoleArchive
	}
	return ""
}

// Folder is one folder of a mailbox with its counts.
type Folder struct {
	ID     string
	Name   string
	Role   string // "" or one of the Role constants
	Total  int
	Unread int // for the caller (each reader's own in a shared mailbox)
}

// Folders lists the folders of a mailbox ("" for the own), INBOX first.
func (c *Client) Folders(ctx context.Context, mailbox string) ([]Folder, error) {
	t, _, err := c.resolve(mailbox)
	if err != nil {
		return nil, err
	}
	list, err := c.b.Store().ListFolders(ctx, t.sid())
	if err != nil {
		return nil, storeErr(err)
	}
	out := make([]Folder, 0, len(list))
	for _, f := range list {
		st, err := c.b.Store().FolderStatusAs(ctx, t.sid(), f.Name, t.reader)
		if errors.Is(err, storage.ErrNoFolder) {
			continue // deleted meanwhile
		} else if err != nil {
			return nil, err
		}
		out = append(out, Folder{ID: FolderID(f.Name), Name: f.Name, Role: roleOf(f), Total: st.Messages, Unread: st.Unseen})
	}
	return out, nil
}

// folderByName returns a folder of a mailbox (storage id).
func (c *Client) folder(ctx context.Context, sid, name string) (storage.Folder, error) {
	name, err := storage.NormalizeFolderName(name)
	if err != nil {
		return storage.Folder{}, invalid("this folder name is not allowed")
	}
	list, err := c.b.Store().ListFolders(ctx, sid)
	if err != nil {
		return storage.Folder{}, err
	}
	for _, f := range list {
		if f.Name == name {
			return f, nil
		}
	}
	return storage.Folder{}, ErrNotFound
}

// folderByRole returns the folder of a mailbox with a role, ErrNotFound if
// it has none.
func (c *Client) folderByRole(ctx context.Context, sid, role string) (storage.Folder, error) {
	list, err := c.b.Store().ListFolders(ctx, sid)
	if err != nil {
		return storage.Folder{}, err
	}
	for _, f := range list {
		if roleOf(f) == role {
			return f, nil
		}
	}
	return storage.Folder{}, ErrNotFound
}

// CreateFolder creates a folder in a mailbox; needs write.
func (c *Client) CreateFolder(ctx context.Context, mailbox, name string) error {
	t, _, err := c.resolve(mailbox)
	if err != nil {
		return err
	}
	if err := t.need(writeRight); err != nil {
		return err
	}
	name = strings.TrimRight(name, "/")
	if t.own && reserved(name) {
		return invalid("names under Shared/ with an address are kept for shared mailboxes")
	}
	return storeErr(c.b.Store().CreateFolder(ctx, t.sid(), name))
}

// RenameFolder renames a folder and those below it, as IMAP RENAME
// (renaming INBOX moves its messages to a new folder); needs write.
func (c *Client) RenameFolder(ctx context.Context, mailbox, from, to string) error {
	t, _, err := c.resolve(mailbox)
	if err != nil {
		return err
	}
	if err := t.need(writeRight); err != nil {
		return err
	}
	to = strings.TrimRight(to, "/")
	if t.own {
		from, err := storage.NormalizeFolderName(from)
		if err != nil {
			return invalid("this folder name is not allowed")
		}
		folders, err := c.b.Store().ListFolders(ctx, t.sid())
		if err != nil {
			return err
		}
		for _, f := range folders {
			if f.Name == from || strings.HasPrefix(f.Name, from+"/") {
				if reserved(to + strings.TrimPrefix(f.Name, from)) {
					return invalid("names under Shared/ with an address are kept for shared mailboxes")
				}
			}
		}
	}
	return storeErr(c.b.Store().RenameFolder(ctx, t.sid(), from, to))
}

// DeleteFolder deletes a folder with its messages (not those below it);
// needs write.
func (c *Client) DeleteFolder(ctx context.Context, mailbox, name string) error {
	t, _, err := c.resolve(mailbox)
	if err != nil {
		return err
	}
	if err := t.need(writeRight); err != nil {
		return err
	}
	return storeErr(c.b.Store().DeleteFolder(ctx, t.sid(), name))
}
