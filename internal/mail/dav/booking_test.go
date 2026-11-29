package dav

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
)

// Rooms and equipment (G5b-2): invitations from the organisation book a
// resource at once, under its booking policy.

const (
	room       = "room@example.org"
	carolCal   = "/dav/calendars/carol@example.de/calendar/"
	officeHome = "/dav/calendars/bob@example.org/"
)

// bookNow is the clock of the booking tests.
var bookNow = time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)

// roomEnv is schedEnv with room@example.org, a room bob may approve
// (Write) and carol may see (Read), under policy p.
func roomEnv(t *testing.T, p *config.BookingPolicy, change func(*config.Config)) *env {
	t.Helper()
	e := schedEnv(t, func(c *config.Config) {
		c.Mailboxes = append(c.Mailboxes, config.Mailbox{StorageID: mailtest.ID('8'), Address: room, Kind: config.KindResource, DisplayName: "Room Alpha",
			Grants: []config.Grant{
				{StorageID: mailtest.ID('b'), Rights: []string{config.RightWrite}},
				{StorageID: mailtest.ID('c'), Rights: []string{config.RightRead}},
			}, Booking: p})
		if change != nil {
			change(c)
		}
	})
	now := func() time.Time { return bookNow }
	e.h.opts.Now = now
	e.h.jobs.Now = now
	return e
}

// roomCal is the room's calendar as holder bob sees it.
var roomCal = bobCalHome + TeamName(mailtest.ID('8'), "calendar") + "/"

// roomEvent is an event of organiser org from start to end (UTC, as
// 20261210T090000Z) with the room.
func roomEvent(uid, org, start, end, extra string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VEVENT\r\nUID:" + uid +
		"\r\nDTSTAMP:20261101T000000Z\r\nDTSTART:" + start + "\r\nDTEND:" + end + "\r\nSUMMARY:Meeting " + uid +
		"\r\nDESCRIPTION:Secret agenda\r\nURL:https://example.net/call\r\nORGANIZER:mailto:" + org +
		"\r\nATTENDEE;PARTSTAT=ACCEPTED:mailto:" + org + "\r\nATTENDEE;CUTYPE=ROOM;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:" + room + "\r\n" + extra +
		"BEGIN:VALARM\r\nACTION:DISPLAY\r\nDESCRIPTION:Reminder\r\nTRIGGER:-PT15M\r\nEND:VALARM\r\n" +
		"END:VEVENT\r\nEND:VCALENDAR\r\n"
}

// roomLine is the room's ATTENDEE line of an event as fetched.
func roomLine(body string) string { return line(body, ":mailto:"+room) }

// carolPut stores an event in carol's calendar.
func (e *env) carol(method, path string, hdr map[string]string, body string) resp {
	e.t.Helper()
	return e.do(method, path, carol, carolPW, hdr, body)
}

