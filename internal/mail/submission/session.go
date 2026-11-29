package submission

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/netip"
	"net/textproto"
	"os"
	"strings"

	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"

	"github.com/danielgtmn/ownpanel/internal/mail/signin"
)

// Answers. They go to the person's mail client, which may show them.
var (
	errAuthRequired  = &smtp.SMTPError{Code: 530, EnhancedCode: smtp.EnhancedCode{5, 7, 0}, Message: "Authentication required"}
	errThrottled     = &smtp.SMTPError{Code: 454, EnhancedCode: smtp.EnhancedCode{4, 7, 0}, Message: "Too many failed sign-ins, try again later"}
	errSignInGone    = &smtp.SMTPError{Code: 530, EnhancedCode: smtp.EnhancedCode{5, 7, 0}, Message: "Sign-in no longer valid, sign in again"}
	errBlocked       = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "Sending is blocked for this mailbox; ask your administrator"}
	errNullSender    = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "An empty sender address is not allowed here"}
	errSenderDenied  = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "This mailbox may not send as this address"}
	errFromDenied    = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "The From address of the message may not be used by this mailbox"}
	errNoFrom        = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 6, 0}, Message: "The message has no readable From header"}
	errManyFrom      = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 6, 0}, Message: "The message must have exactly one From header"}
	errNeedSender    = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 6, 0}, Message: "A From header with several addresses needs a Sender header"}
	errBadSender     = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 6, 0}, Message: "The Sender header must hold exactly one address"}
	errSenderHdr     = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "The Sender address of the message may not be used by this mailbox"}
	errOnBehalf      = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "Sending on behalf of this address needs a Sender header with your own address"}
	errGroupDenied   = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "This address accepts mail only from certain senders"}
	errHeaderTooBig  = &smtp.SMTPError{Code: 552, EnhancedCode: smtp.EnhancedCode{5, 3, 4}, Message: "Message header too large"}
	errRateLimited   = &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 7, 1}, Message: "Sending limit reached, try again later"}
	errBadRcpt       = &smtp.SMTPError{Code: 553, EnhancedCode: smtp.EnhancedCode{5, 1, 3}, Message: "Recipient address not valid"}
	errUnknownRcpt   = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 1, 1}, Message: "No such recipient here"}
	errNoPostmaster  = &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 3, 0}, Message: "Postmaster mailbox not set up yet, try again later"}
	errAllFull       = &smtp.SMTPError{Code: 452, EnhancedCode: smtp.EnhancedCode{4, 2, 2}, Message: "Mailbox full, try again later"}
	errDiskFull      = &smtp.SMTPError{Code: 452, EnhancedCode: smtp.EnhancedCode{4, 3, 1}, Message: "Insufficient system storage, try again later"}
	errShutdown      = &smtp.SMTPError{Code: 421, EnhancedCode: smtp.EnhancedCode{4, 3, 2}, Message: "Service shutting down, try again later"}
	errLineTooLong   = &smtp.SMTPError{Code: 552, EnhancedCode: smtp.EnhancedCode{5, 3, 4}, Message: "Line too long"}
	errLocal         = &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 3, 0}, Message: "Local error, try again later"}
	errNoRecipients  = &smtp.SMTPError{Code: 554, EnhancedCode: smtp.EnhancedCode{5, 5, 1}, Message: "No valid recipients"}
	errSenderAddress = &smtp.SMTPError{Code: 553, EnhancedCode: smtp.EnhancedCode{5, 1, 7}, Message: "Sender address not valid"}
)

type session struct {
	s    *Server
	conn *smtp.Conn
	ip   netip.Addr
	box  *signin.Grant // signed-in mailbox (a copy), nil before AUTH

	// tx is the transaction MAIL started; nil before.
	tx *transaction
}

func newSession(s *Server, c *smtp.Conn) *session {
	ap, _ := netip.ParseAddrPort(c.Conn().RemoteAddr().String())
	return &session{s: s, conn: c, ip: ap.Addr().Unmap()}
}

func (ss *session) Reset() { ss.tx = nil }

func (ss *session) Logout() error { return nil }

// AuthMechanisms are offered only over TLS (go-smtp checks that, since
// AllowInsecureAuth stays false).
func (ss *session) AuthMechanisms() []string { return []string{sasl.Plain, sasl.Login} }

func (ss *session) Auth(mech string) (sasl.Server, error) {
	switch mech {
	case sasl.Plain:
		return sasl.NewPlainServer(func(identity, user, pass string) error {
			if identity != "" && !strings.EqualFold(identity, user) {
				return smtp.ErrAuthFailed
			}
			return ss.signIn(user, pass)
		}), nil
	case sasl.Login:
		return &loginServer{auth: ss.signIn}, nil
	}
	return nil, smtp.ErrAuthUnknownMechanism
}

