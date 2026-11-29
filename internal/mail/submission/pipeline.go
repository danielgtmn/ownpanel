package submission

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/mail"
	"net/textproto"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-smtp"

	"github.com/danielgtmn/ownpanel/internal/mail/auth"
	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/deliver"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/queue"
	"github.com/danielgtmn/ownpanel/internal/mail/smtpd"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// The submission pipeline: every check and every step a message sent by a
// signed-in mailbox goes through, whatever it came in by. The SMTP session
// runs it command by command (MAIL, RCPT, DATA answer one at a time);
// Pipeline.Send runs it at once for senders that hand in a whole message
// (the mailbox's MCP endpoint, invitations later). Refusals are the
// *smtp.SMTPError values of this package, whose Message is a sentence for
// people.

// PipelineOptions are the parts of the mail service a Pipeline uses.
type PipelineOptions struct {
	Store *storage.Store
	// Directory returns the current configuration view.
	Directory func() *directory.Directory
	// Limits counts sent messages and blocks mailboxes; nil: no limits
	// (tests).
	Limits *Limiter
	Queue  *queue.Queue
	Signer *auth.Signer
	// Deliver stores mail for mailboxes of this server and runs their
	// filters; nil means one with Store, Queue and Signer.
	Deliver *deliver.Deliverer
	// FreeBytes reports free disk space; nil means Store.FreeBytes.
	FreeBytes    func() (int64, error)
	MinFreeBytes int64
	// Now is the clock; nil means time.Now.
	Now    func() time.Time
	Logger *slog.Logger
}

// Pipeline sends messages of signed-in mailboxes.
type Pipeline struct {
	o   PipelineOptions
	log *slog.Logger
}

// NewPipeline returns a pipeline, with defaults for what o leaves out.
func NewPipeline(o PipelineOptions) *Pipeline {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.MinFreeBytes == 0 {
		o.MinFreeBytes = smtpd.DefaultMinFreeBytes
	}
	if o.FreeBytes == nil {
		o.FreeBytes = o.Store.FreeBytes
	}
	if o.Signer == nil {
		o.Signer = auth.NewSigner()
	}
	if o.Deliver == nil {
		o.Deliver = deliver.New(deliver.Options{Store: o.Store, Queue: o.Queue, Signer: o.Signer, Logger: o.Logger, Now: o.Now})
	}
	return &Pipeline{o: o, log: o.Logger}
}

// Via describes how a message came in, for its Received header:
// "Received: from <From> (authenticated) by <host> (ownpanel) with <With>".
type Via struct {
	// From names the client, e.g. "[192.0.2.1]".
	From string
	// With is the protocol, e.g. "ESMTPSA (TLS1.3)" or "HTTPS".
	With string
}

// Envelope is the envelope of a message: the sender (MAIL FROM) and the
// recipients (RCPT TO), including Bcc.
type Envelope struct {
	From string
	To   []string
}

// ErrMessageTooLarge: the message is larger than Limits.MaxMessageBytes.
var ErrMessageTooLarge = &smtp.SMTPError{Code: 552, EnhancedCode: smtp.EnhancedCode{5, 3, 4}, Message: "Message too large"}

