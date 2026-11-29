package davobj

import (
	"testing"
	"time"
)

func busyOf(t *testing.T, body string) []Period {
	t.Helper()
	c, err := DecodeCalendar([]byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//t//EN\r\n" + body + "END:VCALENDAR\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	p, ok := BusyPeriods(c, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), BusyOptions{})
	if !ok {
		t.Fatal("budget")
	}
	return MergePeriods(p)
}

// An RDATE;VALUE=PERIOD occurrence lasts its own length, not the master's.
func TestBusyPeriodsHonourPeriodEnds(t *testing.T) {
	got := busyOf(t, "BEGIN:VEVENT\r\nUID:p\r\nDTSTAMP:20261101T000000Z\r\nDTSTART:20261210T090000Z\r\nDTEND:20261210T100000Z\r\n"+
		"RDATE;VALUE=PERIOD:20261211T090000Z/20261211T170000Z,20261212T090000Z/PT2H\r\nEND:VEVENT\r\n")
	want := []string{"09:00-10:00", "09:00-17:00", "09:00-11:00"}
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	for i, p := range got {
		if s := p.Start.Format("15:04") + "-" + p.End.Format("15:04"); s != want[i] {
			t.Errorf("%d: %s, want %s", i, s, want[i])
		}
	}
}

func TestBusyPeriodsUnexpandedOption(t *testing.T) {
	body := "BEGIN:VEVENT\r\nUID:u\r\nDTSTAMP:20261101T000000Z\r\nDTSTART:20261210T090000Z\r\nDTEND:20261210T091000Z\r\n" +
		"RRULE:FREQ=HOURLY;BYHOUR=9,15;UNTIL=20261220T000000Z\r\nEND:VEVENT\r\n"
	if got := busyOf(t, body); len(got) != 0 {
		t.Fatalf("free/busy of people unchanged: %+v", got)
	}
	c, _ := DecodeCalendar([]byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//t//EN\r\n" + body + "END:VCALENDAR\r\n"))
	p, _ := BusyPeriods(c, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), BusyOptions{Unexpanded: true})
	if len(p) != 1 || !p[0].Start.Equal(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)) || !p[0].End.Equal(time.Date(2026, 12, 20, 0, 10, 0, 0, time.UTC)) {
		t.Fatalf("whole span: %+v", p)
	}
	s, err := ShapeOf(c)
	if err != nil || !s.Unexpanded {
		t.Fatalf("shape %+v %v", s, err)
	}
}

func TestShapeOf(t *testing.T) {
	c, _ := DecodeCalendar([]byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//t//EN\r\nBEGIN:VEVENT\r\nUID:s\r\nDTSTAMP:20261101T000000Z\r\n" +
		"DTSTART:20261210T090000\r\nDTEND:20261210T100000\r\nRRULE:FREQ=WEEKLY;COUNT=60\r\nRDATE;VALUE=PERIOD:20270101T090000/PT3H\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:s\r\nDTSTAMP:20261101T000000Z\r\nRECURRENCE-ID:20271230T090000\r\nDTSTART:20271230T080000\r\nDTEND:20271230T200000\r\nEND:VEVENT\r\n" +
		"END:VCALENDAR\r\n"))
	s, err := ShapeOf(c)
	if err != nil || !s.Floating || !s.Periods || s.Unexpanded || s.Longest != 12*time.Hour {
		t.Fatalf("%+v %v", s, err)
	}
	allDay, _ := DecodeCalendar([]byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//t//EN\r\nBEGIN:VEVENT\r\nUID:d\r\nDTSTAMP:20261101T000000Z\r\n" +
		"DTSTART;VALUE=DATE:20261210\r\nDTEND;VALUE=DATE:20261211\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"))
	if s, _ := ShapeOf(allDay); s.Floating {
		t.Fatal("an all-day event counted as floating")
	}
}
