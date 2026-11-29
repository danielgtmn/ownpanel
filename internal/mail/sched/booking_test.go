package sched

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Rooms and equipment (G5b-2).

const roomAddr = "room@example.org"

func roomDir(p *config.BookingPolicy) *directory.Directory {
	return directory.New(&config.Config{
		Hostname: "mail.example.net",
		Domains:  []config.Domain{{Name: "example.org", Organisation: "acme"}, {Name: "other.test"}},
		Mailboxes: []config.Mailbox{
			{StorageID: mailtest.ID('a'), Address: "alice@example.org"},
			{StorageID: mailtest.ID('b'), Address: "bob@example.org"},
			{StorageID: mailtest.ID('9'), Address: "office@example.org", Kind: config.KindShared,
				Grants: []config.Grant{{StorageID: mailtest.ID('b'), Rights: []string{config.RightWrite}}, {StorageID: mailtest.ID('a'), Rights: []string{config.RightRead}}}},
			{StorageID: mailtest.ID('8'), Address: roomAddr, Kind: config.KindResource, Booking: p},
		},
	})
}

func roomCal(uid, start, end, extra string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//t//EN\r\nBEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTAMP:20261101T000000Z\r\nDTSTART:" + start +
		"\r\nDTEND:" + end + "\r\nSUMMARY:S\r\nDESCRIPTION:D\r\nCONFERENCE;VALUE=URI:https://x.test\r\nURL:https://x.test\r\nATTACH:https://x.test/a\r\n" +
		"ORGANIZER:mailto:alice@example.org\r\nATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:" + roomAddr + "\r\n" + extra +
		"BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT5M\r\nDESCRIPTION:x\r\nEND:VALARM\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
}

