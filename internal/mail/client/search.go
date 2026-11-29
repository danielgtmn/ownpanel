package client

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/msgtext"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Query is a search in one folder or all folders of a mailbox. Empty
// fields do not restrict; text fields match without case.
type Query struct {
	Mailbox string // "" for the own
	Folder  string // "" for all folders
	From    string
	To      string // To or Cc
	Subject string
	Text    string // anywhere: header fields and text parts
	// Since and Before compare the day the message arrived: Since from that
	// day on, Before up to the day before.
	Since, Before time.Time
	Unread        bool
	Flagged       bool
	HasAttachment bool
	// Cursor continues an earlier search with the same query.
	Cursor string
	// Limit is the page size, at most PageSize (0: PageSize).
	Limit int
}

// Page is one page of a search.
type Page struct {
	Messages []Summary
	// Cursor continues the search; "" when it is complete.
	Cursor string
	// Stopped: the search ended this page early because it read as much as
	// one call may (SearchBytes, SearchTime); Cursor goes on from there.
	Stopped bool
}

// entry is a message in the scan order of a search.
type entry struct {
	folder storage.Folder
	msg    storage.Message
}

// cursor is the position of the last message a search looked at.
type cursor struct {
	Date   int64  `json:"d"`
	Folder string `json:"f"`
	UID    uint32 `json:"u"`
}

// after tells whether e comes after position cur in the scan order:
// newest first, then folder name, then highest UID first.
func (cur cursor) after(e entry) bool {
	d := e.msg.InternalDate.Unix()
	if d != cur.Date {
		return d < cur.Date
	}
	if e.folder.Name != cur.Folder {
		return e.folder.Name > cur.Folder
	}
	return e.msg.UID < cur.UID
}

func encodeCursor(e entry) string {
	b, _ := json.Marshal(cursor{Date: e.msg.InternalDate.Unix(), Folder: e.folder.Name, UID: e.msg.UID})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) (*cursor, error) {
	if s == "" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	var c cursor
	if err != nil || len(b) > 2048 || json.Unmarshal(b, &c) != nil {
		return nil, invalid("the cursor is not valid; start the search again without it")
	}
	return &c, nil
}

// entries lists the messages of the folders of t (all, or one), newest
// first.
func (c *Client) entries(ctx context.Context, t target, folder string) ([]entry, error) {
	var folders []storage.Folder
	if folder == "" {
		list, err := c.b.Store().ListFolders(ctx, t.sid())
		if err != nil {
			return nil, storeErr(err)
		}
		folders = list
	} else {
		f, err := c.folder(ctx, t.sid(), folder)
		if err != nil {
			return nil, storeErr(err)
		}
		folders = []storage.Folder{f}
	}
	var out []entry
	for _, f := range folders {
		sf, msgs, err := c.b.Store().SelectAs(ctx, t.sid(), f.Name, t.reader)
		if err != nil {
			if folder == "" && storeErr(err) == ErrNotFound {
				continue
			}
			return nil, storeErr(err)
		}
		for _, m := range msgs {
			out = append(out, entry{folder: sf, msg: m})
		}
	}
	slices.SortFunc(out, func(a, b entry) int {
		if c := b.msg.InternalDate.Compare(a.msg.InternalDate); c != 0 {
			return c
		}
		if c := strings.Compare(a.folder.Name, b.folder.Name); c != 0 {
			return c
		}
		return cmp.Compare(b.msg.UID, a.msg.UID)
	})
	return out, nil
}

// budget bounds the work of one call.
type budget struct {
	bytes    int64
	deadline time.Time
}

func (c *Client) newBudget() *budget {
	b, t := c.opts.SearchBytes, c.opts.SearchTime
	if b <= 0 {
		b = SearchBytes
	}
	if t <= 0 {
		t = SearchTime
	}
	return &budget{bytes: b, deadline: time.Now().Add(t)}
}

func (b *budget) spent() bool { return b.bytes <= 0 || !time.Now().Before(b.deadline) }

// Search finds messages, newest first, PageSize at most per page.
func (c *Client) Search(ctx context.Context, q Query) (Page, error) {
	// The budget includes listing and sorting the mailbox's messages.
	b := c.newBudget()
	t, _, err := c.resolve(q.Mailbox)
	if err != nil {
		return Page{}, err
	}
	cur, err := decodeCursor(q.Cursor)
	if err != nil {
		return Page{}, err
	}
	limit := q.Limit
	if limit <= 0 || limit > PageSize {
		limit = PageSize
	}
	all, err := c.entries(ctx, t, q.Folder)
	if err != nil {
		return Page{}, err
	}
	since, before := day(q.Since), day(q.Before)
	pattern := strings.ToLower(q.Text)
	needBody := pattern != "" || q.HasAttachment
	page := Page{Messages: []Summary{}}
	var last *entry // the last message looked at
	for i := range all {
		e := all[i]
		if cur != nil && !cur.after(e) {
			continue
		}
		if len(page.Messages) == limit {
			page.Cursor = encodeCursor(*last)
			return page, nil
		}
		// At least one message per call, so the cursor always moves on even
		// when listing used up the time.
		if b.spent() && last != nil {
			page.Cursor, page.Stopped = encodeCursor(*last), true
			return page, nil
		}
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		last = &all[i]
		m := e.msg
		d := day(m.InternalDate)
		if (!since.IsZero() && d.Before(since)) || (!before.IsZero() && !d.Before(before)) ||
			(q.Unread && m.HasFlag(storage.FlagSeen)) || (q.Flagged && !m.HasFlag(storage.FlagFlagged)) {
			continue
		}
		read := int64(summaryBytes)
		if needBody {
			read = maxScanBytes
		}
		p, n, err := c.read(m, read, parseOptions{textLimit: snippetBytes, pattern: pattern})
		b.bytes -= n
		if err == ErrNotFound {
			continue // expunged meanwhile
		} else if err != nil {
			return Page{}, err
		}
		if !p.headerOK && (q.From != "" || q.To != "" || q.Subject != "") {
			continue
		}
		if q.From != "" && !msgtext.MatchHeaderFields(p.header.FieldsByKey("From"), q.From) ||
			q.To != "" && !msgtext.MatchHeaderFields(p.header.FieldsByKey("To"), q.To) && !msgtext.MatchHeaderFields(p.header.FieldsByKey("Cc"), q.To) ||
			q.Subject != "" && !msgtext.MatchHeaderFields(p.header.FieldsByKey("Subject"), q.Subject) ||
			pattern != "" && !p.matched {
			continue
		}
		s := summaryOf(ID{Mailbox: t.box.Address, Folder: e.folder.Name, UIDValidity: e.folder.UIDValidity, UID: m.UID}, m, p)
		if q.HasAttachment && !s.HasAttachments {
			continue
		}
		page.Messages = append(page.Messages, s)
	}
	return page, nil
}

