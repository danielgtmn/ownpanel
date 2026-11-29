package dav

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
	"github.com/danielgtmn/ownpanel/internal/mail/sched"
)

// Limits of the notices and of the server-made overrides (security
// review of G5b-1b).

// TestNoticeMailCap: at most sched.MaxNoticeMailsPerHour mails from one
// organiser to one person an hour; beyond, only the notice. The last mail
// says so.
func TestNoticeMailCap(t *testing.T) {
	e := schedEnv(t, nil)
	n := sched.MaxNoticeMailsPerHour + 2
	for i := range n {
		uid := "cap-" + strconv.Itoa(i)
		expect(t, e.as("PUT", calPath+uid+".ics", putHdr, invite(uid, "Cap "+strconv.Itoa(i), withBob)), http.StatusCreated)
	}
	e.runJobs()
	mails := e.inbox('b')
	if len(mails) != sched.MaxNoticeMailsPerHour {
		t.Fatalf("%d mails", len(mails))
	}
	last := strings.ReplaceAll(mails[len(mails)-1], "=\r\n", "")
	mustContain(t, last, "further changes only show in your calendar")
	if strings.Contains(strings.ReplaceAll(mails[0], "=\r\n", ""), "further changes") {
		t.Error("the first mail says it is the last")
	}
	if got := len(e.items(bob, bobPW, bobInbox)); got != n {
		t.Fatalf("%d notices", got)
	}
}