func TestBookingAccepted(t *testing.T) {
	e := roomEnv(t, nil, nil)
	path := calPath + "b1.ics"
	r := e.as("PUT", path, putHdr, roomEvent("bk-1", alice, "20261210T090000Z", "20261210T100000Z", ""))
	expect(t, r, http.StatusCreated)
	if r.hdr.Get("ETag") != "" {
		t.Error("the room's answer changed the event, yet an ETag was given")
	}
	// Answered before the PUT returned: no worker run needed.
	if l := roomLine(e.as("GET", path, nil, "").body); !strings.Contains(l, "PARTSTAT=ACCEPTED") || !strings.Contains(l, "SCHEDULE-STATUS=2.0") {
		t.Fatalf("organiser's copy: %s", l)
	}
	got := e.bob("GET", roomCal+"bk-1.ics", nil, "")
	expect(t, got, http.StatusOK, "SUMMARY:Meeting bk-1", "DTSTART:20261210T090000Z", "ORGANIZER:mailto:alice@example.org")
	if !strings.Contains(roomLine(got.body), "PARTSTAT=ACCEPTED") {
		t.Fatalf("room's copy:\n%s", got.body)
	}
	for _, bad := range []string{"DESCRIPTION", "Secret agenda", "URL:", "VALARM"} {
		if strings.Contains(got.body, bad) {
			t.Errorf("room's copy keeps %q:\n%s", bad, got.body)
		}
	}
	// Carol (Read) sees it too; nobody got mail.
	expect(t, e.carol("GET", "/dav/calendars/carol@example.de/"+TeamName(mailtest.ID('8'), "calendar")+"/bk-1.ics", nil, ""), http.StatusOK)
	if len(e.inbox('8')) != 0 || len(e.inbox('b')) != 0 || len(e.queued()) != 0 {
		t.Error("mail sent for an accepted booking")
	}
	// Rescheduling into a free time does not conflict with itself.
	cur := e.as("GET", path, nil, "").body
	moved := strings.NewReplacer("DTSTART:20261210T090000Z", "DTSTART:20261210T093000Z", "DTEND:20261210T100000Z", "DTEND:20261210T103000Z").Replace(cur)
	expect(t, e.as("PUT", path, putHdr, moved), http.StatusNoContent)
	if l := roomLine(e.as("GET", path, nil, "").body); !strings.Contains(l, "PARTSTAT=ACCEPTED") {
		t.Fatalf("after moving: %s", l)
	}
	mustContain(t, e.bob("GET", roomCal+"bk-1.ics", nil, "").body, "DTSTART:20261210T093000Z")
}

func TestBookingConflictDeclines(t *testing.T) {
	e := roomEnv(t, nil, nil)
	expect(t, e.as("PUT", calPath+"a.ics", putHdr, roomEvent("cf-a", alice, "20261210T090000Z", "20261210T100000Z", "")), http.StatusCreated)
	r := e.carol("PUT", carolCal+"c.ics", putHdr, roomEvent("cf-c", carol, "20261210T093000Z", "20261210T103000Z", ""))
	expect(t, r, http.StatusCreated)
	l := roomLine(e.carol("GET", carolCal+"c.ics", nil, "").body)
	if !strings.Contains(l, "PARTSTAT=DECLINED") || !strings.Contains(l, "SCHEDULE-STATUS=2.0") {
		t.Fatalf("carol's copy: %s", l)
	}
	if got := e.bob("GET", roomCal+"cf-c.ics", nil, ""); got.code != http.StatusNotFound {
		t.Fatalf("a declined booking left a copy: %d", got.code)
	}
	// A different organiser reusing alice's UID still conflicts.
	expect(t, e.carol("PUT", carolCal+"same.ics", putHdr, roomEvent("cf-a", carol, "20261210T090000Z", "20261210T100000Z", "")), http.StatusCreated)
	if l := roomLine(e.carol("GET", carolCal+"same.ics", nil, "").body); !strings.Contains(l, "DECLINED") {
		t.Fatalf("a colliding UID of another organiser was booked: %s", l)
	}
	// Carol moves hers to a free time: booked again.
	cur := e.carol("GET", carolCal+"c.ics", nil, "").body
	moved := strings.NewReplacer("DTSTART:20261210T093000Z", "DTSTART:20261210T110000Z", "DTEND:20261210T103000Z", "DTEND:20261210T120000Z",
		"SEQUENCE:0", "SEQUENCE:1").Replace(cur)
	expect(t, e.carol("PUT", carolCal+"c.ics", putHdr, moved), http.StatusNoContent)
	if l := roomLine(e.carol("GET", carolCal+"c.ics", nil, "").body); !strings.Contains(l, "PARTSTAT=ACCEPTED") {
		t.Fatalf("after moving to a free time: %s", l)
	}
	// Alice cancels: her time is free again.
	expect(t, e.as("DELETE", calPath+"a.ics", nil, ""), http.StatusNoContent)
	e.runJobs()
	expect(t, e.carol("PUT", carolCal+"d.ics", putHdr, roomEvent("cf-d", carol, "20261210T090000Z", "20261210T093000Z", "")), http.StatusCreated)
	if l := roomLine(e.carol("GET", carolCal+"d.ics", nil, "").body); !strings.Contains(l, "PARTSTAT=ACCEPTED") {
		t.Fatalf("a cancelled booking still blocks: %s", l)
	}
}

