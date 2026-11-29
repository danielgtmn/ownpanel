package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	netmail "net/mail"
	"slices"
	"strings"

	"github.com/emersion/go-smtp"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
	"github.com/danielgtmn/ownpanel/internal/mail/submission"
)

// Sending (G7b). Messages go through the same pipeline as mail programs on
// the submission port (package submission): send-as and on behalf,
// sending limits and blocks, distribution groups, DKIM, local delivery
// with filters, the queue, the copy a shared mailbox keeps. The server
// builds the message; callers never hand in header fields.

// Limits of a message sent here.
const (
	// MaxSendAttachmentBytes bounds the decoded attachments of one message,
	// on top of Limits.MaxMessageBytes.
	MaxSendAttachmentBytes = 20 << 20
	// maxForwardBytes bounds a message attached when forwarding.
	maxForwardBytes = MaxSendAttachmentBytes
)

// SendBackend is what sending needs of the mail service (*server.Server).
type SendBackend interface {
	Sender() *submission.Pipeline
}

// SendRequest is a message to send.
type SendRequest struct {
	// Mailbox is the mailbox the message is sent from ("" for the own):
	// its address is the default From (when the caller may send as it).
	Mailbox string
	Draft
	Attachments []OutAttachment
	// DraftID names a draft this message is sent from; it is removed once
	// the message is sent.
	DraftID string
	// Answered and Forwarded name a message that is marked answered or
	// forwarded ($Forwarded) once sent, where the caller may change it.
	Answered, Forwarded string
	// NoChanges: send only; leave the draft and the flags of the original
	// as they are (a program not allowed to organise mail). The result's
	// warning says so.
	NoChanges bool
	// Allow, when set, decides on the recipients before anything is sent:
	// outside are those outside the signed-in mailbox's organisation (see
	// Outside). done is called once with whether the message went out.
	Allow func(ctx context.Context, outside []string) (done func(sent bool), err error)
	// Via is how the message came in (its Received header).
	Via submission.Via
}

// Sent is a message that went out.
type Sent struct {
	MessageID string
	// SentID is the id of the copy in the sender's Sent folder ("" when
	// there is none; Warning says why).
	SentID  string
	Warning string
}

// SendError is a refusal of the sending pipeline; its text is for people.
type SendError struct {
	Msg string
	// Temporary: trying again later may work (a limit, a full disk).
	Temporary bool
}

func (e *SendError) Error() string { return e.Msg }

// Send builds and sends a message for the signed-in mailbox.
func (c *Client) Send(ctx context.Context, req SendRequest) (Sent, error) {
	sb, ok := c.b.(SendBackend)
	if !ok || sb.Sender() == nil {
		return Sent{}, errors.New("client: sending is not set up")
	}
	t, dir, err := c.resolve(req.Mailbox)
	if err != nil {
		return Sent{}, err
	}
	me, ok := dir.MailboxByStorageID(c.own())
	if !ok {
		return Sent{}, ErrNotFound
	}
	var draft *located
	if req.DraftID != "" {
		l, err := c.locate(ctx, req.DraftID)
		if err != nil {
			return Sent{}, err
		}
		if roleOf(l.folder) != RoleDrafts {
			return Sent{}, invalid("draft_id must name a message in a Drafts folder")
		}
		if !req.NoChanges {
			if err := l.t.need(writeRight); err != nil {
				return Sent{}, err
			}
		}
		draft = &l
	}
	from, err := c.sender(dir, t, req.From)
	if err != nil {
		return Sent{}, err
	}
	sender := ""
	if mode, _ := dir.SendMode(me, from); mode == directory.SendOnBehalfGrant {
		sender = me.Address
	}
	recipients, err := envelope(req.Draft, dir.Limits().MaxRecipients)
	if err != nil {
		return Sent{}, err
	}
	if len(recipients) == 0 {
		return Sent{}, invalid("name at least one recipient in to, cc or bcc")
	}
	total := 0
	for _, a := range req.Attachments {
		total += len(a.Data)
	}
	if max := min(int64(MaxSendAttachmentBytes), dir.Limits().MaxMessageBytes); int64(total) > max {
		return Sent{}, invalid("the attachments are larger than %d MB together", max>>20)
	}
	msg, err := build(req.Draft, composed{from: from, sender: sender, attachments: req.Attachments}, c.opts.Now(), dir.Hostname(), dir.Limits().MaxRecipients)
	if err != nil {
		return Sent{}, err
	}
	if err := c.checkDisk(); err != nil {
		return Sent{}, err
	}
	done := func(bool) {}
	if req.Allow != nil {
		d, err := req.Allow(ctx, c.Outside(dir, recipients))
		if err != nil {
			return Sent{}, err
		}
		done = d
	}
	err = sb.Sender().Send(ctx, *me, submission.Envelope{From: from, To: recipients}, bytes.NewReader(msg), req.Via)
	done(err == nil)
	if err != nil {
		var se *smtp.SMTPError
		if errors.As(err, &se) {
			return Sent{}, &SendError{Msg: se.Message, Temporary: se.Code/100 == 4}
		}
		return Sent{}, err
	}
	out := Sent{}
	if h, err := netmail.ReadMessage(bytes.NewReader(msg)); err == nil {
		out.MessageID = strings.Trim(h.Header.Get("Message-Id"), "<>")
	}
	// The message has gone out: what follows only tidies up, and failures
	// are reported as a warning, never as an error (or the caller would
	// send again).
	var warnings []string
	if id, err := c.keepSent(ctx, me, msg); err != nil {
		warnings = append(warnings, err.Error())
	} else {
		out.SentID = id
	}
	switch {
	case req.NoChanges && draft != nil:
		warnings = append(warnings, "the draft was kept: this program may not organise mail")
	case req.NoChanges && (req.Answered != "" || req.Forwarded != ""):
		warnings = append(warnings, "the original was not marked as answered or forwarded: this program may not organise mail")
	case req.NoChanges:
	default:
		if draft != nil {
			if _, err := c.expungeFn(ctx, &group{t: draft.t, folder: draft.folder, uids: []uint32{draft.id.UID}}); err != nil {
				warnings = append(warnings, "the draft could not be removed; delete it with delete_draft")
			}
		}
		yes := true
		if req.Answered != "" {
			c.SetFlags(ctx, []string{req.Answered}, FlagChange{Answered: &yes})
		}
		if req.Forwarded != "" {
			c.SetFlags(ctx, []string{req.Forwarded}, FlagChange{AddKeywords: []string{"$Forwarded"}})
		}
	}
	out.Warning = strings.Join(warnings, "; ")
	return out, nil
}

