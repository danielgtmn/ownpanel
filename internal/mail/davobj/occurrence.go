package davobj

import (
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-ical"
)

// Occurrence looks for the occurrence of the master component c of cal
// whose RecurrenceKey is key, expanding its recurrence up to the horizon
// (at most MaxInstances occurrences). It returns the occurrence's
// DTSTART and RECURRENCE-ID, written as c's DTSTART is (same zone, date or
// date-time), and its duration; ok is false when c has no such occurrence
// (no recurrence, an EXDATE, a rule that does not reach it, or one that is
// not expanded).
func Occurrence(cal *ical.Calendar, c *ical.Component, key string) (start ical.Prop, dur time.Duration, ok bool) {
	want, err := time.Parse(dateTimeUTCFormat, key)
	dtstart := c.Props.Get(ical.PropDateTimeStart)
	if err != nil || dtstart == nil || c.Props.Get(ical.PropRecurrenceID) != nil {
		return start, 0, false
	}
	t, err := timingOf(c, newTZ(cal))
	if err != nil || t.open || t.recur == nil || t.unexpanded {
		return start, 0, false
	}
	next := t.recur.Iterator()
	for n := 0; n < MaxInstances; n++ {
		v, more := next()
		if !more || v.After(want) {
			break
		}
		if v.Equal(want) {
			return formatLike(dtstart, v), t.duration(), true
		}
	}
	return start, 0, false
}

// Times are when a single component (an override, or an event without
// recurrence) starts and ends, however its end is written (DTEND,
// DURATION or DUE); ok is false when they cannot be read.
func Times(cal *ical.Calendar, c *ical.Component) (start, end time.Time, ok bool) {
	t, err := timingOf(c, newTZ(cal))
	if err != nil || t.open {
		return start, end, false
	}
	return t.start, t.end, true
}

// formatLike writes t as the DATE or DATE-TIME property p is written: a
// date, a time in UTC, or a time in p's zone (or floating).
func formatLike(p *ical.Prop, t time.Time) ical.Prop {
	out := ical.Prop{Name: p.Name, Params: ical.Params{}}
	for _, k := range []string{ical.ParamTimezoneID, ical.ParamValue} {
		if v := p.Params.Get(k); v != "" {
			out.Params.Set(k, v)
		}
	}
	v := strings.TrimSpace(p.Value)
	switch {
	case strings.EqualFold(p.Params.Get(ical.ParamValue), "DATE") || len(v) == len(dateFormat):
		out.Value = t.Format(dateFormat)
	case strings.HasSuffix(v, "Z"):
		out.Value = t.UTC().Format(dateTimeUTCFormat)
	default:
		out.Value = t.Format(dateTimeFormat)
	}
	return out
}

// FormatDuration writes a duration as a DURATION value (RFC 5545 section
// 3.3.6): whole days as days, else seconds.
func FormatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d%(24*time.Hour) == 0 && d > 0 {
		return "P" + strconv.FormatInt(int64(d/(24*time.Hour)), 10) + "D"
	}
	return "PT" + strconv.FormatInt(int64(d/time.Second), 10) + "S"
}
