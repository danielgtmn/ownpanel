package davobj

import (
	"bufio"
	"bytes"
	"sort"
	"strings"
	"time"

	"github.com/emersion/go-ical"
)

// Busy times (free/busy, RFC 4791 section 7.10 and RFC 6638 section 5) and
// writing calendars changed by the server (scheduling, G5a).

// Period is a busy time of an event.
type Period struct {
	Start, End time.Time
	// Tentative: the event is STATUS:TENTATIVE (FBTYPE=BUSY-TENTATIVE).
	Tentative bool
}

// BusyOptions are what BusyPeriods needs besides the calendar.
type BusyOptions struct {
	// Attendance tells how the calendar's owner takes part in an event
	// component: declined events are not busy, tentative ones (also those
	// not answered yet) are BUSY-TENTATIVE. nil: as organiser.
	Attendance func(c *ical.Component) (declined, tentative bool)
	// Budget is how many occurrences may still be computed, over all
	// objects of one request; BusyPeriods counts it down and stops at 0.
	// nil: no budget beyond MaxInstances per rule.
	Budget *int
	// Unexpanded: a rule that is not expanded (unsafeRule) is busy for its
	// whole span, from its start to its last possible end (for ever without
	// UNTIL), instead of giving no busy time. Rooms and equipment use it so
	// such a rule can never hide a booking.
	Unexpanded bool
}

// BusyPeriods returns the busy times of the events of a calendar object
// that overlap [qs, qe): events that are neither TRANSP:TRANSPARENT nor
// STATUS:CANCELLED nor declined by the owner, with their recurrences
// expanded within the bounds of the index (MaxInstances occurrences,
// horizonYears). Overridden occurrences count as their override says.
// Tasks, events without length and rules that are not expanded
// (unsafeRule) give no busy time. Times are in UTC; floating times are
// read as UTC. ok is false when the budget ran out (the periods are then
// incomplete).
func BusyPeriods(cal *ical.Calendar, qs, qe time.Time, o BusyOptions) (out []Period, ok bool) {
	tz := newTZ(cal)
	overridden := map[int64]bool{}
	for _, c := range cal.Children {
		if c.Name != CompEvent {
			continue
		}
		if p := c.Props.Get(ical.PropRecurrenceID); p != nil {
			if t, _, _, err := tz.parse(p); err == nil {
				overridden[t.Unix()] = true
			}
		}
	}
	spend := func() bool {
		if o.Budget == nil {
			return true
		}
		if *o.Budget <= 0 {
			return false
		}
		*o.Budget--
		return true
	}
	add := func(s, e time.Time, tentative bool) {
		if !e.After(s) || !s.Before(qe) || !e.After(qs) {
			return
		}
		out = append(out, Period{Start: s.UTC(), End: e.UTC(), Tentative: tentative})
	}
	for _, c := range cal.Children {
		if c.Name != CompEvent {
			continue
		}
		if strings.EqualFold(propValue(c, ical.PropTransparency), "TRANSPARENT") {
			continue
		}
		status := strings.ToUpper(propValue(c, ical.PropStatus))
		if status == "CANCELLED" {
			continue
		}
		tentative := status == "TENTATIVE"
		if o.Attendance != nil {
			declined, tent := o.Attendance(c)
			if declined {
				continue
			}
			tentative = tentative || tent
		}
		t, err := timingOf(c, tz)
		if err != nil || t.open {
			continue
		}
		if t.unexpanded {
			if o.Unexpanded {
				end := qe
				if !t.lastStart.IsZero() && t.lastStart.Add(t.duration()).Before(qe) {
					end = t.lastStart.Add(t.duration())
				}
				add(t.start, end, tentative)
			}
			continue
		}
		if t.recur == nil {
			if !spend() {
				return out, false
			}
			add(t.start, t.end, tentative)
			continue
		}
		next := t.recur.Iterator()
		for n := 0; n <= MaxInstances; n++ {
			v, more := next()
			if !more || !v.Before(qe) {
				break
			}
			if !spend() {
				return out, false
			}
			if overridden[v.Unix()] {
				continue
			}
			add(v, t.endOf(v), tentative)
		}
	}
	return out, true
}

// Shape is what decides whether a room or equipment can take an event,
// beyond its occurrences in a window.
type Shape struct {
	// Unexpanded: a component has a rule that is not expanded (sub-daily
	// with BYHOUR/BYMINUTE/BYSECOND, MINUTELY, SECONDLY).
	Unexpanded bool
	// Periods: an RDATE is a PERIOD (an occurrence of its own length).
	Periods bool
	// Floating: a date-time without time zone (DTSTART, DTEND, RDATE,
	// EXDATE, RECURRENCE-ID); dates (all-day) do not count.
	Floating bool
	// Longest is the longest single occurrence of any component (master,
	// overrides, PERIOD RDATEs), wherever it falls.
	Longest time.Duration
}