// keepSent stores the sent message, read, in the own mailbox's Sent
// folder (mail programs on SMTP save it themselves; here the server
// does). Sending as a shared mailbox that keeps copies stores one there
// too, in the pipeline.
func (c *Client) keepSent(ctx context.Context, me *config.Mailbox, msg []byte) (string, error) {
	sent, err := c.folderByRole(ctx, me.StorageID, RoleSent)
	if err != nil {
		return "", errors.New("the message was sent, but there is no Sent folder for a copy")
	}
	res, err := c.b.Store().Append(ctx, me.StorageID, sent.Name, bytes.NewReader(msg), storage.AppendOptions{
		Flags: []string{storage.FlagSeen}, Dedupe: true,
	})
	if err != nil {
		return "", errors.New("the message was sent, but its copy could not be stored in the Sent folder")
	}
	return ID{Mailbox: me.Address, Folder: sent.Name, UIDValidity: res.UIDValidity, UID: res.UID}.String(), nil
}

// envelope is the recipients of d (To, Cc, Bcc), normalized and without
// repeats.
func envelope(d Draft, max int) ([]string, error) {
	var out []string
	for _, list := range [][]string{d.To, d.Cc, d.Bcc} {
		l, err := parseList(list, max)
		if err != nil {
			return nil, err
		}
		for _, a := range l {
			addr := directory.Normalize(a.Address)
			if !slices.Contains(out, addr) {
				out = append(out, addr)
			}
		}
	}
	if max > 0 && len(out) > max {
		return nil, invalid("at most %d recipients", max)
	}
	return out, nil
}

// Outside returns the recipients outside the signed-in mailbox's
// organisation: addresses of domains not on this server, of domains of
// another organisation, and local addresses that forward outside (an alias
// or group with outside targets). Mail to them leaves the organisation.
func (c *Client) Outside(dir *directory.Directory, recipients []string) []string {
	org, _ := dir.OrganisationOf(c.own())
	var out []string
	for _, r := range recipients {
		addr := directory.Normalize(r)
		_, dom, ok := config.SplitAddress(addr)
		if !ok {
			out = append(out, addr)
			continue
		}
		o, local := dir.Organisation(dom)
		if !local || org == "" || o != org {
			out = append(out, addr)
			continue
		}
		// An alias may lead to a mailbox of another organisation too. Filters
		// of a mailbox that redirect mail elsewhere are not looked at.
		route, outcome := dir.Resolve(addr)
		if outcome == directory.Unknown || len(route.External) > 0 || slices.ContainsFunc(route.Mailboxes, func(m *config.Mailbox) bool {
			o, ok := dir.OrganisationOf(m.StorageID)
			return !ok || o != org
		}) {
			out = append(out, addr)
		}
	}
	return out
}

