package sched

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"time"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
)

// Notification mail (G5b-1b): when an invitation, a change that
// reschedules or a cancellation from inside the organisation reaches a
// person's calendar, they get a short plain mail about it, unless they
// turned it off. It has no calendar part on purpose: mail programs would
// offer to accept it and write a second copy of the event. It is
// delivered locally, marked Auto-Submitted, and counts against no limit.

// Limits of notification mail: per organiser and recipient mailbox at most
// MaxNoticeMailsPerHour an hour and MaxNoticeMailsPerDay a day, per
// organiser MaxNoticeMailsPerOrganiser an hour (an organiser cannot get
// around the per-event limit of changes by spreading them over many
// events). Beyond them only the notice in the scheduling inbox is written.
const (
	MaxNoticeMailsPerHour      = 10
	MaxNoticeMailsPerDay       = 50
	MaxNoticeMailsPerOrganiser = 500
)

// KeyNoticeMails + organiser storage id (+ ":" + recipient storage id):
// one send log entry per notification mail.
const KeyNoticeMails = "schednotice:"

// Kinds of notices.
const (
	NoticeInvited   = "invited"
	NoticeChanged   = "changed"
	NoticeCancelled = "cancelled"
	// NoticeApproval: a booking of a room or equipment waits for the
	// reader, who has Write on it, to accept or decline it (G5b-2).
	NoticeApproval = "approval"
)

// Notice is what a notification mail says.
type Notice struct {
	Kind string
	// FromName and From are the organiser (display name and address).
	FromName, From string
	// To is the attendee's address.
	To string
	// Cal is the event as the attendee's copy shows it.
	Cal *ical.Calendar
	// Host names the server (Message-ID).
	Host string
	// Sender is the address of someone who changed the organiser's
	// calendar for them (a holder of a team calendar), "" for the organiser.
	Sender string
	// Last: the limit of these mails is reached; further changes only show
	// in the calendar for a while.
	Last bool
	// Resource names the room or equipment of a NoticeApproval.
	Resource string
}

// NotificationMail builds the notification mail of n.
func NotificationMail(n Notice, now time.Time) []byte {
	var b bytes.Buffer
	from := mail.Address{Name: oneLine(n.FromName, 100), Address: n.From}
	fmt.Fprintf(&b, "From: %s\r\n", from.String())
	if n.Sender != "" && n.Sender != n.From {
		fmt.Fprintf(&b, "Sender: %s\r\n", (&mail.Address{Address: n.Sender}).String())
	}
	fmt.Fprintf(&b, "To: %s\r\n", (&mail.Address{Address: n.To}).String())
	sum := summary(n.Cal)
	subj := "Invitation: " + sum
	switch n.Kind {
	case NoticeChanged:
		subj = "Updated invitation: " + sum
	case NoticeCancelled:
		subj = "Cancelled: " + sum
	case NoticeApproval:
		subj = "Booking request for " + oneLine(n.Resource, 100) + ": " + sum
	}
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", subj))
	fmt.Fprintf(&b, "Date: %s\r\n", now.Format(time.RFC1123Z))
	id := make([]byte, 16)
	rand.Read(id)
	host := n.Host
	if host == "" {
		host = "localhost"
	}
	fmt.Fprintf(&b, "Message-ID: <%s@%s>\r\n", hex.EncodeToString(id), host)
	b.WriteString("Auto-Submitted: auto-generated\r\n")
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	qp := quotedprintable.NewWriter(&b)
	qp.Write([]byte(strings.ReplaceAll(noticeText(n), "\n", "\r\n")))
	qp.Close()
	b.WriteString("\r\n")
	return b.Bytes()
}

func noticeText(n Notice) string {
	who := oneLine(n.FromName, 100)
	if who == "" {
		who = n.From
	}
	sum := summary(n.Cal)
	var b strings.Builder
	switch n.Kind {
	case NoticeChanged:
		fmt.Fprintf(&b, "%s has changed \"%s\".\n", who, sum)
	case NoticeCancelled:
		fmt.Fprintf(&b, "%s has cancelled \"%s\".\n", who, sum)
	case NoticeApproval:
		fmt.Fprintf(&b, "%s asks to book %s for \"%s\".\n", who, oneLine(n.Resource, 100), sum)
	default:
		fmt.Fprintf(&b, "%s invited you to \"%s\".\n", who, sum)
	}
	if m := master(n.Cal); m != nil {
		if t, date, ok := davobj.StartOf(n.Cal, m); ok {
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
	switch n.Kind {
	case NoticeCancelled:
		b.WriteString("\nYour calendar shows the event as cancelled. You can delete it there.\n")
	case NoticeApproval:
		fmt.Fprintf(&b, "\nThe booking waits for approval. Open the calendar of %s and accept or decline it there.\n", oneLine(n.Resource, 100))
	default:
		b.WriteString("\nThe event is in your calendar already. Answer there.\n")
	}
	if n.Last {
		fmt.Fprintf(&b, "\nThis is the last message about events from %s for a while: further changes only show in your calendar.\n", who)
	}
	b.WriteString("\nYou can turn off these messages in your account, under \"Calendars and contacts\".\n")
	return b.String()
}
