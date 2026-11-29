package dav

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/deliver"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Scheduling (G5a): invitations and replies by mail, free/busy, finding
// attendees.

const (
	office   = "office@example.org"
	friend   = "friend@remote.test"
	outCal   = "/dav/calendars/alice@example.org/~outbox/"
	icalType = "text/calendar; charset=utf-8"
)

var putHdr = map[string]string{"Content-Type": icalType}

// schedEnv is newEnv with a DKIM key for example.org and a shared mailbox
// office@ that bob may change and send on behalf of.
func schedEnv(t *testing.T, change func(*config.Config)) *env {
	t.Helper()
	e := newEnv(t)
	key, _ := mailtest.DKIMKey(t)
	cfg := *e.cfg
	cfg.Domains = slices.Clone(cfg.Domains)
	cfg.Domains[0].DKIM = []config.DKIMKey{{Selector: "s1", PrivateKeyPEM: key, Active: true}}
	cfg.Mailboxes = append(slices.Clone(cfg.Mailboxes), config.Mailbox{StorageID: mailtest.ID('9'), Address: office, Kind: config.KindShared,
		DisplayName: "Office", Grants: []config.Grant{{StorageID: mailtest.ID('b'), Rights: []string{config.RightWrite, config.RightSendOnBehalf}}}})
	if change != nil {
		change(&cfg)
	}
	if err := e.srv.Load(context.Background(), &cfg); err != nil {
		t.Fatal(err)
	}
	e.cfg = &cfg
	return e
}

func invite(uid, summary, extra string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VEVENT\r\nUID:" + uid +
		"\r\nDTSTAMP:20261101T000000Z\r\nDTSTART:20261210T090000Z\r\nDTEND:20261210T100000Z\r\nSUMMARY:" + summary +
		"\r\nORGANIZER;CN=Alice:mailto:alice@example.org\r\nATTENDEE;PARTSTAT=ACCEPTED:mailto:alice@example.org\r\n" + extra +
		"END:VEVENT\r\nEND:VCALENDAR\r\n"
}

const (
	withBob    = "ATTENDEE;CN=Bob;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:bob@example.org\r\n"
	withFriend = "ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:friend@remote.test\r\n"
)

type queued struct {
	to   []string
	data string
}

// queued lists the messages waiting to go outside, oldest first.
func (e *env) queued() []queued {
	e.t.Helper()
	st := e.srv.Store()
	list, err := st.QueueDue(context.Background(), time.Now().Add(24*time.Hour), 1000)
	if err != nil {
		e.t.Fatal(err)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Created.Before(list[j].Created) || list[i].Created.Equal(list[j].Created) && list[i].ID < list[j].ID
	})
	var out []queued
	for _, m := range list {
		b, err := os.ReadFile(filepath.Join(st.QueueDir(), m.File))
		if err != nil {
			e.t.Fatal(err)
		}
		q := queued{data: string(b)}
		for _, r := range m.Rcpts {
			q.to = append(q.to, r.Address)
		}
		out = append(out, q)
	}
	return out
}

// inbox reads the messages in a mailbox's INBOX.
func (e *env) inbox(id byte) []string {
	e.t.Helper()
	st := e.srv.Store()
	_, msgs, err := st.Select(context.Background(), mailtest.ID(id), storage.Inbox)
	if err != nil {
		return nil
	}
	var out []string
	for _, m := range msgs {
		f, err := st.Open(m)
		if err != nil {
			e.t.Fatal(err)
		}
		b, _ := io.ReadAll(f)
		f.Close()
		out = append(out, string(b))
	}
	return out
}

func mustContain(t *testing.T, s string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(s, w) {
			t.Fatalf("lacks %q:\n%s", w, s)
		}
	}
}

// unfold joins folded iCalendar lines.
func unfold(s string) string { return strings.ReplaceAll(s, "\r\n ", "") }