const (
	// summaryBytes is how much of a message a summary reads (header and the
	// start of the text).
	summaryBytes = 256 << 10
	// snippetBytes is the text kept for a snippet.
	snippetBytes = 4 << 10
)

func day(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// Thread lists the messages of the conversation of a message in its
// mailbox (by Message-ID, In-Reply-To and References), oldest first, at
// most MaxThread. It reads only headers, within one call's budget; Stopped
// tells that it could not look at every message.
// maxThreadIDs bounds the message ids a conversation lookup collects.
const maxThreadIDs = 1000

// threadIDs are the ids one message names: its own and those it refers to.
type threadIDs struct {
	own  []string
	refs []string
}

// readThreadIDs reads only the header of a message (no body is parsed) and
// keeps its Message-ID, In-Reply-To and References (each capped).
func (c *Client) readThreadIDs(m storage.Message) (threadIDs, int64, error) {
	p, n, err := c.read(m, msgtext.MaxHeaderBytes, parseOptions{skipBody: true})
	if err != nil || !p.headerOK {
		return threadIDs{}, n, err
	}
	return threadIDs{own: messageIDs(p.header, "Message-Id"),
		refs: append(messageIDs(p.header, "In-Reply-To"), messageIDs(p.header, "References")...)}, n, nil
}

// Thread lists the messages of the conversation of a message in its
// mailbox (by Message-ID, In-Reply-To and References), oldest first, at
// most MaxThread. It reads only headers, within one call's budget (which
// includes listing the mailbox); Stopped tells that it could not look at
// every message. Only the messages found are read for their summary.
func (c *Client) Thread(ctx context.Context, id string) ([]Summary, bool, error) {
	b := c.newBudget()
	l, err := c.locate(ctx, id)
	if err != nil {
		return nil, false, err
	}
	self, n, err := c.readThreadIDs(l.msg)
	b.bytes -= n
	if err != nil {
		return nil, false, err
	}
	ids := map[string]bool{}
	add := func(t threadIDs) bool {
		grew := false
		for _, x := range append(slices.Clone(t.own), t.refs...) {
			if !ids[x] && len(ids) < maxThreadIDs {
				ids[x], grew = true, true
			}
		}
		return grew
	}
	add(self)
	selfKey := l.folder.Name + "\x00" + strconv.FormatUint(uint64(l.id.UID), 10)
	found := map[string]entry{selfKey: {folder: l.folder, msg: l.msg}}
	stopped := false
	if len(ids) > 0 {
		all, err := c.entries(ctx, l.t, "")
		if err != nil {
			return nil, false, err
		}
		headers := map[string]threadIDs{}
		// Two rounds: a reply found late can name messages passed before.
		for round := 0; round < 2 && !stopped; round++ {
			grew := false
			for _, e := range all {
				key := e.folder.Name + "\x00" + strconv.FormatUint(uint64(e.msg.UID), 10)
				if _, ok := found[key]; ok {
					continue
				}
				h, ok := headers[key]
				if !ok {
					if b.spent() || ctx.Err() != nil {
						stopped = true
						break
					}
					var n int64
					h, n, err = c.readThreadIDs(e.msg)
					b.bytes -= n
					if err != nil {
						continue
					}
					headers[key] = h
				}
				if slices.ContainsFunc(h.own, func(x string) bool { return ids[x] }) ||
					slices.ContainsFunc(h.refs, func(x string) bool { return ids[x] }) {
					found[key] = e
					grew = add(h) || grew
				}
			}
			if !grew {
				break
			}
		}
	}
	hits := make([]entry, 0, len(found))
	for _, e := range found {
		hits = append(hits, e)
	}
	// Newest first, so the cut keeps the latest messages.
	slices.SortFunc(hits, func(a, b entry) int { return b.msg.InternalDate.Compare(a.msg.InternalDate) })
	if len(hits) > MaxThread {
		hits = hits[:MaxThread]
	}
	out := make([]Summary, 0, len(hits))
	for _, e := range hits {
		p, _, err := c.read(e.msg, summaryBytes, parseOptions{textLimit: snippetBytes})
		if err == ErrNotFound {
			continue
		} else if err != nil {
			return nil, false, err
		}
		out = append(out, summaryOf(ID{Mailbox: l.t.box.Address, Folder: e.folder.Name, UIDValidity: e.folder.UIDValidity, UID: e.msg.UID}, e.msg, p))
	}
	slices.SortFunc(out, func(a, b Summary) int { return a.Date.Compare(b.Date) })
	return out, stopped, nil
}