// Reply is a draft answering the message id: to its Reply-To (or From),
// with all with the other recipients in Cc (not the caller's own
// addresses), "Re: " subject, In-Reply-To and References, and the
// original text quoted below.
func (c *Client) Reply(ctx context.Context, id string, all bool) (Draft, error) {
	m, err := c.Message(ctx, id, false)
	if err != nil {
		return Draft{}, err
	}
	dir := c.b.Directory()
	me, _ := dir.MailboxByStorageID(c.own())
	mine := func(addr string) bool {
		if me == nil {
			return false
		}
		mode, _ := dir.SendMode(me, directory.Normalize(addr))
		return mode == directory.SendOwn
	}
	to := m.ReplyTo
	if len(to) == 0 {
		to = m.From
	}
	d := Draft{Subject: prefixed("Re: ", m.Subject), InReplyTo: m.MessageID}
	seen := map[string]bool{}
	addTo := func(list *[]string, as []Address) {
		for _, a := range as {
			addr := directory.Normalize(a.Email)
			if addr == "" || seen[addr] || mine(addr) {
				continue
			}
			seen[addr] = true
			*list = append(*list, (&netmail.Address{Name: a.Name, Address: a.Email}).String())
		}
	}
	addTo(&d.To, to)
	if all {
		addTo(&d.Cc, m.To)
		addTo(&d.Cc, m.Cc)
	}
	if len(d.To) == 0 && len(d.Cc) == 0 {
		// Answering one's own message: to its recipients.
		addTo(&d.To, m.To)
	}
	refs := append(slices.Clone(m.References), m.MessageID)
	if len(m.References) == 0 && len(m.InReplyTo) > 0 {
		refs = append(slices.Clone(m.InReplyTo[:1]), m.MessageID)
	}
	for _, r := range refs {
		if r != "" {
			d.References = append(d.References, r)
		}
	}
	d.Text = quote(m)
	return d, nil
}

// prefixed puts p ("Re: ", "Fwd: ") in front of a subject that does not
// start with it already.
func prefixed(p, subject string) string {
	if strings.HasPrefix(strings.ToLower(subject), strings.ToLower(p)) {
		return subject
	}
	return p + subject
}

// quote is the original text quoted for a reply.
func quote(m Message) string {
	var b strings.Builder
	who := "the sender"
	if len(m.From) > 0 {
		who = m.From[0].Email
		if m.From[0].Name != "" {
			who = m.From[0].Name
		}
	}
	b.WriteString("\n\nOn " + m.Date.UTC().Format("Mon, 2 Jan 2006 at 15:04 MST") + ", " + who + " wrote:\n")
	for _, line := range strings.Split(strings.TrimRight(m.Text, "\n"), "\n") {
		b.WriteString(">")
		if line != "" && !strings.HasPrefix(line, ">") {
			b.WriteString(" ")
		}
		b.WriteString(strings.TrimRight(line, "\r"))
		b.WriteString("\n")
	}
	return b.String()
}

// Forward is a draft forwarding the message id: "Fwd: " subject and the
// original attached as it is (message/rfc822), so its attachments and
// formatting go along.
func (c *Client) Forward(ctx context.Context, id string) (Draft, OutAttachment, error) {
	l, err := c.locate(ctx, id)
	if err != nil {
		return Draft{}, OutAttachment{}, err
	}
	if l.msg.Size > maxForwardBytes {
		return Draft{}, OutAttachment{}, invalid("the message is larger than %d MB and cannot be forwarded here", maxForwardBytes>>20)
	}
	m, err := c.Message(ctx, id, false)
	if err != nil {
		return Draft{}, OutAttachment{}, err
	}
	f, err := c.b.Store().Open(l.msg)
	if err != nil {
		return Draft{}, OutAttachment{}, storeErr(err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxForwardBytes+1))
	if err != nil {
		return Draft{}, OutAttachment{}, err
	}
	if len(raw) > maxForwardBytes {
		return Draft{}, OutAttachment{}, invalid("the message is larger than %d MB and cannot be forwarded here", maxForwardBytes>>20)
	}
	name := cutUTF8(strings.TrimSpace(m.Subject), 100)
	if name == "" {
		name = "message"
	}
	return Draft{Subject: prefixed("Fwd: ", m.Subject)},
		OutAttachment{Filename: name + ".eml", ContentType: "message/rfc822", Data: raw, Verbatim: true}, nil
}

// DraftContent reads a draft back for sending it: its recipients,
// subject, text and attachments (the HTML version is not kept).
func (c *Client) DraftContent(ctx context.Context, id string) (Draft, []OutAttachment, error) {
	l, err := c.locate(ctx, id)
	if err != nil {
		return Draft{}, nil, err
	}
	if roleOf(l.folder) != RoleDrafts {
		return Draft{}, nil, invalid("draft_id must name a message in a Drafts folder")
	}
	m, err := c.Message(ctx, id, false)
	if err != nil {
		return Draft{}, nil, err
	}
	list := func(as []Address) []string {
		var out []string
		for _, a := range as {
			out = append(out, (&netmail.Address{Name: a.Name, Address: a.Email}).String())
		}
		return out
	}
	d := Draft{To: list(m.To), Cc: list(m.Cc), Bcc: list(m.Bcc), Subject: m.Subject, Text: m.Text, References: m.References}
	if len(m.From) > 0 {
		d.From = m.From[0].Email
	}
	if len(m.InReplyTo) > 0 {
		d.InReplyTo = m.InReplyTo[0]
	}
	var atts []OutAttachment
	for _, a := range m.Attachments {
		if a.Inline {
			continue
		}
		ad, err := c.Attachment(ctx, id, a.Index)
		if err != nil {
			return Draft{}, nil, err
		}
		atts = append(atts, OutAttachment{Filename: ad.Filename, ContentType: ad.ContentType, Data: ad.Data})
	}
	return d, atts, nil
}