func TestSchedulingAnnounced(t *testing.T) {
	e := schedEnv(t, nil)
	r := e.do(http.MethodOptions, "/dav/", "", "", nil, "")
	if !strings.Contains(r.hdr.Get("DAV"), "calendar-auto-schedule") {
		t.Fatalf("DAV header %q", r.hdr.Get("DAV"))
	}
	r = e.as("PROPFIND", "/dav/principals/alice@example.org/", map[string]string{"Depth": "0"},
		`<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><c:schedule-inbox-URL/><c:schedule-outbox-URL/></d:prop></d:propfind>`)
	expect(t, r, http.StatusMultiStatus, "/dav/calendars/alice@example.org/~inbox/", "/dav/calendars/alice@example.org/~outbox/")
	r = e.as("PROPFIND", "/dav/calendars/alice@example.org/", map[string]string{"Depth": "1"},
		`<d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/><d:current-user-privilege-set/></d:prop></d:propfind>`)
	expect(t, r, http.StatusMultiStatus, "schedule-inbox", "schedule-outbox", "schedule-send")
	r = e.as("REPORT", "/dav/calendars/alice@example.org/~inbox/", nil, syncBody(""))
	expect(t, r, http.StatusMultiStatus, "urn:ownpanel:sync:")
	expect(t, e.as("PUT", "/dav/calendars/alice@example.org/~inbox/x.ics", putHdr, invite("x", "X", "")), http.StatusForbidden)
	expect(t, e.as("MKCALENDAR", "/dav/calendars/alice@example.org/~mine/", nil, ""), http.StatusForbidden)
}

func TestOrganizerInvites(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "plan.ics"
	r := e.as("PUT", path, putHdr, invite("plan-1", "Planning", withBob+withFriend))
	expect(t, r, http.StatusCreated)
	if r.hdr.Get("ETag") != "" || r.hdr.Get("Schedule-Tag") == "" {
		t.Fatalf("changed by the server: ETag %q, Schedule-Tag %q", r.hdr.Get("ETag"), r.hdr.Get("Schedule-Tag"))
	}
	q := e.queued()
	if len(q) != 1 || !slices.Equal(q[0].to, []string{friend}) {
		t.Fatalf("queued %+v", q)
	}
	mustContain(t, q[0].data, "DKIM-Signature: ", "From: \"Alice Example\" <alice@example.org>\r\n", "Subject: Invitation: Planning\r\n",
		"Content-Type: text/calendar; charset=utf-8; method=REQUEST\r\n", "Received: from [192.0.2.10] (authenticated)")
	// Bob is inside the organisation: his copy, no mail (G5b).
	if in := e.inbox('b'); len(in) != 0 {
		t.Fatalf("bob's inbox %d", len(in))
	}
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"plan-1.ics", nil, ""), http.StatusOK, "SUMMARY:Planning")
	got := e.as("GET", path, nil, "")
	stored := unfold(got.body)
	mustContain(t, stored, "SCHEDULE-STATUS=1.1:mailto:friend@remote.test", "SCHEDULE-STATUS=1.2:mailto:bob@example.org")
	tag := r.hdr.Get("Schedule-Tag")

	// Stored again as fetched: nothing to send, the data stays, ETag given.
	r = e.as("PUT", path, map[string]string{"Content-Type": icalType, "If-Schedule-Tag-Match": tag}, got.body)
	expect(t, r, http.StatusNoContent)
	if r.hdr.Get("ETag") == "" || len(e.queued()) != 1 {
		t.Fatalf("unchanged PUT: ETag %q, %d queued", r.hdr.Get("ETag"), len(e.queued()))
	}
	// A Schedule-Tag that is not the current one.
	expect(t, e.as("PUT", path, map[string]string{"Content-Type": icalType, "If-Schedule-Tag-Match": `"s0-0-0"`}, got.body), http.StatusPreconditionFailed)

	// A new time: everybody again, SEQUENCE raised.
	moved := strings.Replace(got.body, "DTSTART:20261210T090000Z", "DTSTART:20261210T080000Z", 1)
	r = e.as("PUT", path, putHdr, moved)
	expect(t, r, http.StatusNoContent)
	q = e.queued()
	if len(q) != 2 || !strings.Contains(q[1].data, "Subject: Updated invitation: Planning") {
		t.Fatalf("queued %d", len(q))
	}
	mustContain(t, e.as("GET", path, nil, "").body, "SEQUENCE:1")
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"plan-1.ics", nil, ""), http.StatusOK, "DTSTART:20261210T080000Z", "SEQUENCE:1")

	// The event deleted: CANCEL to both.
	expect(t, e.as("DELETE", path, nil, ""), http.StatusNoContent)
	q = e.queued()
	if len(q) != 3 {
		t.Fatalf("queued %d", len(q))
	}
	mustContain(t, q[2].data, "method=CANCEL", "Subject: Cancelled: Planning")
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"plan-1.ics", nil, ""), http.StatusOK, "STATUS:CANCELLED")
	// Instead of invitations by mail, notices without a calendar part
	// (G5b-1b): the invitation, the new time, the cancellation.
	in := e.inbox('b')
	if len(in) != 3 {
		t.Fatalf("bob's inbox %d", len(in))
	}
	for i, subj := range []string{"Subject: Invitation: Planning", "Subject: Updated invitation: Planning", "Subject: Cancelled: Planning"} {
		mustContain(t, in[i], subj, "Auto-Submitted: auto-generated")
		if strings.Contains(in[i], "text/calendar") {
			t.Fatalf("notice with a calendar part:\n%s", in[i])
		}
	}
}

