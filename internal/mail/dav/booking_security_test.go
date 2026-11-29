package dav

import (
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
)

// Findings of the security review of rooms and equipment (G5b-2).

// zoned is an event of alice in the custom zone "Room Zone" with the given
// UTC offset (+0000, -0300, …).
func zoned(uid, offset string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VTIMEZONE\r\nTZID:Room Zone\r\nBEGIN:STANDARD\r\n" +
		"DTSTART:19700101T000000\r\nTZOFFSETFROM:" + offset + "\r\nTZOFFSETTO:" + offset + "\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\n" +
		"BEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTAMP:20261101T000000Z\r\nDTSTART;TZID=Room Zone:20261210T090000\r\n" +
		"DTEND;TZID=Room Zone:20261210T100000\r\nSUMMARY:Zoned\r\nORGANIZER:mailto:" + alice + "\r\nATTENDEE;PARTSTAT=ACCEPTED:mailto:" + alice +
		"\r\nATTENDEE;CUTYPE=ROOM;PARTSTAT=NEEDS-ACTION:mailto:" + room + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
}

// 1. Changing only the zone definition moves a booking: it is checked again.
func TestBookingZoneChangeChecksAgain(t *testing.T) {
	e := roomEnv(t, nil, nil)
	expect(t, e.carol("PUT", carolCal+"c.ics", putHdr, roomEvent("tz-c", carol, "20261210T120000Z", "20261210T130000Z", "")), http.StatusCreated)
	path := calPath + "z.ics"
	expect(t, e.as("PUT", path, putHdr, zoned("tz-a", "+0000")), http.StatusCreated)
	if l := roomLine(e.as("GET", path, nil, "").body); !strings.Contains(l, "PARTSTAT=ACCEPTED") {
		t.Fatalf("09:00 UTC is free: %s", l)
	}
	// Same text, another offset: 09:00 at -0300 is 12:00 UTC, carol's time.
	cur := e.as("GET", path, nil, "").body
	moved := strings.ReplaceAll(cur, "+0000", "-0300")
	if moved == cur {
		t.Fatal("offset not found")
	}
	expect(t, e.as("PUT", path, putHdr, moved), http.StatusNoContent)
	e.runJobs()
	if l := roomLine(e.as("GET", path, nil, "").body); !strings.Contains(l, "PARTSTAT=DECLINED") {
		t.Fatalf("a zone change moved the booking onto carol's without a check: %s", l)
	}
	if got := e.bob("GET", roomCal+"tz-a.ics", nil, ""); got.code != http.StatusNotFound {
		t.Fatal("the room kept the moved booking")
	}
}

// 2-4, floating: shapes a room declines whatever the calendar holds.
func TestBookingDeclinedShapes(t *testing.T) {
	e := roomEnv(t, nil, nil)
	for _, c := range []struct{ name, uid, start, end, extra string }{
		{"period rdate", "sh-p", "20261210T090000Z", "20261210T100000Z", "RDATE;VALUE=PERIOD:20261211T090000Z/20261211T220000Z\r\n"},
		{"sub-hourly rule", "sh-u", "20261210T090000Z", "20261210T091000Z", "RRULE:FREQ=HOURLY;BYHOUR=9,15;COUNT=10\r\n"},
		{"minutely rule", "sh-m", "20261210T090000Z", "20261210T091000Z", "RRULE:FREQ=MINUTELY;COUNT=10\r\n"},
		{"floating", "sh-f", "20261210T090000", "20261210T100000", ""},
	} {
		expect(t, e.as("PUT", calPath+c.uid+".ics", putHdr, roomEvent(c.uid, alice, c.start, c.end, c.extra)), http.StatusCreated)
		if l := roomLine(e.as("GET", calPath+c.uid+".ics", nil, "").body); !strings.Contains(l, "PARTSTAT=DECLINED") {
			t.Errorf("%s: %s", c.name, l)
		}
	}
	// 3. An override beyond the window longer than the longest booking.
	series := strings.Replace(roomEvent("sh-o", alice, "20261203T090000Z", "20261203T100000Z", "RRULE:FREQ=WEEKLY;COUNT=60\r\n"),
		"END:VCALENDAR", "BEGIN:VEVENT\r\nUID:sh-o\r\nDTSTAMP:20261101T000000Z\r\nRECURRENCE-ID:20271230T090000Z\r\n"+
			"DTSTART:20271230T060000Z\r\nDTEND:20271230T200000Z\r\nSUMMARY:Long\r\nORGANIZER:mailto:"+alice+"\r\n"+
			"ATTENDEE;CUTYPE=ROOM;PARTSTAT=NEEDS-ACTION:mailto:"+room+"\r\nEND:VEVENT\r\nEND:VCALENDAR", 1)
	expect(t, e.as("PUT", calPath+"sh-o.ics", putHdr, series), http.StatusCreated)
	if l := roomLine(e.as("GET", calPath+"sh-o.ics", nil, "").body); !strings.Contains(l, "PARTSTAT=DECLINED") {
		t.Fatalf("a 14-hour override beyond the window: %s", l)
	}
}

