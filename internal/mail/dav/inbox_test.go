package dav

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// The scheduling inbox, the default calendar for invitations, the mail
// about invitations and the overrides the server makes for answers to
// single occurrences (G5b-1b).

const (
	bobInbox   = bobCalHome + "~inbox/"
	aliceInbox = "/dav/calendars/alice@example.org/~inbox/"
)

// items are the names of the notices in a scheduling inbox, as listed.
func (e *env) items(user, pw, inbox string) []string {
	e.t.Helper()
	r := e.do("PROPFIND", inbox, user, pw, map[string]string{"Depth": "1"}, `<d:propfind xmlns:d="DAV:"><d:prop><d:getetag/></d:prop></d:propfind>`)
	expect(e.t, r, http.StatusMultiStatus)
	var out []string
	for _, x := range parseMS(e.t, r).Responses {
		if name := strings.TrimPrefix(x.Href, inbox); name != "" && name != x.Href {
			out = append(out, name)
		}
	}
	return out
}

func TestInboxNotices(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "n.ics"
	expect(t, e.as("PUT", path, putHdr, invite("nt-1", "Notice", withBob)), http.StatusCreated)
	e.runJobs()
	items := e.items(bob, bobPW, bobInbox)
	if len(items) != 1 || !strings.HasPrefix(items[0], e.jobs("nt-1")[0].ID+"-0") {
		t.Fatalf("bob's inbox %v", items)
	}
	r := e.bob("GET", bobInbox+items[0], nil, "")
	expect(t, r, http.StatusOK, "METHOD:REQUEST", "SUMMARY:Notice")
	if strings.Contains(r.body, "X-OWNPANEL") || strings.Contains(r.body, "SCHEDULE-STATUS") {
		t.Fatalf("notice shows the server's own values:\n%s", r.body)
	}
	if r.hdr.Get("ETag") == "" {
		t.Error("no ETag")
	}
	// The inbox and its notices are no calendar: the copy is the only
	// object of the UID, deleting it answers.
	if objs, _ := e.srv.Store().DAVObjectsByUID(context.Background(), mailtest.ID('b'), "nt-1"); len(objs) != 1 {
		t.Fatalf("objects of the UID: %d", len(objs))
	}
	// Properties of the inbox.
	r = e.bob("PROPFIND", bobInbox, map[string]string{"Depth": "0"},
		`<d:propfind xmlns:d="DAV:" xmlns:cs="http://calendarserver.org/ns/"><d:prop><d:resourcetype/><d:sync-token/><cs:getctag/><d:current-user-privilege-set/><d:supported-report-set/></d:prop></d:propfind>`)
	expect(t, r, http.StatusMultiStatus, "schedule-inbox", "urn:ownpanel:sync:", "schedule-deliver", "unbind", "sync-collection", "calendar-multiget")
	if strings.Contains(r.body, "write-content") || strings.Contains(r.body, "<d:bind") {
		t.Fatalf("inbox privileges:\n%s", r.body)
	}
	tok, _ := parseMS(t, r).get(bobInbox).prop("sync-token")
	// Sync: nothing new, then a reschedule brings a second notice.
	r = e.bob("REPORT", bobInbox, nil, syncBody(tok))
	expect(t, r, http.StatusMultiStatus)
	if strings.Contains(r.body, ".ics") {
		t.Fatalf("changes since the token:\n%s", r.body)
	}
	cur := e.as("GET", path, nil, "").body
	expect(t, e.as("PUT", path, putHdr, strings.Replace(cur, "DTSTART:20261210T090000Z", "DTSTART:20261210T080000Z", 1)), http.StatusNoContent)
	e.runJobs()
	r = e.bob("REPORT", bobInbox, nil, syncBody(tok))
	expect(t, r, http.StatusMultiStatus, ".ics")
	if n := len(e.items(bob, bobPW, bobInbox)); n != 2 {
		t.Fatalf("%d notices after the reschedule", n)
	}
	// A change that is no reschedule is silent.
	cur = e.as("GET", path, nil, "").body
	expect(t, e.as("PUT", path, putHdr, strings.Replace(cur, "SUMMARY:Notice", "SUMMARY:Notice\r\nDESCRIPTION:More", 1)), http.StatusNoContent)
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"nt-1.ics", nil, ""), http.StatusOK, "DESCRIPTION:More")
	if n := len(e.items(bob, bobPW, bobInbox)); n != 2 {
		t.Fatalf("%d notices after a silent change", n)
	}
	if n := len(e.inbox('b')); n != 2 {
		t.Fatalf("%d mails after a silent change", n)
	}
	// Nobody writes into the inbox; notices may be deleted, the inbox not.
	expect(t, e.bob("PUT", bobInbox+"mine.ics", putHdr, invite("x", "X", "")), http.StatusForbidden)
	expect(t, e.bob("PUT", bobInbox+items[0], putHdr, invite("x", "X", "")), http.StatusForbidden)
	expect(t, e.bob("DELETE", bobInbox, nil, ""), http.StatusForbidden)
	n := len(e.jobs("nt-1"))
	expect(t, e.bob("DELETE", bobInbox+items[0], nil, ""), http.StatusNoContent)
	if len(e.jobs("nt-1")) != n {
		t.Error("deleting a notice scheduled something")
	}
	expect(t, e.bob("GET", bobCal+"nt-1.ics", nil, ""), http.StatusOK)
	// The inbox is listed once, as the inbox, not with the calendars.
	r = e.bob("PROPFIND", bobCalHome, map[string]string{"Depth": "1"}, `<d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/></d:prop></d:propfind>`)
	if strings.Count(r.body, "<d:href>"+bobInbox+"</d:href>") != 1 || strings.Count(r.body, "schedule-inbox") != 1 {
		t.Fatalf("home:\n%s", r.body)
	}

	// Bob's answer reaches alice's calendar and her inbox, not her mail.
	got := e.bob("GET", bobCal+"nt-1.ics", nil, "").body
	expect(t, e.bob("PUT", bobCal+"nt-1.ics", putHdr, strings.Replace(got, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1)), http.StatusNoContent)
	e.runJobs()
	ai := e.items(alice, alicePW, aliceInbox)
	if len(ai) != 1 {
		t.Fatalf("alice's inbox %v", ai)
	}
	expect(t, e.as("GET", aliceInbox+ai[0], nil, ""), http.StatusOK, "METHOD:REPLY", "PARTSTAT=ACCEPTED")
	if len(e.inbox('a')) != 0 {
		t.Error("the answer was mailed")
	}
	// The organiser's notice is not her event: a mail reply still finds
	// the event, and only it.
	if objs, _ := e.srv.Store().DAVObjectsByUID(context.Background(), mailtest.ID('a'), "nt-1"); len(objs) != 1 {
		t.Fatalf("alice's objects of the UID: %d", len(objs))
	}
	// Bob deletes his copy: no move (the notice is no copy), so he declines.
	expect(t, e.bob("DELETE", bobCal+"nt-1.ics", nil, ""), http.StatusNoContent)
	e.runJobs()
	if l := line(e.as("GET", path, nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "PARTSTAT=DECLINED") {
		t.Fatalf("deleting the copy did not decline: %s", l)
	}
}