func TestBookingRecurrenceConflicts(t *testing.T) {
	e := roomEnv(t, nil, nil)
	// Alice's weekly series: the 17th taken out, the 24th moved to 14:00.
	series := strings.Replace(roomEvent("rec-a", alice, "20261210T090000Z", "20261210T100000Z",
		"RRULE:FREQ=WEEKLY;COUNT=4\r\nEXDATE:20261217T090000Z\r\n"), "END:VCALENDAR", "BEGIN:VEVENT\r\nUID:rec-a\r\nDTSTAMP:20261101T000000Z\r\n"+
		"RECURRENCE-ID:20261224T090000Z\r\nDTSTART:20261224T140000Z\r\nDTEND:20261224T150000Z\r\nSUMMARY:Moved\r\nORGANIZER:mailto:"+alice+"\r\n"+
		"ATTENDEE;PARTSTAT=ACCEPTED:mailto:"+alice+"\r\nATTENDEE;CUTYPE=ROOM;PARTSTAT=NEEDS-ACTION:mailto:"+room+"\r\nEND:VEVENT\r\nEND:VCALENDAR", 1)
	expect(t, e.as("PUT", calPath+"rec.ics", putHdr, series), http.StatusCreated)
	if l := roomLine(e.as("GET", calPath+"rec.ics", nil, "").body); !strings.Contains(l, "ACCEPTED") {
		t.Fatalf("series: %s", l)
	}
	for _, c := range []struct {
		uid, start, end string
		want            string
	}{
		{"r-exdate", "20261217T090000Z", "20261217T100000Z", "ACCEPTED"}, // taken out
		{"r-orig", "20261224T090000Z", "20261224T100000Z", "ACCEPTED"},   // moved away
		{"r-moved", "20261224T143000Z", "20261224T153000Z", "DECLINED"},  // where it moved
		{"r-plain", "20261231T093000Z", "20261231T094500Z", "DECLINED"},  // the last one
		{"r-after", "20270107T090000Z", "20270107T100000Z", "ACCEPTED"},  // after COUNT
	} {
		expect(t, e.carol("PUT", carolCal+c.uid+".ics", putHdr, roomEvent(c.uid, carol, c.start, c.end, "")), http.StatusCreated)
		if l := roomLine(e.carol("GET", carolCal+c.uid+".ics", nil, "").body); !strings.Contains(l, "PARTSTAT="+c.want) {
			t.Errorf("%s: %s", c.uid, l)
		}
	}
	// Carol's own series hits the 31st and names the date.
	expect(t, e.carol("PUT", carolCal+"cs.ics", putHdr, roomEvent("r-cs", carol, "20261203T090000Z", "20261203T100000Z", "RRULE:FREQ=WEEKLY;COUNT=6\r\nEXDATE:20261210T090000Z\r\n")), http.StatusCreated)
	if l := roomLine(e.carol("GET", carolCal+"cs.ics", nil, "").body); !strings.Contains(l, "DECLINED") {
		t.Fatalf("carol's series: %s", l)
	}
	jobs, _ := e.srv.Store().SchedJobs(context.Background(), mailtest.ID('c'), "r-cs")
	if len(jobs) == 0 || jobs[0].Recipients[0].Result != "2.0" {
		t.Fatalf("jobs %+v", jobs)
	}
}

func TestBookingSimultaneous(t *testing.T) {
	e := roomEnv(t, nil, nil)
	var wg sync.WaitGroup
	for i, who := range []struct{ user, pw, path string }{{alice, alicePW, calPath}, {carol, carolPW, carolCal}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			uid := fmt.Sprintf("sim-%d", i)
			r := e.do("PUT", who.path+uid+".ics", who.user, who.pw, putHdr, roomEvent(uid, who.user, "20261210T090000Z", "20261210T100000Z", ""))
			if r.code != http.StatusCreated {
				t.Errorf("%s: %d", who.user, r.code)
			}
		}()
	}
	wg.Wait()
	e.runJobs()
	a := roomLine(e.as("GET", calPath+"sim-0.ics", nil, "").body)
	c := roomLine(e.carol("GET", carolCal+"sim-1.ics", nil, "").body)
	if strings.Contains(a, "ACCEPTED") == strings.Contains(c, "ACCEPTED") || strings.Contains(a, "DECLINED") == strings.Contains(c, "DECLINED") {
		t.Fatalf("not exactly one booked:\nalice %s\ncarol %s", a, c)
	}
}