// 4 and floating: blocked times that are never expanded, or have no zone,
// still block.
func TestBookingUnexpandedAndFloatingBlocksCount(t *testing.T) {
	e := roomEnv(t, nil, nil)
	block := func(uid, start, end, extra string) string {
		return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTAMP:20261101T000000Z\r\n" +
			"DTSTART:" + start + "\r\nDTEND:" + end + "\r\nSUMMARY:Blocked\r\n" + extra + "END:VEVENT\r\nEND:VCALENDAR\r\n"
	}
	expect(t, e.bob("PUT", roomCal+"u.ics", putHdr, block("blk-u", "20261210T080000Z", "20261210T081000Z",
		"RRULE:FREQ=HOURLY;BYHOUR=8;UNTIL=20261212T000000Z\r\n")), http.StatusCreated)
	expect(t, e.bob("PUT", roomCal+"f.ics", putHdr, block("blk-f", "20261215T090000", "20261215T100000", "")), http.StatusCreated)
	for _, c := range []struct{ uid, start, end, want string }{
		{"bu-in", "20261211T130000Z", "20261211T140000Z", "DECLINED"},   // inside the never-expanded rule's span
		{"bu-out", "20261213T130000Z", "20261213T140000Z", "ACCEPTED"},  // after its UNTIL
		{"bf-near", "20261215T180000Z", "20261215T190000Z", "DECLINED"}, // the floating block may mean any zone
		{"bf-far", "20261217T090000Z", "20261217T100000Z", "ACCEPTED"},
	} {
		expect(t, e.as("PUT", calPath+c.uid+".ics", putHdr, roomEvent(c.uid, alice, c.start, c.end, "")), http.StatusCreated)
		if l := roomLine(e.as("GET", calPath+c.uid+".ics", nil, "").body); !strings.Contains(l, "PARTSTAT="+c.want) {
			t.Errorf("%s: %s", c.uid, l)
		}
	}
}

// 5. A holder accepting a waiting booking that now collides is refused.
func TestBookingHolderAcceptChecksConflicts(t *testing.T) {
	e := roomEnv(t, &config.BookingPolicy{Type: config.ResourceRoom, Auto: config.BookManual}, nil)
	expect(t, e.as("PUT", calPath+"w.ics", putHdr, roomEvent("ha-1", alice, "20261210T090000Z", "20261210T100000Z", "")), http.StatusCreated)
	got := e.bob("GET", roomCal+"ha-1.ics", nil, "")
	// Meanwhile bob blocks the time for repairs.
	block := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VEVENT\r\nUID:ha-blk\r\nDTSTAMP:20261101T000000Z\r\n" +
		"DTSTART:20261210T093000Z\r\nDTEND:20261210T110000Z\r\nSUMMARY:Repairs\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	expect(t, e.bob("PUT", roomCal+"blk.ics", putHdr, block), http.StatusCreated)
	r := e.bob("PUT", roomCal+"ha-1.ics", putHdr, strings.Replace(got.body, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1))
	expect(t, r, http.StatusConflict, "already booked on 2026-12-10 09:00 UTC")
	if l := roomLine(e.bob("GET", roomCal+"ha-1.ics", nil, "").body); !strings.Contains(l, "NEEDS-ACTION") {
		t.Fatalf("stored anyway: %s", l)
	}
	// Declining is always possible.
	expect(t, e.bob("PUT", roomCal+"ha-1.ics", putHdr, strings.Replace(got.body, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=DECLINED", 1)), http.StatusNoContent)
}