// TestNoticeMailOrganiserCap: an organiser's mails per hour are bounded
// however many people and events they spread them over.
func TestNoticeMailOrganiserCap(t *testing.T) {
	e := schedEnv(t, nil)
	ctx := context.Background()
	now := time.Now()
	if ok, err := e.srv.Store().ReserveMarks(ctx, sched.KeyNoticeMails+mailtest.ID('a'), sched.MaxNoticeMailsPerOrganiser,
		sched.MaxNoticeMailsPerOrganiser, now.Add(-time.Hour), now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	expect(t, e.as("PUT", calPath+"oc.ics", putHdr, invite("oc-1", "Many", withBob)), http.StatusCreated)
	e.runJobs()
	if len(e.inbox('b')) != 0 || len(e.items(bob, bobPW, bobInbox)) != 1 {
		t.Fatalf("%d mails, %d notices", len(e.inbox('b')), len(e.items(bob, bobPW, bobInbox)))
	}
}

// TestNoticeMailOfDelegate: a change a holder made in a team calendar
// names them in Sender.
func TestNoticeMailOfDelegate(t *testing.T) {
	e := schedEnv(t, nil)
	team := bobCalHome + TeamName(mailtest.ID('9'), "calendar") + "/"
	ev := strings.ReplaceAll(invite("dg-1", "Team day", "ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:"+carol+"\r\n"), "alice@example.org", office)
	expect(t, e.bob("PUT", team+"dg.ics", putHdr, ev), http.StatusCreated)
	e.runJobs()
	mails := e.inbox('c')
	if len(mails) != 1 {
		t.Fatalf("%d mails", len(mails))
	}
	mustContain(t, mails[0], "From: \"Office\" <"+office+">\r\n", "Sender: <bob@example.org>\r\n")
}

// TestNoNoticeForIgnoredReply: an answer the organiser's event does not
// take (an occurrence that does not exist) leaves no notice.
func TestNoNoticeForIgnoredReply(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "ig.ics"
	expect(t, e.as("PUT", path, putHdr, weekly("ig-1")), http.StatusCreated)
	e.runJobs()
	got := e.bob("GET", bobCal+"ig-1.ics", nil, "").body
	ov := "BEGIN:VEVENT\r\nUID:ig-1\r\nRECURRENCE-ID:20261218T090000Z\r\nDTSTAMP:20261101T000000Z\r\nDTSTART:20261218T090000Z\r\nDTEND:20261218T100000Z\r\nSUMMARY:Weekly\r\n" +
		"ORGANIZER;CN=Alice:mailto:alice@example.org\r\nATTENDEE;CN=Bob;PARTSTAT=DECLINED:mailto:bob@example.org\r\nEND:VEVENT\r\n"
	expect(t, e.bob("PUT", bobCal+"ig-1.ics", putHdr, strings.Replace(got, "END:VCALENDAR", ov+"END:VCALENDAR", 1)), http.StatusNoContent)
	e.runJobs()
	if items := e.items(alice, alicePW, aliceInbox); len(items) != 0 {
		t.Fatalf("notice of an ignored answer: %v", items)
	}
	if strings.Contains(e.as("GET", path, nil, "").body, "RECURRENCE-ID") {
		t.Fatal("override for an occurrence that does not exist")
	}
}

// TestReplyPartlyApplied: an answer applied in part reports 2.0; one of
// which nothing could be applied (the event would grow too large) 5.1.
func TestReplyPartlyApplied(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "pa.ics"
	expect(t, e.as("PUT", path, putHdr, weekly("pa-1")), http.StatusCreated)
	e.runJobs()
	// Alice's description fills the event up to just below the size that
	// can be passed on.
	// Short lines, so that no folding changes the size.
	base := e.as("GET", path, nil, "").body
	padLine := "X-PAD:" + strings.Repeat("x", 60) + "\r\n"
	pad := strings.Repeat(padLine, (sched.MaxCopyBytes-150-len(base))/len(padLine))
	expect(t, e.as("PUT", path, putHdr, strings.Replace(base, "SUMMARY:Weekly\r\n", "SUMMARY:Weekly\r\n"+pad, 1)), http.StatusNoContent)
	e.runJobs()
	stored := e.as("GET", path, nil, "").body
	if len(stored) > sched.MaxCopyBytes-80 || len(stored) < sched.MaxCopyBytes-400 {
		t.Fatalf("event of %d bytes", len(stored))
	}
	got := e.bob("GET", bobCal+"pa-1.ics", nil, "").body
	ov := "BEGIN:VEVENT\r\nUID:pa-1\r\nRECURRENCE-ID:20261217T090000Z\r\nDTSTAMP:20261101T000000Z\r\nDTSTART:20261217T090000Z\r\nDTEND:20261217T100000Z\r\nSUMMARY:Weekly\r\n" +
		"ORGANIZER;CN=Alice:mailto:alice@example.org\r\nATTENDEE;CN=Bob;PARTSTAT=DECLINED:mailto:bob@example.org\r\nEND:VEVENT\r\n"
	// Only the occurrence: nothing applied, 5.1.
	expect(t, e.bob("PUT", bobCal+"pa-1.ics", putHdr, strings.Replace(got, "END:VCALENDAR", ov+"END:VCALENDAR", 1)), http.StatusNoContent)
	e.runJobs()
	mine := unfold(e.bob("GET", bobCal+"pa-1.ics", nil, "").body)
	mustContain(t, mine, "ORGANIZER;CN=Alice;SCHEDULE-STATUS=5.1")
	if strings.Contains(e.as("GET", path, nil, "").body, "RECURRENCE-ID") || len(e.items(alice, alicePW, aliceInbox)) != 0 {
		t.Fatal("refused override stored or announced")
	}
	// The series accepted as well: applied in part, 2.0.
	mine = e.bob("GET", bobCal+"pa-1.ics", nil, "").body
	accepted := strings.Replace(mine, "CN=Bob;PARTSTAT=NEEDS-ACTION", "CN=Bob;PARTSTAT=ACCEPTED", 1)
	if accepted == mine {
		t.Fatal("no answer to change")
	}
	expect(t, e.bob("PUT", bobCal+"pa-1.ics", putHdr, accepted), http.StatusNoContent)
	e.runJobs()
	mustContain(t, unfold(e.bob("GET", bobCal+"pa-1.ics", nil, "").body), "ORGANIZER;CN=Alice;SCHEDULE-STATUS=2.0")
	body := unfold(e.as("GET", path, nil, "").body)
	if l := line(body, ":mailto:bob@example.org"); !strings.Contains(l, "PARTSTAT=ACCEPTED") || strings.Contains(body, "RECURRENCE-ID") {
		t.Fatalf("alice's event:\n%s", l)
	}
	if len(body) > sched.MaxCopyBytes {
		t.Fatalf("event of %d bytes", len(body))
	}
	if items := e.items(alice, alicePW, aliceInbox); len(items) != 1 {
		t.Fatalf("notices %v", items)
	} else if n := e.as("GET", aliceInbox+items[0], nil, "").body; strings.Contains(n, "RECURRENCE-ID") {
		t.Fatalf("the notice shows the part not applied:\n%s", n)
	}
}