func TestMoveAndBulkDeleteSendNothing(t *testing.T) {
	e := schedEnv(t, nil)
	data := invite("move-1", "Moving", withFriend)
	expect(t, e.as("PUT", calPath+"m.ics", putHdr, data), http.StatusCreated)
	expect(t, e.as("MKCALENDAR", "/dav/calendars/alice@example.org/work/", nil, ""), http.StatusCreated)
	// The program moves it: PUT in the new calendar, DELETE in the old one.
	expect(t, e.as("PUT", "/dav/calendars/alice@example.org/work/m.ics", putHdr, data), http.StatusCreated)
	expect(t, e.as("DELETE", calPath+"m.ics", nil, ""), http.StatusNoContent)
	if q := e.queued(); len(q) != 1 {
		t.Fatalf("moving sent mail: %d queued", len(q))
	}
	// Deleting the whole calendar never sends.
	expect(t, e.as("DELETE", "/dav/calendars/alice@example.org/work/", nil, ""), http.StatusNoContent)
	if q := e.queued(); len(q) != 1 {
		t.Fatalf("deleting a calendar sent mail: %d queued", len(q))
	}
	// Nor does an import.
	c, err := e.srv.Store().DAVCollection(context.Background(), mailtest.ID('a'), "calendar", "calendar")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Import(context.Background(), e.srv.Store(), c, []byte(invite("imp-1", "Imported", withFriend))); err != nil {
		t.Fatal(err)
	}
	if q := e.queued(); len(q) != 1 {
		t.Fatalf("an import sent mail: %d queued", len(q))
	}
}

func TestShareHolderSchedulesNothing(t *testing.T) {
	e := schedEnv(t, nil)
	e.share(map[byte]string{'b': storage.ShareReadWrite})
	path := e.receivedPath('b', bobCalHome) + "s.ics"
	r := e.bob("PUT", path, putHdr, invite("share-1", "Shared", withFriend))
	expect(t, r, http.StatusCreated)
	if q := e.queued(); len(q) != 0 {
		t.Fatalf("a share holder sent in the owner's name: %d", len(q))
	}
	got := e.as("GET", calPath+"s.ics", nil, "").body
	mustContain(t, unfold(got), "SCHEDULE-STATUS=5.3;X-OWNPANEL-NOT-INVITED=TRUE:mailto:friend@remote.test")
	// The owner's next change asks everybody again, but not the attendee
	// the share holder added: never invited by the owner.
	expect(t, e.as("PUT", calPath+"s.ics", putHdr, strings.Replace(got, "SUMMARY:Shared", "SUMMARY:Shared, moved", 1)), http.StatusNoContent)
	if q := e.queued(); len(q) != 0 {
		t.Fatalf("the owner's change mailed someone a share holder added: %d", len(q))
	}
	// The program cannot set the mark itself: an attendee the owner adds
	// with it is invited.
	ev := invite("share-2", "Own", strings.Replace(withFriend, "ATTENDEE;", "ATTENDEE;X-OWNPANEL-NOT-INVITED=TRUE;", 1))
	expect(t, e.as("PUT", calPath+"own.ics", putHdr, ev), http.StatusCreated)
	if q := e.queued(); len(q) != 1 {
		t.Fatalf("a mark set by the program kept an invitation back: %d", len(q))
	}
	if strings.Contains(e.as("GET", calPath+"own.ics", nil, "").body, "NOT-INVITED") {
		t.Error("the program's mark was stored")
	}
}

func TestFailedChangesNotCounted(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "c.ics"
	for i := 0; i < 10; i++ {
		r := e.as("PUT", path, map[string]string{"Content-Type": icalType, "If-Match": `"bogus"`}, invite("cnt-1", "Counted", withFriend))
		expect(t, r, http.StatusPreconditionFailed)
	}
	expect(t, e.as("PUT", path, putHdr, invite("cnt-1", "Counted", withFriend)), http.StatusCreated)
	if q := e.queued(); len(q) != 1 {
		t.Fatalf("failed changes counted: %d queued", len(q))
	}
	// A full table makes room instead of refusing.
	old := maxChangeKeys
	maxChangeKeys = 2
	defer func() { maxChangeKeys = old }()
	for i := 0; i < 4; i++ {
		expect(t, e.as("PUT", calPath+fmt.Sprintf("k%d.ics", i), putHdr, invite(fmt.Sprintf("key-%d", i), "Many", withFriend)), http.StatusCreated)
	}
	if q := e.queued(); len(q) != 5 {
		t.Fatalf("a full table refused: %d queued", len(q))
	}
}