func TestResourceCopy(t *testing.T) {
	cal, err := davobj.DecodeCalendar([]byte(roomCal("rc", "20261210T090000Z", "20261210T100000Z", "LOCATION:Floor 2\r\nRRULE:FREQ=DAILY;COUNT=2\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	out := string(Encode(ResourceCopy(CopyFor(cal, roomAddr))))
	for _, keep := range []string{"SUMMARY:S", "LOCATION:Floor 2", "RRULE:FREQ=DAILY;COUNT=2", "ORGANIZER:mailto:alice@example.org", "DTSTART:20261210T090000Z"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	for _, drop := range []string{"DESCRIPTION", "CONFERENCE", "URL:", "ATTACH", "VALARM"} {
		if strings.Contains(out, drop) {
			t.Errorf("kept %q:\n%s", drop, out)
		}
	}
}

func TestKeepOnlyPartStat(t *testing.T) {
	old, _ := davobj.DecodeCalendar([]byte(roomCal("k", "20261210T090000Z", "20261210T100000Z", "")))
	cur, _ := davobj.DecodeCalendar([]byte(strings.NewReplacer("PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", "DTSTART:20261210T090000Z", "DTSTART:20261210T060000Z",
		"ORGANIZER:mailto:alice", "ORGANIZER:mailto:bob").Replace(roomCal("k", "20261210T090000Z", "20261210T100000Z", ""))))
	own := func(a string) bool { return a == roomAddr }
	if !KeepOnlyPartStat(old, cur, own) {
		t.Fatal("no change reported")
	}
	out := string(Encode(cur))
	if !strings.Contains(out, "DTSTART:20261210T090000Z") || !strings.Contains(out, "ORGANIZER:mailto:alice@example.org") ||
		!strings.Contains(out, "PARTSTAT=ACCEPTED:mailto:"+roomAddr) {
		t.Fatalf("%s", out)
	}
}

func TestMayBook(t *testing.T) {
	dir := roomDir(&config.BookingPolicy{Type: config.ResourceRoom, Bookers: []string{mailtest.ID('b')}})
	room, _ := dir.Mailbox(roomAddr)
	alice, _ := dir.Mailbox("alice@example.org")
	bob, _ := dir.Mailbox("bob@example.org")
	office, _ := dir.Mailbox("office@example.org")
	for _, c := range []struct {
		org   *config.Mailbox
		actor string
		want  bool
	}{
		{bob, bob.StorageID, true},
		{alice, alice.StorageID, false},
		{alice, bob.StorageID, false},     // bob acting for alice's own calendar does not count
		{office, bob.StorageID, true},     // bob, a Write holder, for the office
		{office, alice.StorageID, false},  // alice holds Read only and is no booker
		{office, office.StorageID, false}, // the office itself is not listed
		{office, mailtest.ID('z'), false}, // someone unknown
		{room, mailtest.ID('b'), false},   // nonsense: the room as organiser
	} {
		if got := MayBook(dir, room, c.org, c.actor); got != c.want {
			t.Errorf("%s by %s: %v", c.org.Address, c.actor, got)
		}
	}
	open := roomDir(nil)
	r2, _ := open.Mailbox(roomAddr)
	a2, _ := open.Mailbox("alice@example.org")
	if !MayBook(open, r2, a2, a2.StorageID) {
		t.Error("no bookers: everyone of the organisation")
	}
}

// bookRunner is a Runner on a store of its own with the room's calendar.
func bookRunner(t *testing.T, p *config.BookingPolicy, now time.Time) (*Runner, *directory.Directory, storage.DAVCollection) {
	t.Helper()
	st, err := storage.Open(t.TempDir(), storage.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dir := roomDir(p)
	ctx := context.Background()
	if err := st.EnsureDefaultDAVCollections(ctx, mailtest.ID('8')); err != nil {
		t.Fatal(err)
	}
	c, err := st.DAVCollection(ctx, mailtest.ID('8'), davobj.Calendar, storage.DefaultCalendar)
	if err != nil {
		t.Fatal(err)
	}
	return &Runner{Store: st, Directory: func() *directory.Directory { return dir }, Now: func() time.Time { return now }}, dir, c
}

func TestCheckBookingNamesDates(t *testing.T) {
	now := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	r, dir, c := bookRunner(t, nil, now)
	ctx := context.Background()
	// Bob's weekly booking, four Thursdays at 9.
	existing := strings.ReplaceAll(roomCal("bob-1", "20261203T090000Z", "20261203T100000Z", "RRULE:FREQ=WEEKLY;COUNT=4\r\n"), "alice@", "bob@")
	data := []byte(existing)
	info, _, err := davobj.ParseCalendar(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Store.PutDAVObject(ctx, c, "bob-1.ics", data, info, storage.PutCondition{}); err != nil {
		t.Fatal(err)
	}
	room, _ := dir.Mailbox(roomAddr)
	alice, _ := dir.Mailbox("alice@example.org")
	req, _ := davobj.DecodeCalendar([]byte(roomCal("a-1", "20261203T093000Z", "20261203T103000Z", "RRULE:FREQ=WEEKLY;COUNT=6\r\n")))
	why, err := r.checkBooking(ctx, dir, alice, room, ResourceCopy(CopyFor(req, roomAddr)), now, false)
	if err != nil {
		t.Fatal(err)
	}
	want := "Declined: already booked on 2026-12-03 09:30 UTC, 2026-12-10 09:30 UTC, 2026-12-17 09:30 UTC and 1 more."
	if why != want {
		t.Fatalf("got %q", why)
	}
	cp := bookingReply(ResourceCopy(CopyFor(req, roomAddr)), roomAddr, "DECLINED", why, now)
	if s := string(Encode(cp)); !strings.Contains(s, "COMMENT:Declined: already booked on 2026-12-03 09:30 UTC\\, ") || !strings.Contains(s, "METHOD:REPLY") ||
		!strings.Contains(s, "PARTSTAT=DECLINED") {
		t.Fatalf("reply:\n%s", s)
	}
	// Too many dates in the window.
	many, _ := davobj.DecodeCalendar([]byte(roomCal("a-2", "20261121T000000Z", "20261121T000500Z", "RRULE:FREQ=HOURLY\r\n")))
	if why, _ := r.checkBooking(ctx, dir, alice, room, ResourceCopy(CopyFor(many, roomAddr)), now, false); !strings.Contains(why, "more than 500") {
		t.Fatalf("got %q", why)
	}
}

func TestRunInlineStopsInTime(t *testing.T) {
	now := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	r, _, _ := bookRunner(t, nil, now)
	ctx := context.Background()
	body := roomCal("in-1", "20261210T090000Z", "20261210T100000Z", "")
	j := storage.SchedJob{Kind: storage.SchedBook, OrganiserSID: mailtest.ID('a'), UID: "in-1", ActorSID: mailtest.ID('a'), SourceSID: mailtest.ID('a'),
		Method: MethodRequest, Body: []byte(body), Recipients: []storage.SchedRecipient{{Address: roomAddr, SID: mailtest.ID('8'), Result: storage.ResultPending, Create: true}}}
	if err := r.Store.AddSchedJobs(ctx, j); err != nil {
		t.Fatal(err)
	}
	// The room is busy with another booking: the lock is not free in time.
	unlock, _ := r.locks.lock(ctx, mailtest.ID('8'))
	claimed, ok, err := r.Store.ClaimSchedJobFor(ctx, mailtest.ID('a'), "in-1", storage.SchedBook, now)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	ictx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	r.RunInline(ictx, claimed)
	cancel()
	list, _ := r.Store.SchedJobs(ctx, mailtest.ID('a'), "in-1")
	if len(list) != 1 || list[0].State != storage.JobPending || list[0].Recipients[0].Result != storage.ResultPending {
		t.Fatalf("not back to wait: %+v", list)
	}
	unlock()
	// The worker goes on with it at once.
	if ok, err := r.RunOnce(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	list, _ = r.Store.SchedJobs(ctx, mailtest.ID('a'), "in-1")
	if list[0].State != storage.JobDone || list[0].Recipients[0].Result != StatusSuccess {
		t.Fatalf("after the worker: %+v", list[0])
	}
}