// Send runs the whole pipeline for one message of the signed-in mailbox
// me (the caller authenticated it; Send takes its current state from the
// directory): the envelope checks, then the message's (From and Sender,
// sending limits, DKIM, delivery and the queue). msg is the message as
// built, header and body; bare LF become CRLF. Nothing is sent when any
// check fails; the error is then one of this package's *smtp.SMTPError.
func (p *Pipeline) Send(ctx context.Context, me config.Mailbox, env Envelope, msg io.Reader, via Via) error {
	dir := p.o.Directory()
	cur, ok := dir.MailboxByStorageID(me.StorageID)
	if !ok || cur.NoSignIn() {
		return errSignInGone
	}
	tx := p.begin(dir, cur)
	if err := tx.mail(ctx, env.From); err != nil {
		return err
	}
	if max := dir.Limits().MaxRecipients; max > 0 && len(env.To) > max {
		return errTooManyRcpts
	}
	for _, to := range env.To {
		if err := tx.rcpt(to); err != nil {
			return err
		}
	}
	if !tx.hasRecipients() {
		return errNoRecipients
	}
	f, err := os.CreateTemp(p.o.Store.TempDir(), "submit-*")
	if err != nil {
		p.log.Error("submission: spool", "err", err)
		return errLocal
	}
	defer func() {
		f.Close()
		os.Remove(f.Name())
	}()
	limit := dir.Limits().MaxMessageBytes
	bw := bufio.NewWriter(f)
	n, err := io.Copy(&crlfWriter{w: bw}, io.LimitReader(msg, limit+1))
	if err == nil {
		err = bw.Flush()
	}
	if err != nil {
		p.log.Error("submission: spool", "err", err)
		return errLocal
	}
	if limit > 0 && n > limit {
		return ErrMessageTooLarge
	}
	return tx.data(ctx, f, via)
}

var errTooManyRcpts = &smtp.SMTPError{Code: 452, EnhancedCode: smtp.EnhancedCode{4, 5, 3}, Message: "Too many recipients"}

// transaction is one message on its way: what MAIL and RCPT found.
type transaction struct {
	p   *Pipeline
	dir *directory.Directory
	me  *config.Mailbox // the signed-in mailbox, as the directory has it

	from string
	// owner is the mailbox the envelope sender belongs to when it is not
	// the signed-in one (send as or on behalf of a shared or delegated
	// mailbox): its limits count too and it gets the bounces.
	owner    *config.Mailbox
	local    []*config.Mailbox
	rcptOf   map[string]string // storage id → the first recipient address that reached it
	external []string
}

func (p *Pipeline) begin(dir *directory.Directory, me *config.Mailbox) *transaction {
	return &transaction{p: p, dir: dir, me: me}
}

func (tx *transaction) hasRecipients() bool { return len(tx.local) > 0 || len(tx.external) > 0 }

// mail checks the envelope sender: blocks, send-as and on behalf, limits.
func (tx *transaction) mail(ctx context.Context, from string) error {
	store := tx.p.o.Store
	b, err := store.Blocked(ctx, tx.me.StorageID)
	if err != nil {
		tx.p.log.Error("submission: block state", "err", err)
		return errLocal
	}
	if b.Blocked {
		return errBlocked
	}
	if from == "" {
		return errNullSender
	}
	addr := directory.Normalize(from)
	if !config.ValidAddress(addr) {
		return errSenderAddress
	}
	mode, owner := tx.dir.SendMode(tx.me, addr)
	if mode == directory.SendDenied {
		return errSenderDenied
	}
	boxes := []config.Mailbox{*tx.me}
	if mode != directory.SendOwn {
		ob, err := store.Blocked(ctx, owner.StorageID)
		if err != nil {
			tx.p.log.Error("submission: block state", "err", err)
			return errLocal
		}
		if ob.Blocked {
			return errBlocked
		}
		boxes = append(boxes, *owner)
		tx.owner = owner
	}
	if tx.p.o.Limits != nil {
		if err := tx.p.o.Limits.Check(ctx, tx.dir, boxes...); err != nil {
			return err
		}
	}
	tx.from = addr
	return nil
}