// TestNoticeOnRetry: a job tried again after a crash writes no second
// notice and no second mail.
func TestNoticeOnRetry(t *testing.T) {
	e := schedEnv(t, nil)
	expect(t, e.as("PUT", calPath+"r.ics", putHdr, invite("rt-1", "Retry", withBob)), http.StatusCreated)
	e.runJobs()
	ctx := context.Background()
	j := e.jobs("rt-1")[0]
	if !j.Recipients[0].Notified || len(e.items(bob, bobPW, bobInbox)) != 1 || len(e.inbox('b')) != 1 {
		t.Fatalf("first run: %+v", j.Recipients)
	}
	// As if the worker died after the notice, before the result was saved.
	j.Recipients[0].Result = storage.ResultPending
	j.State = storage.JobRunning
	e.h.jobs.Run(ctx, j)
	if n := len(e.items(bob, bobPW, bobInbox)); n != 1 {
		t.Fatalf("%d notices", n)
	}
	if n := len(e.inbox('b')); n != 1 {
		t.Fatalf("%d mails", n)
	}
	if j := e.jobs("rt-1")[0]; j.Recipients[0].Result != "1.2" {
		t.Fatalf("retry: %+v", j.Recipients)
	}
}

// TestInvitationMailOffAndNoSignIn: without the mail the notice still
// comes; mailboxes nobody signs in to get neither.
func TestInvitationMailOffAndNoSignIn(t *testing.T) {
	e := schedEnv(t, nil)
	ctx := context.Background()
	if err := e.srv.Store().SetInvitationMail(ctx, mailtest.ID('b'), false); err != nil {
		t.Fatal(err)
	}
	expect(t, e.as("PUT", calPath+"o.ics", putHdr, invite("off-1", "Off", withBob+"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:"+office+"\r\n")), http.StatusCreated)
	e.runJobs()
	if len(e.inbox('b')) != 0 || len(e.items(bob, bobPW, bobInbox)) != 1 {
		t.Fatalf("bob: %d mails, %d notices", len(e.inbox('b')), len(e.items(bob, bobPW, bobInbox)))
	}
	if len(e.inbox('9')) != 0 {
		t.Error("the shared mailbox got a mail")
	}
	if _, err := e.srv.Store().DAVInbox(ctx, mailtest.ID('9')); err == nil {
		t.Error("the shared mailbox got an inbox")
	}
	if objs, _ := e.srv.Store().DAVObjectsByUID(ctx, mailtest.ID('9'), "off-1"); len(objs) != 1 {
		t.Fatal("the shared mailbox got no copy")
	}
}

