// Package client is what a mail program can do with a mailbox, for programs
// that are not IMAP clients: the mailbox's MCP endpoint (package mcpd) now,
// the webmail later (wiki/Groupware-Architecture.md, G7 and G6). It knows
// nothing about MCP or HTTP.
//
// A Client acts for one signed-in mailbox (a signin.Grant) and reaches the
// mailboxes IMAP would let it reach: its own, and those it has a grant on
// with the read right (shared and delegated mailboxes). Rights are those of
// IMAP (internal/mail/imapd/shared.go), read from the current directory on
// every call, never cached:
//
//   - read lists, searches and reads, and copies out;
//   - write changes the mailbox: flags, moving, deleting, folders, drafts;
//     a reader with read only may still set its own read state in a
//     shared mailbox;
//   - manage is needed for another mailbox's out-of-office reply.
//
// In a shared mailbox \Seen is each reader's own (storage.MessagesAs and
// friends), as in IMAP. A mailbox the caller may not see answers
// ErrNotFound, like one that does not exist.
//
// Messages are untrusted: everything read from them is bounded in size and
// returned as data; callers must present it as such.
//
// Message ids are opaque strings "<mailbox>/<folder id>/<uidvalidity>/<uid>"
// (see ParseID): a folder that was deleted and created again, or renamed,
// makes old ids answer ErrNotFound rather than name another message.
//
// Composing and sending (G7b, send.go) use the same Draft and build as
// SaveDraft; messages go out through the submission pipeline.
package client

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/rules"
	"github.com/danielgtmn/ownpanel/internal/mail/signin"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Limits.
const (
	// MaxIDs is the most message ids one call takes.
	MaxIDs = 1000
	// PageSize is how many messages a search returns at most per page.
	PageSize = 50
	// SearchBytes and SearchTime bound one search call (and one thread
	// lookup); a cursor continues where it stopped.
	SearchBytes = 256 << 20
	SearchTime  = 10 * time.Second
	// MaxTextBytes is the most text of a message returned by Message.
	MaxTextBytes = 200 << 10
	// MaxAttachmentBytes is the largest attachment returned by Attachment.
	MaxAttachmentBytes = 10 << 20
	// MaxThread is the most messages Thread returns.
	MaxThread = 100
)

// Errors. Callers show ErrInvalid's text (an *InvalidError) as it is.
var (
	ErrNotFound  = errors.New("not found")
	ErrForbidden = errors.New("you may only read this mailbox")
	ErrNotManage = errors.New("you may not manage this mailbox's settings")
	ErrOverQuota = errors.New("the mailbox is full")
	ErrDiskFull  = errors.New("the server is short of storage, try again later")
	ErrTooLarge  = errors.New("the message is too large")
	ErrExists    = errors.New("a folder of that name exists already")
	// ErrBusy: Options.Touch refused another mailbox (its request limit).
	ErrBusy = errors.New("too many requests for this mailbox; wait a few minutes")
	// ErrHandWritten: the mailbox's filters were written in a mail program;
	// the simple settings cannot change them without replacing them.
	ErrHandWritten = errors.New("this mailbox's filters were written in a mail program; change the out-of-office reply there or in the account page")
)

// InvalidError is a mistake in the caller's input, with a text for people.
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

func invalid(format string, args ...any) error {
	return &InvalidError{Msg: fmt.Sprintf(format, args...)}
}

// Backend is what a Client needs of the mail service (*server.Server).
type Backend interface {
	Directory() *directory.Directory
	Store() *storage.Store
}

// RulesBackend is what out-of-office needs (*server.Server).
type RulesBackend interface {
	MailRules(ctx context.Context, storageID string) (config.MailRules, error)
	UpdateRules(ctx context.Context, storageID string, replace bool, fn func(*rules.Settings) error) (config.MailRules, error)
}