// rcpt checks and adds one recipient.
func (tx *transaction) rcpt(to string) error {
	addr := directory.Normalize(to)
	local, dom, ok := config.SplitAddress(addr)
	if !ok || !config.ValidDomain(dom) || len(addr) > 254 || !validLocal(local) {
		return errBadRcpt
	}
	_, isLocal := tx.dir.Domain(dom)
	if !isLocal && dom != tx.dir.Hostname() {
		if !slices.Contains(tx.external, addr) {
			tx.external = append(tx.external, addr)
		}
		return nil
	}
	route, out := tx.dir.Resolve(addr)
	switch out {
	case directory.Unknown:
		return errUnknownRcpt
	case directory.NoPostmaster:
		return errNoPostmaster
	}
	// A distribution group may take mail from its organisation or its
	// members only; the signed-in mailbox (and the one it sends for)
	// counts.
	if g, ok := tx.dir.Group(addr); ok && !tx.dir.GroupAllows(g, tx.from, tx.me, tx.owner) {
		return errGroupDenied
	}
	for _, m := range route.Mailboxes {
		if !slices.ContainsFunc(tx.local, func(b *config.Mailbox) bool { return b.StorageID == m.StorageID }) {
			tx.local = append(tx.local, m)
			if tx.rcptOf == nil {
				tx.rcptOf = map[string]string{}
			}
			tx.rcptOf[m.StorageID] = addr
		}
	}
	// External targets of local aliases go out with the rest: the sender
	// is a mailbox of ours, so no SRS is needed, and the message counts
	// once against the mailbox's and its domain's limits like any other.
	for _, t := range route.External {
		if !slices.Contains(tx.external, t) {
			tx.external = append(tx.external, t)
		}
	}
	return nil
}

func (tx *transaction) checkDisk() error {
	free, err := tx.p.o.FreeBytes()
	if err != nil {
		tx.p.log.Error("submission: free disk space", "err", err)
		return errLocal
	}
	if free < tx.p.o.MinFreeBytes {
		return errDiskFull
	}
	return nil
}

// data checks the spooled message f (CRLF line endings) and delivers it.
func (tx *transaction) data(ctx context.Context, f *os.File, via Via) error {
	p := tx.p
	store := p.o.Store
	if err := tx.checkDisk(); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return errLocal
	}
	hdr, rawHeader, err := readHeader(f)
	if errors.Is(err, errHeaderTooLarge) {
		return errHeaderTooBig
	}
	if err != nil {
		return errNoFrom
	}
	fromDomain, fromOwner, others, err := tx.checkFrom(hdr)
	if err != nil {
		return err
	}
	// The limits of the signed-in mailbox count, and those of every mailbox
	// it sends for (envelope, any From address, a Sender held through
	// send-as); none of those may be blocked.
	boxes := []config.Mailbox{*tx.me}
	for _, o := range append([]*config.Mailbox{tx.owner}, others...) {
		if o == nil || slices.ContainsFunc(boxes, func(b config.Mailbox) bool { return b.StorageID == o.StorageID }) {
			continue
		}
		b, err := store.Blocked(ctx, o.StorageID)
		if err != nil {
			p.log.Error("submission: block state", "err", err)
			return errLocal
		}
		if b.Blocked {
			return errBlocked
		}
		boxes = append(boxes, *o)
	}
	if p.o.Limits != nil {
		if err := p.o.Limits.Reserve(ctx, tx.dir, boxes...); err != nil {
			return err
		}
	}

	prefix := tx.addedHeaders(hdr, via)
	body := func() (io.Reader, error) {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		return io.MultiReader(bytes.NewReader(prefix), f), nil
	}
	sig := tx.sign(fromDomain, body)
	message := func() (io.Reader, error) {
		b, err := body()
		if err != nil {
			return nil, err
		}
		return io.MultiReader(strings.NewReader(sig), b), nil
	}

	// Local recipients first: if the queue then fails, the client tries
	// again and they get the message twice, which is better than outside
	// recipients getting it twice.
	var full []queue.Failure
	failed := 0
	// Mail between mailboxes runs the recipients' filters (and
	// out-of-office replies) like mail from outside; it comes from a
	// signed-in mailbox, so it passed every check.
	dm := &deliver.Message{Dir: tx.dir, Open: message, Size: spooledSize(f, prefix, sig), EnvelopeFrom: tx.from,
		SenderVerified: true, SenderAuthenticated: true, FromAligned: true}
	// Every mailbox stores first; forwards and replies of filters follow
	// only once the message is accepted.
	var pending []*deliver.Pending
	accepted := false
	defer func() {
		for _, pd := range pending {
			if accepted {
				pd.Finish(ctx)
			} else {
				pd.Abort(ctx)
			}
		}
	}()
	for _, m := range tx.local {
		pd, err := p.o.Deliver.Store(ctx, dm, deliver.Recipient{Mailbox: m, Rcpt: tx.rcptOf[m.StorageID]})
		switch {
		case err == nil:
			pending = append(pending, pd)
		case errors.Is(err, storage.ErrOverQuota):
			full = append(full, queue.Failure{Recipient: m.Address, Status: "5.2.2", Diagnostic: "552 5.2.2 the mailbox of the recipient is full"})
		default:
			failed++
			p.log.Error("submission: store message", "storage_id", m.StorageID, "err", err)
		}
	}
	if failed > 0 {
		return errLocal
	}
	if len(full) == len(tx.local) && len(tx.local) > 0 && len(tx.external) == 0 {
		return errAllFull
	}
	// Bounces go to the mailbox of the envelope sender.
	bounceTo := tx.me.StorageID
	if tx.owner != nil {
		bounceTo = tx.owner.StorageID
	}
	if len(tx.external) > 0 {
		msg, err := message()
		if err != nil {
			return errLocal
		}
		if err := p.o.Queue.Enqueue(ctx, msg, tx.from, bounceTo, tx.external); err != nil {
			p.log.Error("submission: enqueue", "err", err)
			return errLocal
		}
	}
	if len(full) > 0 {
		p.o.Queue.Bounce(ctx, tx.from, bounceTo, rawHeader, full)
	}
	if fromOwner != nil && fromOwner.Shared() && fromOwner.KeepSentCopy {
		tx.keepSentCopy(ctx, fromOwner, message)
	}
	accepted = true
	p.log.Info("submission: message accepted", "storage_id", tx.me.StorageID,
		"local", len(tx.local)-len(full), "external", len(tx.external), "signed", sig != "")
	return nil
}