// TestNoticeSkippedWhenFull: a full mailbox still gets the change in its
// copy; only the notice is left out.
func TestNoticeSkippedWhenFull(t *testing.T) {
	e := schedEnv(t, nil)
	ctx := context.Background()
	path := calPath + "q.ics"
	expect(t, e.as("PUT", path, putHdr, invite("qf-1", "Quota", withBob)), http.StatusCreated)
	e.runJobs()
	items := e.items(bob, bobPW, bobInbox)
	expect(t, e.bob("DELETE", bobInbox+items[0], nil, ""), http.StatusNoContent)
	// Room for a slightly larger copy, not for another notice.
	u, err := e.srv.Store().Usage(ctx, mailtest.ID('b'))
	if err != nil {
		t.Fatal(err)
	}
	cfg := *e.cfg
	cfg.Mailboxes = append([]config.Mailbox(nil), cfg.Mailboxes...)
	cfg.Mailboxes[1].QuotaBytes = u.Bytes + 300
	if err := e.srv.Load(ctx, &cfg); err != nil {
		t.Fatal(err)
	}
	cur := e.as("GET", path, nil, "").body
	expect(t, e.as("PUT", path, putHdr, strings.Replace(cur, "DTSTART:20261210T090000Z", "DTSTART:20261210T080000Z", 1)), http.StatusNoContent)
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"qf-1.ics", nil, ""), http.StatusOK, "DTSTART:20261210T080000Z")
	if n := len(e.items(bob, bobPW, bobInbox)); n != 0 {
		t.Fatalf("%d notices in a full mailbox", n)
	}
	if j := e.jobs("qf-1"); j[len(j)-1].Recipients[0].Result != "1.2" {
		t.Fatalf("job %+v", j[len(j)-1])
	}
}

func proppatchDefault(href string) string {
	return `<d:propertyupdate xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:set><d:prop><c:schedule-default-calendar-URL><d:href>` +
		href + `</d:href></c:schedule-default-calendar-URL></d:prop></d:set></d:propertyupdate>`
}