func TestStalePutKeepsReplies(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "stale.ics"
	expect(t, e.as("PUT", path, putHdr, invite("plan-2", "Planning", withFriend)), http.StatusCreated)
	read := e.as("GET", path, nil, "")
	tag := read.hdr.Get("Schedule-Tag")
	dl := deliver.New(deliver.Options{Store: e.srv.Store()})
	m, _ := e.srv.Directory().Mailbox(alice)
	msg := replyMail(friend, friend, "ACCEPTED", 0, stampAgo(time.Hour))
	if err := dl.Deliver(context.Background(), &deliver.Message{Dir: e.srv.Directory(), Size: int64(len(msg)), FromAligned: true,
		Open: func() (io.Reader, error) { return strings.NewReader(msg), nil }}, deliver.Recipient{Mailbox: m, Rcpt: alice}); err != nil {
		t.Fatal(err)
	}
	// The program writes what it read before the reply, with a description
	// added; its Schedule-Tag still matches.
	r := e.as("PUT", path, map[string]string{"Content-Type": icalType, "If-Schedule-Tag-Match": tag},
		strings.Replace(read.body, "SUMMARY:Planning", "SUMMARY:Planning\r\nDESCRIPTION:Agenda", 1))
	expect(t, r, http.StatusNoContent)
	if r.hdr.Get("ETag") != "" {
		t.Error("ETag although the server merged")
	}
	got := unfold(e.as("GET", path, nil, "").body)
	mustContain(t, got, "PARTSTAT=ACCEPTED;RSVP=TRUE;SCHEDULE-STATUS=2.0;X-OWNPANEL-REPLY-STAMP=", "DESCRIPTION:Agenda")
}

func TestGroupAddresses(t *testing.T) {
	e := schedEnv(t, func(c *config.Config) {
		c.Aliases = append(slices.Clone(c.Aliases), config.Alias{Address: "secret@example.org", Targets: []string{alice}, HideFromDirectory: true})
	})
	// Invited through the group team@ (alice and bob) listed first: the
	// answer comes from alice's own address, not the group's.
	ev := strings.Replace(outsideInvitation("ACCEPTED", ""), "ATTENDEE;PARTSTAT=ACCEPTED:mailto:alice@example.org",
		"ATTENDEE;PARTSTAT=ACCEPTED:mailto:team@example.org\r\nATTENDEE;PARTSTAT=ACCEPTED:mailto:alice@example.org", 1)
	expect(t, e.as("PUT", calPath+"g.ics", putHdr, ev), http.StatusCreated)
	q := e.queued()
	if len(q) != 1 || !strings.Contains(q[0].data, "From: \"Alice Example\" <alice@example.org>") {
		t.Fatalf("queued %+v", q)
	}
	// Only invited through the group: not alice's own invitation.
	only := strings.Replace(outsideInvitation("ACCEPTED", ""), "mailto:alice@example.org", "mailto:team@example.org", 1)
	expect(t, e.as("PUT", calPath+"g2.ics", putHdr, strings.Replace(only, "UID:theirs-1", "UID:theirs-2", 1)), http.StatusCreated)
	// The group as organiser: nobody is mailed in its name.
	org := strings.Replace(invite("grp-1", "Team", withFriend), "ORGANIZER;CN=Alice:mailto:alice@example.org", "ORGANIZER:mailto:team@example.org", 1)
	expect(t, e.as("PUT", calPath+"g3.ics", putHdr, org), http.StatusCreated)
	if q := e.queued(); len(q) != 1 {
		t.Fatalf("sent as or for a group: %d queued", len(q))
	}
	// Nor may alice ask for busy times as the group.
	expect(t, e.as("POST", outCal, map[string]string{"Content-Type": icalType}, freeBusyRequest("team@example.org", bob)), http.StatusForbidden, "originator-allowed")
	// The hidden alias leads to alice but cannot be found.
	body := `<d:principal-property-search xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" test="anyof">` +
		`<d:property-search><d:prop><c:calendar-user-address-set/></d:prop><d:match match-type="starts-with">%s</d:match></d:property-search>` +
		`<d:prop><c:calendar-user-address-set/></d:prop></d:principal-property-search>`
	r := e.do("REPORT", "/dav/principals/", bob, bobPW, map[string]string{"Depth": "0"}, fmt.Sprintf(body, "secret"))
	if strings.Contains(r.body, "alice@") {
		t.Fatalf("found by a hidden alias:\n%s", r.body)
	}
	r = e.do("REPORT", "/dav/principals/", bob, bobPW, map[string]string{"Depth": "0"}, fmt.Sprintf(body, "ali"))
	if !strings.Contains(r.body, "mailto:alice@example.org") || strings.Contains(r.body, "secret@") || strings.Contains(r.body, "team@") {
		t.Fatalf("search result:\n%s", r.body)
	}
}