func TestBookingBookers(t *testing.T) {
	// Only the office (a shared mailbox) may book.
	e := roomEnv(t, &config.BookingPolicy{Type: config.ResourceRoom, Bookers: []string{mailtest.ID('9')}}, nil)
	expect(t, e.as("PUT", calPath+"no.ics", putHdr, roomEvent("bb-a", alice, "20261210T090000Z", "20261210T100000Z", "")), http.StatusCreated)
	if l := roomLine(e.as("GET", calPath+"no.ics", nil, "").body); !strings.Contains(l, "SCHEDULE-STATUS=3.8") || strings.Contains(l, "ACCEPTED") {
		t.Fatalf("alice is no booker: %s", l)
	}
	if got := e.bob("GET", roomCal+"bb-a.ics", nil, ""); got.code != http.StatusNotFound {
		t.Fatal("a refused booker got a copy")
	}
	// Bob books through the office's team calendar.
	team := officeHome + TeamName(mailtest.ID('9'), "calendar") + "/"
	expect(t, e.bob("PUT", team+"o.ics", putHdr, roomEvent("bb-o", office, "20261211T090000Z", "20261211T100000Z", "")), http.StatusCreated)
	if l := roomLine(e.bob("GET", team+"o.ics", nil, "").body); !strings.Contains(l, "PARTSTAT=ACCEPTED") {
		t.Fatalf("the office as organiser: %s", l)
	}

	// Only bob may book: through the office's calendar as its holder too.
	e = roomEnv(t, &config.BookingPolicy{Type: config.ResourceRoom, Bookers: []string{mailtest.ID('b')}}, nil)
	expect(t, e.bob("PUT", team+"o.ics", putHdr, roomEvent("bb-h", office, "20261211T090000Z", "20261211T100000Z", "")), http.StatusCreated)
	if l := roomLine(e.bob("GET", team+"o.ics", nil, "").body); !strings.Contains(l, "PARTSTAT=ACCEPTED") {
		t.Fatalf("bob for the office: %s", l)
	}
	expect(t, e.as("PUT", calPath+"no.ics", putHdr, roomEvent("bb-a2", alice, "20261212T090000Z", "20261212T100000Z", "")), http.StatusCreated)
	if l := roomLine(e.as("GET", calPath+"no.ics", nil, "").body); !strings.Contains(l, "3.8") {
		t.Fatalf("alice is no booker: %s", l)
	}
}