func TestDefaultCalendar(t *testing.T) {
	e := schedEnv(t, nil)
	expect(t, e.bob("MKCALENDAR", bobCalHome+"work/", nil, ""), http.StatusCreated)
	expect(t, e.bob("MKCALENDAR", bobCalHome+"tasks/", nil,
		`<c:mkcalendar xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:set><d:prop><c:supported-calendar-component-set><c:comp name="VTODO"/></c:supported-calendar-component-set></d:prop></d:set></c:mkcalendar>`),
		http.StatusCreated)
	prop := `<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><c:schedule-default-calendar-URL/></d:prop></d:propfind>`
	expect(t, e.bob("PROPFIND", bobInbox, map[string]string{"Depth": "0"}, prop), http.StatusMultiStatus, bobCal)
	// Only an own calendar that takes events.
	team := bobCalHome + TeamName(mailtest.ID('9'), "calendar") + "/"
	for _, href := range []string{team, bobCalHome + "tasks/", bobInbox, "/dav/calendars/alice@example.org/calendar/", bobCalHome + "nope/"} {
		r := e.bob("PROPPATCH", bobInbox, nil, proppatchDefault(href))
		expect(t, r, http.StatusMultiStatus, "403")
	}
	r := e.bob("PROPPATCH", bobInbox, nil, `<d:propertyupdate xmlns:d="DAV:"><d:set><d:prop><d:displayname>Mine</d:displayname></d:prop></d:set></d:propertyupdate>`)
	expect(t, r, http.StatusMultiStatus, "403")
	r = e.bob("PROPPATCH", bobInbox, nil, proppatchDefault(bobCalHome+"work/"))
	expect(t, r, http.StatusMultiStatus, "200 OK")
	expect(t, e.bob("PROPFIND", bobInbox, map[string]string{"Depth": "0"}, prop), http.StatusMultiStatus, bobCalHome+"work/")
	// New invitations go there.
	expect(t, e.as("PUT", calPath+"w.ics", putHdr, invite("dc-1", "Work", withBob)), http.StatusCreated)
	e.runJobs()
	expect(t, e.bob("GET", bobCalHome+"work/dc-1.ics", nil, ""), http.StatusOK, "SUMMARY:Work")
	// Removed: the usual one again.
	r = e.bob("PROPPATCH", bobInbox, nil, `<d:propertyupdate xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:remove><d:prop><c:schedule-default-calendar-URL/></d:prop></d:remove></d:propertyupdate>`)
	expect(t, r, http.StatusMultiStatus, "200 OK")
	expect(t, e.bob("PROPFIND", bobInbox, map[string]string{"Depth": "0"}, prop), http.StatusMultiStatus, bobCal)
}

// weekly is a weekly event of alice with bob (and an attendee outside),
// four times from 10 December 2026.
func weekly(uid string) string {
	return invite(uid, "Weekly", "RRULE:FREQ=WEEKLY;COUNT=4\r\n"+withBob+withFriend)
}