func TestFreeBusyLimits(t *testing.T) {
	e := schedEnv(t, nil)
	fb := map[string]string{"Content-Type": icalType}
	// Bob declined one event and has not answered another.
	decl := outsideInvitation("DECLINED", "")
	decl = strings.ReplaceAll(decl, "alice@example.org", bob)
	expect(t, e.bob("PUT", bobCalHome+"calendar/d.ics", putHdr, decl), http.StatusCreated)
	open := strings.Replace(strings.ReplaceAll(outsideInvitation("NEEDS-ACTION", ""), "alice@example.org", bob), "UID:theirs-1", "UID:theirs-3", 1)
	open = strings.Replace(strings.Replace(open, "T090000Z", "T140000Z", 1), "T100000Z", "T150000Z", 1)
	expect(t, e.bob("PUT", bobCalHome+"calendar/o.ics", putHdr, open), http.StatusCreated)
	r := e.as("POST", outCal, fb, freeBusyRequest(alice, bob, "Bob@Example.org", bob))
	expect(t, r, http.StatusOK)
	if n := strings.Count(r.body, "<c:response>"); n != 1 {
		t.Fatalf("%d answers for one person", n)
	}
	if strings.Contains(r.body, "FBTYPE=BUSY:20261210T090000Z") || !strings.Contains(r.body, "FBTYPE=BUSY-TENTATIVE:20261210T140000Z/20261210T150000Z") {
		t.Fatalf("declined or unanswered events:\n%s", r.body)
	}
	// Questions are limited per mailbox.
	n := 1
	for ; n <= PostLimit; n++ {
		r = e.as("POST", outCal, fb, freeBusyRequest(alice, bob))
		if r.code == http.StatusTooManyRequests {
			break
		}
	}
	if n != PostLimit {
		t.Fatalf("limited after %d questions", n)
	}
}

func TestTeamCalendarOnBehalf(t *testing.T) {
	e := schedEnv(t, nil)
	team := bobCalHome + TeamName(mailtest.ID('9'), "calendar") + "/"
	ev := strings.ReplaceAll(invite("team-1", "Team day", withFriend), "alice@example.org", office)
	expect(t, e.bob("PUT", team+"t.ics", putHdr, ev), http.StatusCreated)
	q := e.queued()
	if len(q) != 1 {
		t.Fatalf("queued %d", len(q))
	}
	mustContain(t, q[0].data, "From: \"Office\" <office@example.org>\r\n", "Sender: <bob@example.org>\r\n")
}

func outsideInvitation(partstat, extra string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VEVENT\r\nUID:theirs-1\r\nDTSTAMP:20261101T000000Z\r\n" +
		"DTSTART:20261210T090000Z\r\nDTEND:20261210T100000Z\r\nSUMMARY:Their meeting\r\nSEQUENCE:1\r\n" +
		"ORGANIZER;CN=Friend:mailto:friend@remote.test\r\nATTENDEE;PARTSTAT=" + partstat + ":mailto:alice@example.org\r\n" + extra +
		"END:VEVENT\r\nEND:VCALENDAR\r\n"
}