func TestBookingWindowAndLimits(t *testing.T) {
	e := roomEnv(t, &config.BookingPolicy{Type: config.ResourceEquipment, WindowDays: 30, MaxBookedMinutes: 150}, nil)
	for _, c := range []struct {
		uid, start, end, extra, want string
	}{
		{"w-far", "20270110T090000Z", "20270110T100000Z", "", "DECLINED"},                     // after the window
		{"w-past", "20261110T090000Z", "20261110T100000Z", "", "DECLINED"},                    // in the past
		{"w-long", "20261201T080000Z", "20261201T170000Z", "", "DECLINED"},                    // 9 hours > 480 minutes
		{"w-ok", "20261202T090000Z", "20261202T110000Z", "", "ACCEPTED"},                      // 120 minutes
		{"w-sum", "20261203T090000Z", "20261203T100000Z", "", "DECLINED"},                     // 180 > 150 booked
		{"w-run", "20261215T090000Z", "20261215T091000Z", "RRULE:FREQ=DAILY\r\n", "DECLINED"}, // endless: 5 x 10 minutes in the window, 170 > 150
	} {
		expect(t, e.as("PUT", calPath+c.uid+".ics", putHdr, roomEvent(c.uid, alice, c.start, c.end, c.extra)), http.StatusCreated)
		l := roomLine(e.as("GET", calPath+c.uid+".ics", nil, "").body)
		if c.want != "" && !strings.Contains(l, "PARTSTAT="+c.want) {
			t.Errorf("%s: %s", c.uid, l)
		}
	}
	// Carol has her own minutes; a series beyond the window is checked
	// inside it only.
	expect(t, e.carol("PUT", carolCal+"s.ics", putHdr, roomEvent("w-ser", carol, "20261204T090000Z", "20261204T093000Z", "RRULE:FREQ=MONTHLY;COUNT=24\r\n")), http.StatusCreated)
	if l := roomLine(e.carol("GET", carolCal+"s.ics", nil, "").body); !strings.Contains(l, "PARTSTAT=ACCEPTED") {
		t.Fatalf("series beyond the window: %s", l)
	}
	r := e.as("REPORT", "/dav/principals/", map[string]string{"Depth": "0"},
		`<d:principal-property-search xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:property-search><d:prop><c:calendar-user-type/></d:prop>`+
			`<d:match>RESOURCE</d:match></d:property-search><d:prop><d:displayname/><c:calendar-user-type/></d:prop></d:principal-property-search>`)
	expect(t, r, http.StatusMultiStatus, "/dav/principals/room@example.org/", "RESOURCE", "Room Alpha")
	if strings.Contains(r.body, "alice@") {
		t.Errorf("a person found as equipment:\n%s", r.body)
	}
}