// ShapeOf reads the Shape of the events of cal.
func ShapeOf(cal *ical.Calendar) (Shape, error) {
	var s Shape
	tz := newTZ(cal)
	for _, c := range cal.Children {
		if c.Name != CompEvent {
			continue
		}
		t, err := timingOf(c, tz)
		if err != nil {
			return s, err
		}
		s.Unexpanded = s.Unexpanded || t.unexpanded
		if d := t.duration(); d > s.Longest {
			s.Longest = d
		}
		for k, e := range t.periodEnds {
			if d := e.Sub(time.Unix(k, 0)); d > s.Longest {
				s.Longest = d
			}
		}
		for _, name := range []string{ical.PropDateTimeStart, ical.PropDateTimeEnd, ical.PropRecurrenceDates,
			ical.PropExceptionDates, ical.PropRecurrenceID} {
			for _, p := range c.Props.Values(name) {
				if name == ical.PropRecurrenceDates && (strings.EqualFold(p.Params.Get(ical.ParamValue), "PERIOD") || strings.Contains(p.Value, "/")) {
					s.Periods = true
				}
				vt := strings.ToUpper(p.Params.Get(ical.ParamValue))
				if vt == "DATE" || vt == "" && len(strings.TrimSpace(p.Value)) == len(dateFormat) {
					continue
				}
				if p.Params.Get(ical.ParamTimezoneID) == "" && !strings.HasSuffix(strings.TrimSpace(strings.Split(p.Value, "/")[0]), "Z") {
					s.Floating = true
				}
			}
		}
	}
	return s, nil
}

func propValue(c *ical.Component, name string) string {
	if p := c.Props.Get(name); p != nil {
		return strings.TrimSpace(p.Value)
	}
	return ""
}

// MergePeriods sorts periods and joins those that overlap or touch; a
// tentative period inside a busy one goes, busy wins where they overlap.
func MergePeriods(in []Period) []Period {
	var busy, tent []Period
	for _, p := range in {
		if p.Tentative {
			tent = append(tent, p)
		} else {
			busy = append(busy, p)
		}
	}
	busy = join(busy)
	// Tentative times minus busy times.
	var rest []Period
	for _, p := range join(tent) {
		pieces := []Period{p}
		for _, b := range busy {
			var next []Period
			for _, q := range pieces {
				if !b.End.After(q.Start) || !q.End.After(b.Start) {
					next = append(next, q)
					continue
				}
				if q.Start.Before(b.Start) {
					next = append(next, Period{Start: q.Start, End: b.Start, Tentative: true})
				}
				if b.End.Before(q.End) {
					next = append(next, Period{Start: b.End, End: q.End, Tentative: true})
				}
			}
			pieces = next
		}
		rest = append(rest, pieces...)
	}
	out := append(busy, rest...)
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

func join(in []Period) []Period {
	if len(in) == 0 {
		return nil
	}
	sort.Slice(in, func(i, j int) bool { return in[i].Start.Before(in[j].Start) })
	out := []Period{in[0]}
	for _, p := range in[1:] {
		last := &out[len(out)-1]
		if !p.Start.After(last.End) {
			if p.End.After(last.End) {
				last.End = p.End
			}
			continue
		}
		out = append(out, p)
	}
	return out
}

// RecurrenceKey names a component of a calendar object among its
// siblings: "" for the master, else its RECURRENCE-ID as a point in time
// (so the same occurrence written in another zone has the same key), or
// the value as written when it cannot be read.
func RecurrenceKey(cal *ical.Calendar, c *ical.Component) string {
	p := c.Props.Get(ical.PropRecurrenceID)
	if p == nil {
		return ""
	}
	if t, _, _, err := newTZ(cal).parse(p); err == nil {
		return t.UTC().Format(dateTimeUTCFormat)
	}
	return strings.TrimSpace(p.Value)
}

// StartOf is when a component starts, in its zone; date is set for an
// all-day date. ok is false when it has no start that can be read.
func StartOf(cal *ical.Calendar, c *ical.Component) (t time.Time, date, ok bool) {
	p := c.Props.Get(ical.PropDateTimeStart)
	if p == nil {
		return t, false, false
	}
	t, date, _, err := newTZ(cal).parse(p)
	return t, date, err == nil
}

// EncodeCalendar writes a calendar the way CalendarWriter writes
// components: properties in name order, values as read, lines folded at 75
// octets.
func EncodeCalendar(cal *ical.Calendar) []byte {
	var b bytes.Buffer
	w := bufio.NewWriter(&b)
	writeComponent(w, cal.Component)
	w.Flush()
	return b.Bytes()
}
