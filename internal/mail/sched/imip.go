package sched

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
)

// Sending is who an iMIP message comes from: From (with a display name)
// and, when a holder sends on behalf of a shared mailbox, Sender.
type Sending struct {
	FromName string
	From     string
	Sender   string
	Host     string // for the Message-ID
}

// Message builds the iMIP message (RFC 6047) of o: multipart/alternative
// with a short text part and the calendar as text/calendar; method=….
func Message(o Outgoing, s Sending, now time.Time) []byte {
	var b bytes.Buffer
	from := mail.Address{Name: oneLine(s.FromName, 100), Address: s.From}
	fmt.Fprintf(&b, "From: %s\r\n", from.String())
	if s.Sender != "" {
		fmt.Fprintf(&b, "Sender: %s\r\n", (&mail.Address{Address: s.Sender}).String())
	}
	var to []string
	for _, a := range o.To {
		to = append(to, (&mail.Address{Address: a}).String())
	}
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(to, ",\r\n "))
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", subject(o, s)))
	fmt.Fprintf(&b, "Date: %s\r\n", now.Format(time.RFC1123Z))
	id := make([]byte, 16)
	rand.Read(id)
	host := s.Host
	if host == "" {
		host = "localhost"
	}
	fmt.Fprintf(&b, "Message-ID: <%s@%s>\r\n", hex.EncodeToString(id), host)
	fmt.Fprintf(&b, "MIME-Version: 1.0\r\n")
	bnd := make([]byte, 12)
	rand.Read(bnd)
	boundary := "=_" + hex.EncodeToString(bnd)
	fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", boundary)

	fmt.Fprintf(&b, "--%s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", boundary)
	qp := quotedprintable.NewWriter(&b)
	qp.Write([]byte(strings.ReplaceAll(text(o, s), "\n", "\r\n")))
	qp.Close()
	fmt.Fprintf(&b, "\r\n--%s\r\nContent-Type: text/calendar; charset=utf-8; method=%s\r\nContent-Transfer-Encoding: base64\r\n\r\n", boundary, o.Method)
	enc := base64.StdEncoding.EncodeToString(Encode(o.Cal))
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return b.Bytes()
}

// summary is the event's summary as one clean line.
func summary(cal *ical.Calendar) string {
	m := master(cal)
	if m == nil {
		return ""
	}
	s := ""
	if p := m.Props.Get(ical.PropSummary); p != nil {
		if t, err := p.Text(); err == nil {
			s = t
		} else {
			s = p.Value
		}
	}
	s = oneLine(s, 200)
	if s == "" {
		s = "(no title)"
	}
	return s
}

// oneLine keeps a value fit for a mail header: no control characters, at
// most max characters.
func oneLine(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

func subject(o Outgoing, s Sending) string {
	sum := summary(o.Cal)
	switch o.Method {
	case MethodRequest:
		if o.Update {
			return "Updated invitation: " + sum
		}
		return "Invitation: " + sum
	case MethodCancel:
		return "Cancelled: " + sum
	case MethodReply:
		switch replyStat(o) {
		case "ACCEPTED":
			return "Accepted: " + sum
		case "DECLINED":
			return "Declined: " + sum
		case "TENTATIVE":
			return "Tentatively accepted: " + sum
		}
		return "Reply: " + sum
	}
	return sum
}

func replyStat(o Outgoing) string {
	for _, c := range events(o.Cal) {
		for _, at := range c.Props.Values(ical.PropAttendee) {
			return partStat(&at)
		}
	}
	return ""
}

func text(o Outgoing, s Sending) string {
	who := oneLine(s.FromName, 100)
	if who == "" {
		who = s.From
	}
	sum := summary(o.Cal)
	var b strings.Builder
	switch o.Method {
	case MethodRequest:
		if o.Update {
			fmt.Fprintf(&b, "%s has changed the event \"%s\".\n", who, sum)
		} else {
			fmt.Fprintf(&b, "%s invites you to \"%s\".\n", who, sum)
		}
	case MethodCancel:
		fmt.Fprintf(&b, "%s has cancelled \"%s\".\n", who, sum)
	case MethodReply:
		switch replyStat(o) {
		case "ACCEPTED":
			fmt.Fprintf(&b, "%s has accepted \"%s\".\n", who, sum)
		case "DECLINED":
			fmt.Fprintf(&b, "%s has declined \"%s\".\n", who, sum)
		case "TENTATIVE":
			fmt.Fprintf(&b, "%s has tentatively accepted \"%s\".\n", who, sum)
		default:
			fmt.Fprintf(&b, "%s has replied to \"%s\".\n", who, sum)
		}
	}
	if m := master(o.Cal); m != nil {
		if t, date, ok := davobj.StartOf(o.Cal, m); ok {
			if date {
				fmt.Fprintf(&b, "\nWhen: %s\n", t.Format("Monday, 2 January 2006"))
			} else {
				fmt.Fprintf(&b, "\nWhen: %s\n", t.Format("Monday, 2 January 2006, 15:04 MST"))
			}
		}
		if p := m.Props.Get(ical.PropLocation); p != nil {
			if l, err := p.Text(); err == nil && oneLine(l, 200) != "" {
				fmt.Fprintf(&b, "Where: %s\n", oneLine(l, 200))
			}
		}
	}
	if o.Method != MethodReply {
		b.WriteString("\nYour calendar program shows the event with buttons to answer.\n")
	}
	return b.String()
}