func TestAttendeeReplies(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "theirs.ics"
	// Stored as it came (the program offers to answer): nothing sent.
	r := e.as("PUT", path, putHdr, outsideInvitation("NEEDS-ACTION", ""))
	expect(t, r, http.StatusCreated)
	if r.hdr.Get("ETag") == "" || len(e.queued()) != 0 {
		t.Fatal("an unanswered invitation sent mail or was changed")
	}
	expect(t, e.as("PUT", path, putHdr, outsideInvitation("ACCEPTED", "")), http.StatusNoContent)
	q := e.queued()
	if len(q) != 1 || !slices.Equal(q[0].to, []string{friend}) {
		t.Fatalf("queued %+v", q)
	}
	mustContain(t, q[0].data, "method=REPLY", "Subject: Accepted: Their meeting", "From: \"Alice Example\" <alice@example.org>")
	expect(t, e.as("DELETE", path, nil, ""), http.StatusNoContent)
	q = e.queued()
	if len(q) != 2 || !strings.Contains(q[1].data, "Subject: Declined: Their meeting") {
		t.Fatalf("delete: %d queued", len(q))
	}
	// A cancelled event deleted: no reply.
	expect(t, e.as("PUT", path, putHdr, outsideInvitation("ACCEPTED", "STATUS:CANCELLED\r\n")), http.StatusCreated)
	n := len(e.queued())
	expect(t, e.as("DELETE", path, nil, ""), http.StatusNoContent)
	if len(e.queued()) != n {
		t.Fatal("declined a cancelled event")
	}
}

func replyMail(from, attendee, partstat string, seq int, stamp string) string {
	cal := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//other//EN\r\nMETHOD:REPLY\r\nBEGIN:VEVENT\r\nUID:plan-2\r\nDTSTAMP:" + stamp +
		fmt.Sprintf("\r\nSEQUENCE:%d\r\n", seq) + "ORGANIZER:mailto:alice@example.org\r\nATTENDEE;PARTSTAT=" + partstat + ":mailto:" + attendee +
		"\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	return "From: " + from + "\r\nTo: alice@example.org\r\nSubject: Accepted\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/alternative; boundary=b1\r\n\r\n--b1\r\nContent-Type: text/plain\r\n\r\nYes.\r\n" +
		"--b1\r\nContent-Type: text/calendar; method=REPLY; charset=utf-8\r\n\r\n" + cal + "--b1--\r\n"
}

func stampAgo(d time.Duration) string { return time.Now().Add(-d).UTC().Format("20060102T150405Z") }

func TestIncomingReply(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "plan2.ics"
	expect(t, e.as("PUT", path, putHdr, invite("plan-2", "Planning", withBob+withFriend)), http.StatusCreated)
	tagOf := func() string {
		r := e.as("PROPFIND", path, map[string]string{"Depth": "0"},
			`<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><c:schedule-tag/><d:getetag/></d:prop></d:propfind>`)
		ms := parseMS(t, r)
		return mustProp(t, ms.get(path), "schedule-tag")
	}
	tag := tagOf()
	dl := deliver.New(deliver.Options{Store: e.srv.Store()})
	m, _ := e.srv.Directory().Mailbox(alice)
	deliverIt := func(msg string, aligned bool) {
		t.Helper()
		err := dl.Deliver(context.Background(), &deliver.Message{Dir: e.srv.Directory(), Size: int64(len(msg)), EnvelopeFrom: friend, FromAligned: aligned,
			Open: func() (io.Reader, error) { return strings.NewReader(msg), nil }}, deliver.Recipient{Mailbox: m, Rcpt: alice})
		if err != nil {
			t.Fatal(err)
		}
	}
	partstat := func() string {
		s := unfold(e.as("GET", path, nil, "").body)
		for _, l := range strings.Split(s, "\r\n") {
			if strings.HasSuffix(l, ":mailto:friend@remote.test") {
				return l
			}
		}
		return ""
	}
	// Not From-aligned: changes nothing, but is delivered.
	deliverIt(replyMail(friend, friend, "ACCEPTED", 0, stampAgo(48*time.Hour)), false)
	if strings.Contains(partstat(), "ACCEPTED") {
		t.Fatal("an unaligned reply changed the event")
	}
	// From someone else than the attendee in it (forged).
	deliverIt(replyMail("eve@remote.test", friend, "ACCEPTED", 0, stampAgo(48*time.Hour)), true)
	if strings.Contains(partstat(), "ACCEPTED") {
		t.Fatal("a forged reply changed the event")
	}
	deliverIt(replyMail(friend, friend, "ACCEPTED", 0, stampAgo(48*time.Hour)), true)
	if l := partstat(); !strings.Contains(l, "PARTSTAT=ACCEPTED") || !strings.Contains(l, "SCHEDULE-STATUS=2.0") {
		t.Fatalf("reply not applied: %s", l)
	}
	if got := tagOf(); got != tag {
		t.Errorf("a reply changed the Schedule-Tag: %s, was %s", got, tag)
	}
	// An older reply after it changes nothing.
	deliverIt(replyMail(friend, friend, "DECLINED", 0, stampAgo(72*time.Hour)), true)
	if !strings.Contains(partstat(), "PARTSTAT=ACCEPTED") {
		t.Fatal("an older reply was applied")
	}
	if n := len(e.inbox('a')); n != 4 {
		t.Errorf("alice got %d messages, want all 4 delivered", n)
	}
	// Bob answers in his copy: straight into alice's (G5b).
	e.runJobs()
	copy := e.bob("GET", bobCal+"plan-2.ics", nil, "").body
	r := e.bob("PUT", bobCal+"plan-2.ics", putHdr, strings.Replace(copy, "CN=Bob;PARTSTAT=NEEDS-ACTION", "CN=Bob;PARTSTAT=TENTATIVE", 1))
	expect(t, r, http.StatusNoContent)
	e.runJobs()
	s := unfold(e.as("GET", path, nil, "").body)
	if !strings.Contains(s, "PARTSTAT=TENTATIVE") {
		t.Fatalf("bob's reply not applied:\n%s", s)
	}
}