func TestBookingManualApproval(t *testing.T) {
	e := roomEnv(t, &config.BookingPolicy{Type: config.ResourceRoom, Auto: config.BookManual}, nil)
	path := calPath + "m.ics"
	expect(t, e.as("PUT", path, putHdr, roomEvent("man-1", alice, "20261210T090000Z", "20261210T100000Z", "")), http.StatusCreated)
	if l := roomLine(e.as("GET", path, nil, "").body); !strings.Contains(l, "PARTSTAT=NEEDS-ACTION") || !strings.Contains(l, "SCHEDULE-STATUS=1.2") {
		t.Fatalf("organiser's copy: %s", l)
	}
	got := e.bob("GET", roomCal+"man-1.ics", nil, "")
	if !strings.Contains(roomLine(got.body), "PARTSTAT=NEEDS-ACTION") {
		t.Fatalf("room's copy:\n%s", got.body)
	}
	// Bob (Write) is told by mail, carol (Read) is not.
	notes := e.inbox('b')
	if len(notes) != 1 || !strings.Contains(notes[0], "Auto-Submitted: auto-generated") || !strings.Contains(notes[0], "Booking request for Room Alpha") ||
		strings.Contains(notes[0], "text/calendar") {
		t.Fatalf("bob's notices: %q", notes)
	}
	if len(e.inbox('c')) != 0 {
		t.Fatal("a Read holder was asked to approve")
	}
	// A pending request blocks the time.
	expect(t, e.carol("PUT", carolCal+"c.ics", putHdr, roomEvent("man-c", carol, "20261210T093000Z", "20261210T100000Z", "")), http.StatusCreated)
	if l := roomLine(e.carol("GET", carolCal+"c.ics", nil, "").body); !strings.Contains(l, "DECLINED") {
		t.Fatalf("pending request did not block: %s", l)
	}
	// Bob approves, and tries to move it while at it: only the answer counts.
	approve := strings.NewReplacer("PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", "DTSTART:20261210T090000Z", "DTSTART:20261210T070000Z",
		"SUMMARY:Meeting man-1", "SUMMARY:Mine now").Replace(got.body)
	r := e.bob("PUT", roomCal+"man-1.ics", map[string]string{"Content-Type": icalType, "If-Schedule-Tag-Match": got.hdr.Get("Schedule-Tag")}, approve)
	expect(t, r, http.StatusNoContent)
	if r.hdr.Get("ETag") != "" {
		t.Error("the server kept the booking, yet an ETag was given")
	}
	stored := e.bob("GET", roomCal+"man-1.ics", nil, "").body
	mustContain(t, stored, "DTSTART:20261210T090000Z", "SUMMARY:Meeting man-1")
	if !strings.Contains(roomLine(stored), "PARTSTAT=ACCEPTED") {
		t.Fatalf("approval lost:\n%s", stored)
	}
	e.runJobs()
	l := roomLine(e.as("GET", path, nil, "").body)
	if !strings.Contains(l, "PARTSTAT=ACCEPTED") || !strings.Contains(l, "SENT-BY=\"mailto:bob@example.org\"") {
		t.Fatalf("organiser's copy after approval: %s", l)
	}

	// Another one bob declines; it is booked again only on a reschedule.
	path2 := calPath + "m2.ics"
	expect(t, e.as("PUT", path2, putHdr, roomEvent("man-2", alice, "20261211T090000Z", "20261211T100000Z", "")), http.StatusCreated)
	got = e.bob("GET", roomCal+"man-2.ics", nil, "")
	expect(t, e.bob("PUT", roomCal+"man-2.ics", putHdr, strings.Replace(got.body, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=DECLINED", 1)), http.StatusNoContent)
	e.runJobs()
	if l := roomLine(e.as("GET", path2, nil, "").body); !strings.Contains(l, "DECLINED") {
		t.Fatalf("declined: %s", l)
	}
	cur := e.as("GET", path2, nil, "").body
	expect(t, e.as("PUT", path2, putHdr, strings.Replace(cur, "SUMMARY:Meeting man-2", "SUMMARY:Renamed", 1)), http.StatusNoContent)
	e.runJobs()
	if l := roomLine(e.bob("GET", roomCal+"man-2.ics", nil, "").body); !strings.Contains(l, "DECLINED") {
		t.Fatalf("a silent update booked again: %s", l)
	}
	cur = e.as("GET", path2, nil, "").body
	moved := strings.NewReplacer("DTSTART:20261211T090000Z", "DTSTART:20261211T110000Z", "DTEND:20261211T100000Z", "DTEND:20261211T120000Z").Replace(cur)
	expect(t, e.as("PUT", path2, putHdr, moved), http.StatusNoContent)
	if l := roomLine(e.bob("GET", roomCal+"man-2.ics", nil, "").body); !strings.Contains(l, "NEEDS-ACTION") {
		t.Fatalf("a reschedule did not ask again: %s", l)
	}
	if n := len(e.inbox('b')); n != 2 {
		t.Fatalf("bob has %d notices, want 2 (a reschedule within the hour sends no second notice)", n)
	}
	// Bob deletes it: declined.
	expect(t, e.bob("DELETE", roomCal+"man-2.ics", nil, ""), http.StatusNoContent)
	e.runJobs()
	if l := roomLine(e.as("GET", path2, nil, "").body); !strings.Contains(l, "DECLINED") {
		t.Fatalf("deleted: %s", l)
	}
}

func TestBookingHolderCannotCreateBooking(t *testing.T) {
	e := roomEnv(t, nil, nil)
	r := e.bob("PUT", roomCal+"x.ics", putHdr, roomEvent("hold-1", bob, "20261210T090000Z", "20261210T100000Z", ""))
	expect(t, r, http.StatusForbidden)
	// Blocking a time without organiser is fine, and blocks.
	block := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VEVENT\r\nUID:blk\r\nDTSTAMP:20261101T000000Z\r\n" +
		"DTSTART:20261210T080000Z\r\nDTEND:20261210T120000Z\r\nSUMMARY:Repairs\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	expect(t, e.bob("PUT", roomCal+"blk.ics", putHdr, block), http.StatusCreated)
	expect(t, e.as("PUT", calPath+"a.ics", putHdr, roomEvent("hold-2", alice, "20261210T090000Z", "20261210T100000Z", "")), http.StatusCreated)
	if l := roomLine(e.as("GET", calPath+"a.ics", nil, "").body); !strings.Contains(l, "DECLINED") {
		t.Fatalf("a blocked time was booked: %s", l)
	}
	// Carol (Read) cannot change the room's calendar at all.
	expect(t, e.carol("PUT", "/dav/calendars/carol@example.de/"+TeamName(mailtest.ID('8'), "calendar")+"/blk.ics", putHdr, block), http.StatusForbidden)
	// Bob cannot turn the block into a booking either.
	expect(t, e.bob("PUT", roomCal+"blk.ics", putHdr, roomEvent("blk", bob, "20261210T080000Z", "20261210T120000Z", "")), http.StatusForbidden)
}

func TestBookingFromOutsideNotAnswered(t *testing.T) {
	e := roomEnv(t, nil, nil)
	// Dave, of another organisation on this server, invites the room.
	davePath := "/dav/calendars/dave@other.test/calendar/d.ics"
	expect(t, e.do("PUT", davePath, dave, davePW, putHdr, roomEvent("out-1", dave, "20261210T090000Z", "20261210T100000Z", "")), http.StatusCreated)
	e.runJobs()
	if j, _ := e.srv.Store().SchedJobs(context.Background(), mailtest.ID('d'), "out-1"); len(j) != 0 {
		t.Fatalf("jobs %+v", j)
	}
	if got := e.bob("GET", roomCal+"out-1.ics", nil, ""); got.code != http.StatusNotFound {
		t.Fatal("booked from another organisation")
	}
	if in := e.inbox('8'); len(in) != 1 || !strings.Contains(in[0], "text/calendar") {
		t.Fatalf("room's inbox %d", len(in))
	}
	if l := roomLine(e.do("GET", davePath, dave, davePW, nil, "").body); strings.Contains(l, "ACCEPTED") || strings.Contains(l, "DECLINED") {
		t.Fatalf("answered: %s", l)
	}
	if len(e.inbox('d')) != 0 || len(e.queued()) != 0 {
		t.Fatal("the room answered by mail")
	}
}

func TestBookingFreeBusyForOrganisation(t *testing.T) {
	e := roomEnv(t, nil, nil)
	expect(t, e.as("PUT", calPath+"a.ics", putHdr, roomEvent("fb-a", alice, "20261210T090000Z", "20261210T100000Z", "")), http.StatusCreated)
	// Bob was given no rights to see details but sees busy times... any
	// person of the organisation does; dave does not.
	r := e.carol("POST", "/dav/calendars/carol@example.de/~outbox/", map[string]string{"Content-Type": icalType}, freeBusyRequest(carol, room))
	got := fbResponse(t, r.body)[room]
	mustContain(t, got, "2.0;Success", "FREEBUSY;FBTYPE=BUSY:20261210T090000Z/20261210T100000Z")
	if strings.Contains(got, "Meeting") {
		t.Error("busy times show the title")
	}
	r = e.do("POST", "/dav/calendars/dave@other.test/~outbox/", dave, davePW, map[string]string{"Content-Type": icalType}, freeBusyRequest(dave, room))
	mustContain(t, fbResponse(t, r.body)[room], "3.7")
	// The room is found by its kind, and is a room.
	r = e.as("PROPFIND", "/dav/principals/alice@example.org/", map[string]string{"Depth": "0"},
		`<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><c:calendar-user-type/></d:prop></d:propfind>`)
	expect(t, r, http.StatusMultiStatus, "INDIVIDUAL")
	r = e.as("REPORT", "/dav/principals/", map[string]string{"Depth": "0"},
		`<d:principal-property-search xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:property-search><d:prop><c:calendar-user-type/></d:prop>`+
			`<d:match>ROOM</d:match></d:property-search><d:prop><c:calendar-user-type/></d:prop></d:principal-property-search>`)
	expect(t, r, http.StatusMultiStatus, "/dav/principals/room@example.org/", ">ROOM<")
	// The directory lists the room.
	expect(t, e.as("REPORT", "/dav/addressbooks/alice@example.org/directory/", map[string]string{"Depth": "1"},
		`<cr:addressbook-query xmlns:d="DAV:" xmlns:cr="urn:ietf:params:xml:ns:carddav"><d:prop><cr:address-data/></d:prop></cr:addressbook-query>`),
		http.StatusMultiStatus, "EMAIL;TYPE=INTERNET:room@example.org", "N:Room Alpha;;;;")
}
