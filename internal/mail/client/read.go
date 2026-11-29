package client

import (
	"context"
	"io"
	"slices"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Summary is a message as a list shows it.
type Summary struct {
	ID       string
	Mailbox  string
	Folder   string
	From     []Address
	To       []Address
	Cc       []Address
	Subject  string
	Date     time.Time // the Date header, else when the message arrived
	Received time.Time // when the message arrived (internal date)
	Snippet  string
	Unread   bool
	Flagged  bool
	Answered bool
	Draft    bool
	Keywords []string
	Size     int64
	// HasAttachments is known only when the message was read far enough.
	HasAttachments bool
}

// Message is one message with its text.
type Message struct {
	Summary
	ReplyTo    []Address
	Bcc        []Address
	MessageID  string
	InReplyTo  []string
	References []string
	// Text is the plain text, or the HTML turned into text (FromHTML), at
	// most MaxTextBytes (TextCut when there was more).
	Text        string
	TextCut     bool
	FromHTML    bool
	Attachments []Attachment
}

// located is a message found by its id, with what is needed to act on it.
type located struct {
	id     ID
	t      target
	folder storage.Folder
	msg    storage.Message
}

// locate finds the message an id names, for reading.
func (c *Client) locate(ctx context.Context, s string) (located, error) {
	id, err := ParseID(s)
	if err != nil {
		return located{}, err
	}
	t, _, err := c.resolve(id.Mailbox)
	if err != nil {
		return located{}, err
	}
	f, err := c.folder(ctx, t.sid(), id.Folder)
	if err != nil {
		return located{}, storeErr(err)
	}
	if f.UIDValidity != id.UIDValidity {
		return located{}, ErrNotFound
	}
	msgs, err := c.b.Store().MessagesAs(ctx, t.sid(), f.Name, []uint32{id.UID}, t.reader)
	if err != nil {
		return located{}, storeErr(err)
	}
	if len(msgs) != 1 {
		return located{}, ErrNotFound
	}
	id.Mailbox = t.box.Address
	return located{id: id, t: t, folder: f, msg: msgs[0]}, nil
}

// read parses a stored message, reading at most limit bytes of it, and
// returns how many bytes were read.
func (c *Client) read(m storage.Message, limit int64, o parseOptions) (*parsed, int64, error) {
	f, err := c.b.Store().Open(m)
	if err != nil {
		return nil, 0, storeErr(err)
	}
	defer f.Close()
	cr := &countReader{r: io.LimitReader(f, limit)}
	return parse(cr, o), cr.n, nil
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func summaryOf(id ID, m storage.Message, p *parsed) Summary {
	s := Summary{ID: id.String(), Mailbox: id.Mailbox, Folder: id.Folder, Date: m.InternalDate, Received: m.InternalDate,
		Unread: !m.HasFlag(storage.FlagSeen), Flagged: m.HasFlag(storage.FlagFlagged),
		Answered: m.HasFlag(storage.FlagAnswered), Draft: m.HasFlag(storage.FlagDraft), Keywords: []string{}, Size: m.Size,
		From: []Address{}, To: []Address{}, Cc: []Address{}}
	for _, f := range m.Flags {
		if len(f) > 0 && f[0] != '\\' {
			s.Keywords = append(s.Keywords, f)
		}
	}
	if p != nil && p.headerOK {
		s.From, s.To, s.Cc = addresses(p.header, "From"), addresses(p.header, "To"), addresses(p.header, "Cc")
		s.Subject = headerText(p.header, "Subject")
		s.Date = headerDate(p.header, m.InternalDate)
		s.Snippet = snippet(p.text)
		s.HasAttachments = slices.ContainsFunc(p.atts, func(a Attachment) bool { return !a.Inline })
	}
	return s
}

// Message reads one message. With markRead it is marked as read for the
// caller afterwards (allowed with read alone in a shared mailbox, else it
// needs write; without the right it is simply not marked).
func (c *Client) Message(ctx context.Context, id string, markRead bool) (Message, error) {
	l, err := c.locate(ctx, id)
	if err != nil {
		return Message{}, err
	}
	p, _, err := c.read(l.msg, maxScanBytes, parseOptions{textLimit: MaxTextBytes})
	if err != nil {
		return Message{}, err
	}
	out := Message{Summary: summaryOf(l.id, l.msg, p), ReplyTo: []Address{}, Bcc: []Address{}, Attachments: p.atts,
		Text: p.text, TextCut: p.textCut, FromHTML: p.fromHTML, InReplyTo: []string{}, References: []string{}}
	if out.Attachments == nil {
		out.Attachments = []Attachment{}
	}
	if p.headerOK {
		out.ReplyTo, out.Bcc = addresses(p.header, "Reply-To"), addresses(p.header, "Bcc")
		if ids := messageIDs(p.header, "Message-Id"); len(ids) > 0 {
			out.MessageID = ids[0]
		}
		out.InReplyTo = orEmpty(messageIDs(p.header, "In-Reply-To"))
		out.References = orEmpty(messageIDs(p.header, "References"))
	}
	if markRead && out.Unread && (l.t.rights.Has(writeRight) || l.t.reader != "") {
		if _, err := c.b.Store().SetFlagsAs(ctx, l.t.sid(), l.folder.Name, []uint32{l.id.UID}, storage.FlagsAdd,
			[]string{storage.FlagSeen}, l.t.reader); err != nil {
			return Message{}, storeErr(err)
		}
		out.Unread = false
	}
	return out, nil
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// AttachmentData is one attachment's content.
type AttachmentData struct {
	Attachment
	Data []byte
}

// Attachment returns attachment index (Attachment.Index) of a message, at
// most MaxAttachmentBytes (larger ones are refused).
func (c *Client) Attachment(ctx context.Context, id string, index int) (AttachmentData, error) {
	l, err := c.locate(ctx, id)
	if err != nil {
		return AttachmentData{}, err
	}
	if index < 1 {
		return AttachmentData{}, invalid("attachments are numbered from 1, as get_message lists them")
	}
	p, _, err := c.read(l.msg, maxScanBytes, parseOptions{want: index})
	if err != nil {
		return AttachmentData{}, err
	}
	if !p.captureOK || index > len(p.atts) {
		return AttachmentData{}, ErrNotFound
	}
	if p.tooLarge {
		return AttachmentData{}, invalid("the attachment is larger than %d MB and cannot be returned here", MaxAttachmentBytes>>20)
	}
	return AttachmentData{Attachment: p.atts[index-1], Data: p.capture}, nil
}