func (ss *session) signIn(user, pass string) error {
	m, err := ss.s.opts.SignIn.Check(ss.s.opts.Directory(), ss.ip, user, pass)
	if errors.Is(err, signin.ErrThrottled) {
		return errThrottled
	}
	if err != nil {
		return smtp.ErrAuthFailed
	}
	ss.box = &m
	if ss.s.opts.Limits != nil {
		ss.s.opts.Limits.SignedIn(context.Background(), m.Mailbox, ss.ip)
	}
	return nil
}

func (ss *session) Mail(from string, _ *smtp.MailOptions) error {
	if ss.s.smtp.Stopping() {
		return errShutdown
	}
	ss.Reset()
	if ss.box == nil {
		return errAuthRequired
	}
	dir := ss.s.opts.Directory()
	if !signin.Valid(dir, *ss.box) {
		ss.box = nil
		return errSignInGone
	}
	tx := ss.s.pipe.begin(dir, &ss.box.Mailbox)
	if err := tx.mail(context.Background(), from); err != nil {
		return err
	}
	ss.tx = tx
	return nil
}

func (ss *session) Rcpt(to string, _ *smtp.RcptOptions) error {
	if ss.tx == nil {
		return errLocal
	}
	return ss.tx.rcpt(to)
}

// validLocal accepts printable ASCII local parts without spaces (quoted
// local parts with spaces and UTF-8 addresses are not supported).
func validLocal(l string) bool {
	if l == "" || len(l) > 64 {
		return false
	}
	for i := 0; i < len(l); i++ {
		if c := l[i]; c <= 0x20 || c >= 0x7f || c == '<' || c == '>' || c == '\\' {
			return false
		}
	}
	return true
}

func (ss *session) Data(r io.Reader) error {
	if ss.tx == nil || ss.box == nil {
		return errLocal
	}
	if !ss.tx.hasRecipients() {
		return errNoRecipients
	}
	f, err := os.CreateTemp(ss.s.opts.Store.TempDir(), "submit-*")
	if err != nil {
		ss.s.log.Error("submission: spool", "err", err)
		return errLocal
	}
	defer func() {
		f.Close()
		os.Remove(f.Name())
	}()
	bw := bufio.NewWriter(f)
	_, err = io.Copy(&crlfWriter{w: bw}, r)
	if err == nil {
		err = bw.Flush()
	}
	if err != nil {
		var se *smtp.SMTPError
		if errors.As(err, &se) {
			return se // message too large
		}
		if errors.Is(err, smtp.ErrTooLongLine) {
			return errLineTooLong
		}
		return errLocal
	}
	with := "ESMTPSA"
	if st, ok := ss.conn.TLSConnectionState(); ok {
		with += " (" + tlsVersion(st.Version) + ")"
	}
	return ss.tx.data(context.Background(), f, Via{From: "[" + ss.ip.String() + "]", With: with})
}

func tlsVersion(v uint16) string {
	switch v {
	case 0x0304:
		return "TLS1.3"
	case 0x0303:
		return "TLS1.2"
	}
	return "TLS"
}

// maxHeaderBytes bounds the header section of a submitted message; larger
// ones are refused, so the From check always sees the whole header.
const maxHeaderBytes = 1 << 20

var errHeaderTooLarge = errors.New("header too large")

// readHeader parses the header of the message in r and returns it with its
// raw bytes. A header section longer than maxHeaderBytes is
// errHeaderTooLarge. r has CRLF line endings (crlfWriter).
func readHeader(r io.Reader) (textproto.MIMEHeader, []byte, error) {
	var raw bytes.Buffer
	br := bufio.NewReader(io.TeeReader(io.LimitReader(r, maxHeaderBytes+1), &raw))
	h, err := textproto.NewReader(br).ReadMIMEHeader()
	b := raw.Bytes()
	end := bytes.Index(b, []byte("\r\n\r\n"))
	if end+4 > maxHeaderBytes || end < 0 && len(b) > maxHeaderBytes {
		return nil, nil, errHeaderTooLarge
	}
	if err != nil && !(errors.Is(err, io.EOF) && len(h) > 0) {
		return nil, nil, err
	}
	if end >= 0 {
		b = b[:end+2]
	}
	return h, b, nil
}

// crlfWriter turns bare LF into CRLF, so the stored and signed message has
// the line endings it will have on the wire.
type crlfWriter struct {
	w      io.Writer
	lastCR bool
}

func (c *crlfWriter) Write(p []byte) (int, error) {
	var out []byte
	start := 0
	for i, b := range p {
		if b == '\n' && !(i == 0 && c.lastCR || i > 0 && p[i-1] == '\r') {
			if out == nil {
				out = make([]byte, 0, len(p)+16)
			}
			out = append(out, p[start:i]...)
			out = append(out, '\r', '\n')
			start = i + 1
		}
	}
	if len(p) > 0 {
		c.lastCR = p[len(p)-1] == '\r'
	}
	if out == nil {
		_, err := c.w.Write(p)
		return len(p), err
	}
	out = append(out, p[start:]...)
	_, err := c.w.Write(out)
	return len(p), err
}