// Options configure a Client.
type Options struct {
	// Reachable, when set, hides mailboxes other than the own one for which
	// it is false (the MCP endpoint: the domain owner's switch).
	Reachable func(*config.Mailbox) bool
	// FreeBytes reports free disk space; nil means Store.FreeBytes. Below
	// MinFreeBytes nothing new is stored (as IMAP APPEND).
	FreeBytes    func() (int64, error)
	MinFreeBytes int64
	// SearchBytes and SearchTime bound one search; 0 means the constants
	// of the same names (tests lower them).
	SearchBytes int64
	SearchTime  time.Duration
	// Touch, when set, is called once per Client for every other mailbox
	// (shared or delegated) a call reaches, before it is used: the MCP
	// endpoint counts it against that mailbox's request limit. An error
	// (ErrBusy) refuses the call.
	Touch func(storageID string) error
	// Now is the clock (tests); nil means time.Now.
	Now func() time.Time
}

// Client acts for one signed-in mailbox, for one request (it remembers
// which mailboxes it touched).
type Client struct {
	b    Backend
	g    signin.Grant
	opts Options

	mu      sync.Mutex
	touched map[string]error

	// expungeFn is expunge (tests replace it).
	expungeFn func(ctx context.Context, g *group) ([]uint32, error)
}

// New returns a Client for the mailbox of g. The caller has checked g
// (signin.Valid) for this request.
func New(b Backend, g signin.Grant, opts Options) *Client {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.FreeBytes == nil {
		opts.FreeBytes = b.Store().FreeBytes
	}
	if opts.MinFreeBytes == 0 {
		opts.MinFreeBytes = 1 << 30
	}
	c := &Client{b: b, g: g, opts: opts, touched: map[string]error{}}
	c.expungeFn = c.expunge
	return c
}

// touch runs Options.Touch once for another mailbox.
func (c *Client) touch(sid string) error {
	if c.opts.Touch == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	err, done := c.touched[sid]
	if !done {
		err = c.opts.Touch(sid)
		c.touched[sid] = err
	}
	return err
}

const writeRight = config.Write

// Address is the signed-in mailbox's address.
func (c *Client) Address() string { return c.g.Address }

// own is the signed-in mailbox's storage id.
func (c *Client) own() string { return c.g.StorageID }

// target is a mailbox the caller reaches, with its rights.
type target struct {
	box    *config.Mailbox
	own    bool
	rights config.Rights
	// reader is the caller's storage id when the mailbox keeps a read
	// state per reader (a shared mailbox), else "".
	reader string
}

func (t target) sid() string { return t.box.StorageID }

func (t target) need(r config.Rights) error {
	if !t.rights.Has(r) {
		if r == config.Manage {
			return ErrNotManage
		}
		return ErrForbidden
	}
	return nil
}

// resolve maps an address ("" for the own mailbox) to a mailbox the caller
// may read.
func (c *Client) resolve(addr string) (target, *directory.Directory, error) {
	dir := c.b.Directory()
	addr = directory.Normalize(addr)
	if addr == "" || addr == c.g.Address {
		m, ok := dir.MailboxByStorageID(c.own())
		if !ok {
			return target{}, dir, ErrNotFound
		}
		return target{box: m, own: true, rights: config.AllRights}, dir, nil
	}
	m, ok := dir.Mailbox(addr)
	if !ok || m.StorageID == c.own() {
		return target{}, dir, ErrNotFound
	}
	r := dir.Rights(m.StorageID, c.own())
	if !r.Has(config.Read) || (c.opts.Reachable != nil && !c.opts.Reachable(m)) {
		return target{}, dir, ErrNotFound
	}
	if err := c.touch(m.StorageID); err != nil {
		return target{}, dir, err
	}
	t := target{box: m, rights: r}
	if m.NoSignIn() {
		t.reader = c.own()
	}
	return t, dir, nil
}