// spooledSize is the size of the message as stored.
func spooledSize(f *os.File, prefix []byte, sig string) int64 {
	st, err := f.Stat()
	if err != nil {
		return 0
	}
	return st.Size() + int64(len(prefix)+len(sig))
}

// checkFrom checks the header From (exactly one field) and, when present,
// Sender (exactly one field with one address) against the sign-in, as RFC
// 5322 3.6.2 wants them: several From addresses need a Sender. Every
// address must be one the mailbox may send as: its own and its aliases,
// those of a mailbox it has the send-as right on, or exactly the address
// of a mailbox it may send on behalf of, and then only with a Sender of its
// own. It returns the domain of the first From address (the one that
// signs), the mailbox of that address when it is another mailbox's, and
// every other mailbox the message is sent for: those of all From addresses
// and of a Sender held through send-as.
func (tx *transaction) checkFrom(hdr textproto.MIMEHeader) (string, *config.Mailbox, []*config.Mailbox, error) {
	values := hdr.Values("From")
	if len(values) == 0 {
		return "", nil, nil, errNoFrom
	}
	if len(values) > 1 {
		return "", nil, nil, errManyFrom
	}
	list, err := (&mail.AddressParser{}).ParseList(values[0])
	if err != nil || len(list) == 0 {
		return "", nil, nil, errNoFrom
	}
	me := tx.me
	ownSender := false
	var others []*config.Mailbox
	senders := hdr.Values("Sender")
	switch {
	case len(senders) > 1:
		return "", nil, nil, errBadSender
	case len(senders) == 1:
		sl, err := (&mail.AddressParser{}).ParseList(senders[0])
		if err != nil || len(sl) != 1 {
			return "", nil, nil, errBadSender
		}
		switch mode, owner := tx.dir.SendMode(me, directory.Normalize(sl[0].Address)); mode {
		case directory.SendOwn:
			ownSender = true
		case directory.SendAsGrant:
			others = append(others, owner)
		default:
			return "", nil, nil, errSenderHdr
		}
	case len(list) > 1:
		return "", nil, nil, errNeedSender
	}
	domain := ""
	var first *config.Mailbox
	for i, a := range list {
		addr := directory.Normalize(a.Address)
		mode, owner := tx.dir.SendMode(me, addr)
		switch mode {
		case directory.SendDenied:
			return "", nil, nil, errFromDenied
		case directory.SendOnBehalfGrant:
			if !ownSender {
				return "", nil, nil, errOnBehalf
			}
		}
		if mode != directory.SendOwn {
			others = append(others, owner)
		}
		if i == 0 {
			_, domain, _ = config.SplitAddress(addr)
			if mode != directory.SendOwn {
				first = owner
			}
		}
	}
	return domain, first, others, nil
}

