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
		if err != nil || t.open || t.unexpanded {
			continue
		}
		if t.recur == nil {
			if !spend() {
				return out, false
			}
			add(t.start, t.end, tentative)
			continue
		}
		d := t.duration()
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
			add(v, v.Add(d), tentative)
		}
	}
	return out, true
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
