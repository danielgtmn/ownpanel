package client

import (
	"bytes"
	"context"
	"io"
	"mime"
	netmail "net/mail"
	"strings"
	"time"
	"unicode"

	"github.com/emersion/go-message/mail"

	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Composing messages. The server builds every message itself (Date,
// Message-ID, MIME, encoded header fields); callers never hand in raw
// header fields. Drafts and sending (send.go) use it.

// Limits of a composed message.
const (
	maxSubjectRunes = 998
	maxTextBytes    = 4 << 20
)

// Draft is a message being written.
type Draft struct {
	// From is the sender address; "" means the mailbox's own address when
	// the caller may send as it, else the caller's own.
	From    string
	To      []string
	Cc      []string
	Bcc     []string
	Subject string
	Text    string
	// HTML is an optional HTML version of Text.
	HTML string
	// InReplyTo and References are message ids (without angle brackets or
	// with), for replies.
	InReplyTo  string
	References []string
}

// Build makes the message for d, sent from from (a checked address) at
// now. hostname names the server in the Message-ID. Bcc is kept in the
// header (a draft).
func Build(d Draft, from string, now time.Time, hostname string, maxRecipients int) ([]byte, error) {
	return build(d, composed{from: from, keepBcc: true}, now, hostname, maxRecipients)
}

// OutAttachment is a file attached to a message being sent.
type OutAttachment struct {
	Filename    string
	ContentType string
	Data        []byte
	// Verbatim: a whole message from the store attached as it is
	// (message/rfc822, 8bit), only for forwarding. Attachments callers hand
	// in that claim to be messages go as files (base64) instead.
	Verbatim bool
}

// composed is what the server decides about a message beyond the Draft.
type composed struct {
	from string
	// sender, when set, is the Sender header (sending on behalf).
	sender string
	// keepBcc keeps the Bcc header (drafts); sent messages leave it out.
	keepBcc     bool
	attachments []OutAttachment
}

func build(d Draft, o composed, now time.Time, hostname string, maxRecipients int) ([]byte, error) {
	from := o.from
	var h mail.Header
	h.SetDate(now)
	if err := h.GenerateMessageIDWithHostname(hostname); err != nil {
		return nil, err
	}
	fromAddr, err := parseList([]string{from}, 1)
	if err != nil || len(fromAddr) != 1 {
		return nil, invalid("the sender address is not valid")
	}
	h.SetAddressList("From", fromAddr)
	if o.sender != "" {
		h.SetAddressList("Sender", []*mail.Address{{Address: o.sender}})
	}
	n := 0
	for _, f := range []struct {
		key  string
		list []string
	}{{"To", d.To}, {"Cc", d.Cc}, {"Bcc", d.Bcc}} {
		l, err := parseList(f.list, maxRecipients)
		if err != nil {
			return nil, err
		}
		n += len(l)
		if len(l) > 0 && (f.key != "Bcc" || o.keepBcc) {
			h.SetAddressList(f.key, l)
		}
	}
	if maxRecipients > 0 && n > maxRecipients {
		return nil, invalid("at most %d recipients", maxRecipients)
	}
	subject := oneLine(d.Subject)
	if len([]rune(subject)) > maxSubjectRunes {
		return nil, invalid("the subject is too long")
	}
	h.SetSubject(subject)
	if d.InReplyTo != "" {
		h.SetMsgIDList("In-Reply-To", []string{strings.Trim(oneLine(d.InReplyTo), "<> ")})
	}
	if len(d.References) > 0 {
		refs := make([]string, 0, len(d.References))
		for _, r := range d.References {
			if r = strings.Trim(oneLine(r), "<> "); r != "" {
				refs = append(refs, r)
			}
		}
		if len(refs) > 100 {
			refs = refs[len(refs)-100:]
		}
		h.SetMsgIDList("References", refs)
	}
	if len(d.Text) > maxTextBytes || len(d.HTML) > maxTextBytes {
		return nil, invalid("the text is too long")
	}
	var buf bytes.Buffer
	if len(o.attachments) > 0 {
		return withAttachments(&buf, h, d, o.attachments)
	}
	if d.HTML == "" {
		h.SetContentType("text/plain", map[string]string{"charset": "utf-8"})
		w, err := mail.CreateSingleInlineWriter(&buf, h)
		if err != nil {
			return nil, err
		}
		io.WriteString(w, toUTF8(d.Text))
		if err := w.Close(); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	mw, err := mail.CreateWriter(&buf, h)
	if err != nil {
		return nil, err
	}
	tw, err := mw.CreateInline()
	if err != nil {
		return nil, err
	}
	for _, part := range []struct{ ct, body string }{{"text/plain", d.Text}, {"text/html", d.HTML}} {
		var ph mail.InlineHeader
		ph.SetContentType(part.ct, map[string]string{"charset": "utf-8"})
		pw, err := tw.CreatePart(ph)
		if err != nil {
			return nil, err
		}
		io.WriteString(pw, toUTF8(part.body))
		pw.Close()
	}
	tw.Close()
	if err := mw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// parseList reads addresses ("Name <a@b>" or "a@b").
func parseList(list []string, max int) ([]*mail.Address, error) {
	if max > 0 && len(list) > max {
		return nil, invalid("at most %d recipients", max)
	}
	out := make([]*mail.Address, 0, len(list))
	for _, s := range list {
		a, err := netmail.ParseAddress(oneLine(s))
		if err != nil || !strings.Contains(a.Address, "@") {
			return nil, invalid("%q is not a valid address", cut(s, 100))
		}
		out = append(out, &mail.Address{Name: a.Name, Address: a.Address})
	}
	return out, nil
}

// oneLine removes control characters (line breaks above all) and trims.
func oneLine(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, toUTF8(s)))
}

// sender decides the From address of a draft in mailbox t.
func (c *Client) sender(dir *directory.Directory, t target, from string) (string, error) {
	me, ok := dir.MailboxByStorageID(c.own())
	if !ok {
		return "", ErrNotFound
	}
	if from == "" {
		if mode, _ := dir.SendMode(me, t.box.Address); mode != directory.SendDenied {
			return t.box.Address, nil
		}
		return me.Address, nil
	}
	a, err := netmail.ParseAddress(oneLine(from))
	if err != nil {
		return "", invalid("the sender address is not valid")
	}
	addr := directory.Normalize(a.Address)
	mode, owner := dir.SendMode(me, addr)
	if mode == directory.SendDenied {
		return "", invalid("you may not send as %s", addr)
	}
	// The address of another mailbox this client may not reach (one kept
	// from AI programs) is as unknown here as the mailbox itself.
	if owner != nil && owner.StorageID != me.StorageID && c.opts.Reachable != nil && !c.opts.Reachable(owner) {
		return "", ErrNotFound
	}
	return addr, nil
}

// SaveDraft stores a draft in the Drafts folder of a mailbox ("" for the
// own) and returns its id. With replace (the id of an earlier draft in the
// same Drafts folder) that one is removed once the new one is stored; if
// only that removal fails, the new id comes with a *DraftKept error.
// Needs write.
func (c *Client) SaveDraft(ctx context.Context, mailbox string, d Draft, replace string) (string, error) {
	t, dir, err := c.resolve(mailbox)
	if err != nil {
		return "", err
	}
	if err := t.need(writeRight); err != nil {
		return "", err
	}
	drafts, err := c.folderByRole(ctx, t.sid(), RoleDrafts)
	if err == ErrNotFound {
		return "", invalid("the mailbox has no Drafts folder")
	} else if err != nil {
		return "", err
	}
	var old *located
	if replace != "" {
		l, err := c.locate(ctx, replace)
		if err != nil {
			return "", err
		}
		if l.t.sid() != t.sid() || l.folder.Name != drafts.Name {
			return "", invalid("draft_id must be a draft in the Drafts folder of the same mailbox")
		}
		old = &l
	}
	from, err := c.sender(dir, t, d.From)
	if err != nil {
		return "", err
	}
	msg, err := Build(d, from, c.opts.Now(), dir.Hostname(), dir.Limits().MaxRecipients)
	if err != nil {
		return "", err
	}
	if err := c.checkDisk(); err != nil {
		return "", err
	}
	res, err := c.b.Store().Append(ctx, t.sid(), drafts.Name, bytes.NewReader(msg), storage.AppendOptions{
		Flags: []string{storage.FlagDraft, storage.FlagSeen}, MaxSize: dir.Limits().MaxMessageBytes, Reader: t.reader,
	})
	if err != nil {
		return "", storeErr(err)
	}
	id := ID{Mailbox: t.box.Address, Folder: drafts.Name, UIDValidity: res.UIDValidity, UID: res.UID}.String()
	if old != nil {
		g := &group{t: old.t, folder: old.folder, uids: []uint32{old.id.UID}}
		if _, err := c.expungeFn(ctx, g); err != nil {
			// The new draft is stored: say so rather than fail, or the
			// caller would save it again.
			return id, &DraftKept{Old: replace, Err: err}
		}
	}
	return id, nil
}

// DraftKept: SaveDraft stored the new draft (its id is returned with this
// error) but could not remove the one it replaces.
type DraftKept struct {
	Old string
	Err error
}

func (e *DraftKept) Error() string {
	return "the draft was saved, but the earlier draft could not be removed; delete it with delete_draft"
}

func (e *DraftKept) Unwrap() error { return e.Err }

// DeleteDraft deletes a draft (a message in a Drafts folder) for good.
// Needs write.
func (c *Client) DeleteDraft(ctx context.Context, id string) error {
	l, err := c.locate(ctx, id)
	if err != nil {
		return err
	}
	if roleOf(l.folder) != RoleDrafts {
		return invalid("this message is not in a Drafts folder; use delete_messages")
	}
	if err := l.t.need(writeRight); err != nil {
		return err
	}
	removed, err := c.expunge(ctx, &group{t: l.t, folder: l.folder, uids: []uint32{l.id.UID}})
	if err != nil {
		return err
	}
	if len(removed) == 0 {
		return ErrNotFound
	}
	return nil
}

// withAttachments writes a multipart/mixed message: the text (and HTML)
// first, then the attachments. A forwarded message (Verbatim) is kept as
// it is (message/rfc822, 8bit, as RFC 2046 wants); everything else is
// base64, and a message/rfc822 handed in by a caller goes as a file
// (RFC 2046 forbids base64 for message/rfc822, and its bytes are not
// checked).
func withAttachments(buf *bytes.Buffer, h mail.Header, d Draft, atts []OutAttachment) ([]byte, error) {
	mw, err := mail.CreateWriter(buf, h)
	if err != nil {
		return nil, err
	}
	if d.HTML == "" {
		var ph mail.InlineHeader
		ph.SetContentType("text/plain", map[string]string{"charset": "utf-8"})
		pw, err := mw.CreateSingleInline(ph)
		if err != nil {
			return nil, err
		}
		io.WriteString(pw, toUTF8(d.Text))
		pw.Close()
	} else {
		tw, err := mw.CreateInline()
		if err != nil {
			return nil, err
		}
		for _, part := range []struct{ ct, body string }{{"text/plain", d.Text}, {"text/html", d.HTML}} {
			var ph mail.InlineHeader
			ph.SetContentType(part.ct, map[string]string{"charset": "utf-8"})
			pw, err := tw.CreatePart(ph)
			if err != nil {
				return nil, err
			}
			io.WriteString(pw, toUTF8(part.body))
			pw.Close()
		}
		tw.Close()
	}
	for _, a := range atts {
		var ah mail.AttachmentHeader
		ct := attachmentType(a.ContentType)
		if ct == "message/rfc822" && !a.Verbatim {
			ct = "application/octet-stream"
		}
		ah.SetContentType(ct, nil)
		if name := cleanName(a.Filename); name != "" {
			ah.SetFilename(name)
		}
		if ct == "message/rfc822" {
			ah.Set("Content-Transfer-Encoding", "8bit")
		}
		aw, err := mw.CreateAttachment(ah)
		if err != nil {
			return nil, err
		}
		if _, err := aw.Write(a.Data); err != nil {
			return nil, err
		}
		if err := aw.Close(); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// attachmentType is a valid media type without parameters, or
// application/octet-stream.
func attachmentType(s string) string {
	mt, _, err := mime.ParseMediaType(oneLine(s))
	if err != nil || !strings.Contains(mt, "/") || strings.HasPrefix(mt, "multipart/") {
		return "application/octet-stream"
	}
	return mt
}