// keepSentCopy stores the sent message in the Sent folder of the shared
// mailbox it was sent for, read for the sender. A copy the mail program
// saved there already (the same Message-ID) is not stored twice, and the
// program's own copy is not stored after this one (see imapd). Failures
// are logged only: the message has been sent.
func (tx *transaction) keepSentCopy(ctx context.Context, owner *config.Mailbox, message func() (io.Reader, error)) {
	store := tx.p.o.Store
	folder := storage.Inbox
	if err := store.EnsureMailbox(ctx, owner.StorageID); err == nil {
		if folders, err := store.ListFolders(ctx, owner.StorageID); err == nil {
			for _, f := range folders {
				if f.SpecialUse == storage.SpecialSent {
					folder = f.Name
				}
			}
		}
	}
	if folder == storage.Inbox {
		tx.p.log.Warn("submission: no Sent folder for the copy of sent mail", "storage_id", owner.StorageID)
		return
	}
	msg, err := message()
	if err != nil {
		return
	}
	_, err = store.Append(ctx, owner.StorageID, folder, msg, storage.AppendOptions{
		Flags: []string{storage.FlagSeen}, Reader: tx.me.StorageID, Dedupe: true,
	})
	if err != nil {
		tx.p.log.Error("submission: keep a copy of sent mail", "storage_id", owner.StorageID, "err", err)
	}
}

// addedHeaders are the Received header and, when missing, Message-ID and
// Date.
func (tx *transaction) addedHeaders(hdr textproto.MIMEHeader, via Via) []byte {
	var b bytes.Buffer
	id := make([]byte, 8)
	rand.Read(id)
	now := tx.p.o.Now()
	fmt.Fprintf(&b, "Received: from %s (authenticated)\r\n\tby %s (ownpanel) with %s id %s;\r\n\t%s\r\n",
		via.From, tx.dir.Hostname(), via.With, hex.EncodeToString(id), now.Format(time.RFC1123Z))
	if hdr.Get("Message-Id") == "" {
		mid := make([]byte, 16)
		rand.Read(mid)
		fmt.Fprintf(&b, "Message-ID: <%s@%s>\r\n", hex.EncodeToString(mid), tx.dir.Hostname())
	}
	if hdr.Get("Date") == "" {
		fmt.Fprintf(&b, "Date: %s\r\n", now.Format(time.RFC1123Z))
	}
	return b.Bytes()
}

// sign returns the DKIM-Signature header for the message, or "" when the
// domain has no key or signing failed (the message goes out unsigned then;
// signing is a matter of deliverability, not of accepting mail).
func (tx *transaction) sign(domain string, body func() (io.Reader, error)) string {
	d, ok := tx.dir.Domain(domain)
	if !ok {
		return ""
	}
	r, err := body()
	if err != nil {
		return ""
	}
	sig, err := tx.p.o.Signer.Signature(d, r)
	if errors.Is(err, auth.ErrNoKey) {
		return ""
	}
	if err != nil {
		tx.p.log.Error("submission: DKIM signing failed", "domain", domain, "err", err)
		return ""
	}
	return sig
}

// ReserveInternal counts a change that delivers into calendars of the
// organisation against the sending limits of boxes
// (Limiter.ReserveInternal); without limits it only refuses blocked
// mailboxes.
func (p *Pipeline) ReserveInternal(ctx context.Context, dir *directory.Directory, boxes ...config.Mailbox) error {
	if p.o.Limits != nil {
		return p.o.Limits.ReserveInternal(ctx, dir, boxes...)
	}
	for _, box := range boxes {
		b, err := p.o.Store.Blocked(ctx, box.StorageID)
		if err != nil {
			return errLocal
		}
		if b.Blocked {
			return errBlocked
		}
	}
	return nil
}