// Mailbox is a mailbox the caller reaches.
type Mailbox struct {
	Address     string
	DisplayName string
	// Own: the signed-in mailbox.
	Own bool
	// Shared: a shared mailbox (each reader has its own read state);
	// otherwise a personal one, the own or delegated.
	Shared bool
	// Rights are the right names (config.RightRead, …).
	Rights []string
	// SendAs are the addresses the caller may send as from this mailbox
	// (its address and aliases), SendOnBehalf the address it may send on
	// behalf of (Send).
	SendAs       []string
	SendOnBehalf []string
}

// Mailboxes lists the own mailbox first, then the others the caller may
// read, sorted by address.
func (c *Client) Mailboxes(ctx context.Context) ([]Mailbox, error) {
	dir := c.b.Directory()
	me, ok := dir.MailboxByStorageID(c.own())
	if !ok {
		return nil, ErrNotFound
	}
	out := []Mailbox{c.mailboxView(dir, me, config.AllRights, true)}
	for _, a := range dir.Access(c.own()) {
		if !a.Rights.Has(config.Read) || (c.opts.Reachable != nil && !c.opts.Reachable(a.Mailbox)) {
			continue
		}
		out = append(out, c.mailboxView(dir, a.Mailbox, a.Rights, false))
	}
	return out, nil
}

func (c *Client) mailboxView(dir *directory.Directory, m *config.Mailbox, r config.Rights, own bool) Mailbox {
	v := Mailbox{Address: m.Address, DisplayName: m.DisplayName, Own: own, Shared: m.Shared(),
		Rights: r.Names(), SendAs: []string{}, SendOnBehalf: []string{}}
	me, _ := dir.MailboxByStorageID(c.own())
	if me == nil {
		return v
	}
	candidates := []string{m.Address}
	for _, a := range dir.Config().Aliases {
		if l, _, _ := config.SplitAddress(a.Address); l != "*" {
			candidates = append(candidates, a.Address)
		}
	}
	for _, addr := range candidates {
		mode, owner := dir.SendMode(me, addr)
		if owner == nil || owner.StorageID != m.StorageID {
			continue
		}
		switch mode {
		case directory.SendOwn, directory.SendAsGrant:
			v.SendAs = append(v.SendAs, addr)
		case directory.SendOnBehalfGrant:
			v.SendOnBehalf = append(v.SendOnBehalf, addr)
		}
	}
	slices.Sort(v.SendAs)
	v.SendAs = slices.Compact(v.SendAs)
	return v
}

// storeErr maps storage errors to the errors of this package.
func storeErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, storage.ErrNoFolder), errors.Is(err, storage.ErrNoMessage):
		return ErrNotFound
	case errors.Is(err, storage.ErrFolderExists):
		return ErrExists
	case errors.Is(err, storage.ErrInvalidName):
		return invalid("this folder name is not allowed")
	case errors.Is(err, storage.ErrInbox):
		return invalid("INBOX cannot be deleted")
	case errors.Is(err, storage.ErrInvalidFlag):
		return invalid("a keyword is not valid: use letters, digits and $_-. only")
	case errors.Is(err, storage.ErrOverQuota):
		return ErrOverQuota
	case errors.Is(err, storage.ErrTooLarge):
		return ErrTooLarge
	}
	return err
}

// checkDisk refuses to store anything new below the free space SMTP and
// IMAP keep.
func (c *Client) checkDisk() error {
	free, err := c.opts.FreeBytes()
	if err != nil {
		return err
	}
	if free < c.opts.MinFreeBytes {
		return ErrDiskFull
	}
	return nil
}

// sharedRoot and reserved: own folders cannot be named like the folders
// IMAP shows for other mailboxes ("Shared/<address>/…").
const sharedRoot = "Shared"

func reserved(name string) bool {
	first, after, has := strings.Cut(name, "/")
	if !has || !strings.EqualFold(first, sharedRoot) {
		return false
	}
	addr, _, _ := strings.Cut(after, "/")
	return strings.Contains(addr, "@")
}
