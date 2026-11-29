package davobj

import (
	"testing"
	"time"
)

func TestOccurrence(t *testing.T) {
	data := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\n" +
		"BEGIN:VTIMEZONE\r\nTZID:Europe/Berlin\r\nBEGIN:STANDARD\r\nDTSTART:19701025T030000\r\nTZOFFSETFROM:+0200\r\nTZOFFSETTO:+0100\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\n" +
		"BEGIN:VEVENT\r\nUID:o\r\nDTSTAMP:20260101T000000Z\r\nDTSTART;TZID=Europe/Berlin:20261201T090000\r\nDTEND;TZID=Europe/Berlin:20261201T103000\r\n" +
		"RRULE:FREQ=WEEKLY;COUNT=4\r\nEXDATE;TZID=Europe/Berlin:20261208T090000\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	_, cal, err := ParseCalendar([]byte(data), nil)
	if err != nil {
		t.Fatal(err)
	}
	m := cal.Children[1]
	start, dur, ok := Occurrence(cal, m, "20261215T080000Z")
	if !ok || start.Value != "20261215T090000" || start.Params.Get("TZID") != "Europe/Berlin" || dur != 90*time.Minute {
		t.Fatalf("%v %+v %v", ok, start, dur)
	}
	for _, key := range []string{"20261208T080000Z", "20261229T080000Z", "20261215T090000Z", "bad"} {
		if _, _, ok := Occurrence(cal, m, key); ok {
			t.Errorf("%s exists", key)
		}
	}
	if FormatDuration(48*time.Hour) != "P2D" || FormatDuration(90*time.Minute) != "PT5400S" {
		t.Error("durations")
	}
}