func TestSchedulingLimits(t *testing.T) {
	e := schedEnv(t, func(c *config.Config) { c.Mailboxes[0].SendPerHour = 3 })
	var many strings.Builder
	for i := 0; i <= 100; i++ {
		fmt.Fprintf(&many, "ATTENDEE:mailto:p%d@remote.test\r\n", i)
	}
	expect(t, e.as("PUT", calPath+"big.ics", putHdr, invite("big-1", "Big", many.String())), http.StatusForbidden, "max-attendees-per-instance")

	// The sending limit: stored, with 5.1 on the attendees not reached.
	for i := 0; i < 4; i++ {
		r := e.as("PUT", calPath+fmt.Sprintf("l%d.ics", i), putHdr, invite(fmt.Sprintf("lim-%d", i), "Limited", withFriend))
		expect(t, r, http.StatusCreated)
	}
	if q := e.queued(); len(q) != 3 {
		t.Fatalf("queued %d, want 3", len(q))
	}
	mustContain(t, unfold(e.as("GET", calPath+"l3.ics", nil, "").body), "SCHEDULE-STATUS=5.1:mailto:friend@remote.test")
}

func TestChangesPerEventLimited(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "busy.ics"
	for i := 0; i < 6; i++ {
		body := invite("chg-1", fmt.Sprintf("Version %d", i), withFriend)
		r := e.as("PUT", path, putHdr, body)
		if r.code != http.StatusCreated && r.code != http.StatusNoContent {
			t.Fatalf("PUT %d: %d", i, r.code)
		}
	}
	if q := e.queued(); len(q) != 5 {
		t.Fatalf("queued %d, want 5", len(q))
	}
	mustContain(t, unfold(e.as("GET", path, nil, "").body), "SCHEDULE-STATUS=5.1:mailto:friend@remote.test")
}

func freeBusyRequest(organizer string, attendees ...string) string {
	var b strings.Builder
	b.WriteString("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nMETHOD:REQUEST\r\nBEGIN:VFREEBUSY\r\nUID:fb-1\r\nDTSTAMP:20261201T000000Z\r\n" +
		"DTSTART:20261210T000000Z\r\nDTEND:20261211T000000Z\r\nORGANIZER:mailto:" + organizer + "\r\n")
	for _, a := range attendees {
		b.WriteString("ATTENDEE:mailto:" + a + "\r\n")
	}
	b.WriteString("END:VFREEBUSY\r\nEND:VCALENDAR\r\n")
	return b.String()
}

// fbResponse splits a schedule-response by recipient.
func fbResponse(t *testing.T, body string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, part := range strings.Split(body, "<c:response>")[1:] {
		i := strings.Index(part, "mailto:")
		j := strings.Index(part[i:], "<")
		out[part[i+7:i+j]] = part
	}
	return out
}