// TestServerMadeOverride: bob answers one occurrence; alice's copy gets an
// override for it that her programs keep, without rescheduling.
func TestServerMadeOverride(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "w.ics"
	expect(t, e.as("PUT", path, putHdr, weekly("ov-1")), http.StatusCreated)
	e.runJobs()
	stale := e.as("GET", path, nil, "")
	queued := len(e.queued())
	// Bob declines the second occurrence the way programs do: an override
	// in his copy.
	got := e.bob("GET", bobCal+"ov-1.ics", nil, "").body
	ov := "BEGIN:VEVENT\r\nUID:ov-1\r\nRECURRENCE-ID:20261217T090000Z\r\nDTSTAMP:20261101T000000Z\r\nDTSTART:20261217T090000Z\r\nDTEND:20261217T100000Z\r\nSUMMARY:Weekly\r\n" +
		"ORGANIZER;CN=Alice:mailto:alice@example.org\r\nATTENDEE;PARTSTAT=ACCEPTED:mailto:alice@example.org\r\nATTENDEE;CN=Bob;PARTSTAT=DECLINED:mailto:bob@example.org\r\nEND:VEVENT\r\n"
	expect(t, e.bob("PUT", bobCal+"ov-1.ics", putHdr, strings.Replace(got, "END:VCALENDAR", ov+"END:VCALENDAR", 1)), http.StatusNoContent)
	e.runJobs()
	org := e.as("GET", path, nil, "")
	body := unfold(org.body)
	mustContain(t, body, "RECURRENCE-ID:20261217T090000Z", "X-OWNPANEL-REPLY-OVERRIDE:1", "DURATION:PT3600S")
	if strings.Count(body, "PARTSTAT=DECLINED") != 1 || org.hdr.Get("Schedule-Tag") != stale.hdr.Get("Schedule-Tag") {
		t.Fatalf("alice's copy (tag %s, was %s):\n%s", org.hdr.Get("Schedule-Tag"), stale.hdr.Get("Schedule-Tag"), body)
	}
	if l := line(strings.Split(body, "BEGIN:VEVENT")[1], ":mailto:bob@example.org"); !strings.Contains(l, "NEEDS-ACTION") {
		t.Fatalf("the series' answer changed: %s", l)
	}
	if mine := e.bob("GET", bobCal+"ov-1.ics", nil, "").body; !strings.Contains(mine, "ORGANIZER;CN=Alice;SCHEDULE-STATUS=2.0") {
		t.Fatalf("bob's status:\n%s", mine)
	}

	// Alice's program writes what it read before the answer, with a new
	// description: the override stays, nobody is invited again.
	r := e.as("PUT", path, map[string]string{"Content-Type": icalType, "If-Schedule-Tag-Match": stale.hdr.Get("Schedule-Tag")},
		strings.Replace(stale.body, "SUMMARY:Weekly", "SUMMARY:Weekly\r\nDESCRIPTION:Agenda", 1))
	expect(t, r, http.StatusNoContent)
	body = unfold(e.as("GET", path, nil, "").body)
	mustContain(t, body, "RECURRENCE-ID:20261217T090000Z", "X-OWNPANEL-REPLY-OVERRIDE:1", "DESCRIPTION:Agenda")
	if strings.Contains(body, "SEQUENCE:1") || len(e.queued()) != queued {
		t.Fatalf("the stale write rescheduled (%d queued):\n%s", len(e.queued()), body)
	}
	e.runJobs()
	copy := unfold(e.bob("GET", bobCal+"ov-1.ics", nil, "").body)
	mustContain(t, copy, "DESCRIPTION:Agenda", "RECURRENCE-ID:20261217T090000Z")
	if strings.Contains(copy, "X-OWNPANEL") {
		t.Fatalf("the mark reached the copy:\n%s", copy)
	}
	if len(e.items(bob, bobPW, bobInbox)) != 1 {
		t.Error("a silent change was announced")
	}

	// A program sets the mark on an override of its own: dropped.
	cur := e.as("GET", path, nil, "").body
	own := "BEGIN:VEVENT\r\nUID:ov-1\r\nRECURRENCE-ID:20261224T090000Z\r\nDTSTAMP:20261101T000000Z\r\nDTSTART:20261224T090000Z\r\nDTEND:20261224T100000Z\r\nSUMMARY:Weekly\r\n" +
		"X-OWNPANEL-REPLY-OVERRIDE:1\r\nORGANIZER;CN=Alice:mailto:alice@example.org\r\nATTENDEE;PARTSTAT=ACCEPTED:mailto:alice@example.org\r\n" + withBob + withFriend + "END:VEVENT\r\n"
	expect(t, e.as("PUT", path, putHdr, strings.Replace(cur, "END:VCALENDAR", own+"END:VCALENDAR", 1)), http.StatusNoContent)
	body = unfold(e.as("GET", path, nil, "").body)
	if strings.Count(body, "X-OWNPANEL-REPLY-OVERRIDE") != 1 {
		t.Fatalf("a program's mark kept:\n%s", body)
	}

	// Alice moves the answered occurrence: the override becomes hers.
	cur = e.as("GET", path, nil, "").body
	moved := strings.Replace(cur, "DTSTART:20261217T090000Z", "DTSTART:20261217T140000Z", 1)
	expect(t, e.as("PUT", path, putHdr, moved), http.StatusNoContent)
	body = unfold(e.as("GET", path, nil, "").body)
	if strings.Contains(body, "X-OWNPANEL-REPLY-OVERRIDE") || !strings.Contains(body, "DTSTART:20261217T140000Z") {
		t.Fatalf("moved override:\n%s", body)
	}
}

// TestServerMadeOverrideGone: a marked override is not put back when the
// organiser takes its occurrence out.
func TestServerMadeOverrideGone(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "g.ics"
	expect(t, e.as("PUT", path, putHdr, weekly("og-1")), http.StatusCreated)
	e.runJobs()
	stale := e.as("GET", path, nil, "").body
	got := e.bob("GET", bobCal+"og-1.ics", nil, "").body
	// Bob takes the second occurrence out of his copy: declined.
	expect(t, e.bob("PUT", bobCal+"og-1.ics", putHdr, strings.Replace(got, "RRULE:FREQ=WEEKLY;COUNT=4", "RRULE:FREQ=WEEKLY;COUNT=4\r\nEXDATE:20261217T090000Z", 1)), http.StatusNoContent)
	e.runJobs()
	mustContain(t, unfold(e.as("GET", path, nil, "").body), "X-OWNPANEL-REPLY-OVERRIDE:1", "RECURRENCE-ID:20261217T090000Z")
	// Alice cancels that occurrence from what she read before.
	expect(t, e.as("PUT", path, putHdr, strings.Replace(stale, "RRULE:FREQ=WEEKLY;COUNT=4", "RRULE:FREQ=WEEKLY;COUNT=4\r\nEXDATE:20261217T090000Z", 1)), http.StatusNoContent)
	if body := e.as("GET", path, nil, "").body; strings.Contains(body, "RECURRENCE-ID") {
		t.Fatalf("override put back for an occurrence that is gone:\n%s", body)
	}
}