func TestFreeBusy(t *testing.T) {
	e := schedEnv(t, nil)
	// Bob is busy with something private.
	expect(t, e.bob("PUT", bobCalHome+"calendar/secret.ics", putHdr,
		strings.Replace(strings.Replace(event("bob-1", ""), "20250310T09", "20261210T09", 1), "20250310T10", "20261210T10", 1)), http.StatusCreated)
	expect(t, e.bob("PUT", bobCalHome+"calendar/free.ics", putHdr,
		strings.Replace(strings.Replace(event("bob-2", "TRANSP:TRANSPARENT\r\n"), "20250310T09", "20261210T13", 1), "20250310T10", "20261210T14", 1)), http.StatusCreated)
	fb := map[string]string{"Content-Type": icalType}
	r := e.as("POST", outCal, fb, freeBusyRequest(alice, bob, carol, dave, friend))
	expect(t, r, http.StatusOK, "schedule-response")
	got := fbResponse(t, r.body)
	mustContain(t, got[bob], "2.0;Success", "FREEBUSY;FBTYPE=BUSY:20261210T090000Z/20261210T100000Z", "METHOD:REPLY")
	if strings.Contains(got[bob], "Meeting") || strings.Contains(got[bob], "20261210T130000Z/") {
		t.Errorf("bob's answer shows too much:\n%s", got[bob])
	}
	mustContain(t, got[carol], "2.0;Success")
	mustContain(t, got[dave], "3.7")
	mustContain(t, got[friend], "3.7")
	// Bob turns it off.
	if err := e.srv.Store().SetFreeBusyHidden(context.Background(), mailtest.ID('b'), true); err != nil {
		t.Fatal(err)
	}
	r = e.as("POST", outCal, fb, freeBusyRequest(alice, bob))
	mustContain(t, fbResponse(t, r.body)[bob], "3.8")
	if strings.Contains(r.body, "FREEBUSY;") {
		t.Fatal("hidden busy times shown")
	}
	// Dave, of another organisation, asks alice.
	r = e.do("POST", "/dav/calendars/dave@other.test/~outbox/", dave, davePW, fb, freeBusyRequest(dave, alice))
	mustContain(t, fbResponse(t, r.body)[alice], "3.7")
	// Someone else as the organiser.
	expect(t, e.as("POST", outCal, fb, freeBusyRequest(bob, carol)), http.StatusForbidden, "originator-allowed")
	many := make([]string, 101)
	for i := range many {
		many[i] = fmt.Sprintf("p%d@example.org", i)
	}
	expect(t, e.as("POST", outCal, fb, freeBusyRequest(alice, many...)), http.StatusForbidden)
	expect(t, e.as("POST", calPath, fb, freeBusyRequest(alice, bob)), http.StatusMethodNotAllowed)

	// free-busy-query on a calendar alice may read (bob's, shared with her).
	ctx := context.Background()
	c, err := e.srv.Store().DAVCollection(ctx, mailtest.ID('b'), "calendar", "calendar")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.srv.Store().SetDAVShares(ctx, mailtest.ID('b'), c.ID, []storage.DAVShareSpec{{Receiver: mailtest.ID('a'), Access: storage.ShareRead}}, nil); err != nil {
		t.Fatal(err)
	}
	shared := e.receivedPath('a', "/dav/calendars/alice@example.org/")
	r = e.as("REPORT", shared, nil, `<c:free-busy-query xmlns:c="urn:ietf:params:xml:ns:caldav"><c:time-range start="20261201T000000Z" end="20261231T000000Z"/></c:free-busy-query>`)
	expect(t, r, http.StatusOK, "BEGIN:VFREEBUSY", "FREEBUSY;FBTYPE=BUSY:20261210T090000Z/20261210T100000Z")
	if strings.Contains(r.body, "Meeting") {
		t.Error("free-busy-query shows the title")
	}
}

func TestPrincipalSearch(t *testing.T) {
	e := schedEnv(t, nil)
	body := `<d:principal-property-search xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" test="anyof">` +
		`<d:property-search><d:prop><d:displayname/></d:prop><d:match match-type="starts-with">%s</d:match></d:property-search>` +
		`<d:property-search><d:prop><c:calendar-user-address-set/></d:prop><d:match match-type="starts-with">%s</d:match></d:property-search>` +
		`<d:prop><d:displayname/><c:calendar-user-address-set/><c:calendar-home-set/></d:prop></d:principal-property-search>`
	r := e.as("REPORT", "/dav/principals/", map[string]string{"Depth": "0"}, fmt.Sprintf(body, "car", "car"))
	expect(t, r, http.StatusMultiStatus, "/dav/principals/carol@example.de/", "mailto:carol@example.de", "Carol")
	if strings.Contains(r.body, "/dav/calendars/carol") {
		t.Error("another person's home shown")
	}
	r = e.as("REPORT", "/dav/principals/", map[string]string{"Depth": "0"}, fmt.Sprintf(body, "dave", "dave"))
	if strings.Contains(r.body, "dave@") {
		t.Errorf("someone of another organisation found:\n%s", r.body)
	}
	r = e.as("REPORT", "/dav/principals/alice@example.org/", nil, `<d:principal-search-property-set xmlns:d="DAV:"/>`)
	expect(t, r, http.StatusOK, "displayname", "calendar-user-address-set")
}
