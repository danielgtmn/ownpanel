package sched

import (
	"sort"
	"strings"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
)

// Reconcile carries what the server keeps on its own from the stored
// version of an event (stored; nil when new) into the version a program
// stores (cur), and tells whether cur changed:
//
//   - the server's own attendee parameters (X-OWNPANEL-…) are those of the
//     stored version only; any a program sets is dropped;
//   - an attendee's reply applied since the program last read the event
//     (the reply stamp the program sent differs from the stored one) is
//     kept: PARTSTAT and SCHEDULE-STATUS stay those of the stored version
//     (RFC 6638 section 3.2.10: a program writing with a Schedule-Tag that
//     still matches may not have seen the attendees' replies), unless the
//     change reschedules the event, which asks everybody again;
//   - overrides the server made for answers to single occurrences (marked,
//     G5b-1b) stay the server's: a mark a program sets on another
//     component is dropped; a marked override the program left out is put
//     back unless the change reschedules or the occurrence is gone; one the
//     program sends with a significant change becomes the organiser's own
//     (no mark).
func Reconcile(stored, cur *ical.Calendar) bool {
	byKey := map[string]*ical.Component{}
	resched := false
	changed := false
	if stored != nil {
		for _, c := range events(stored) {
			byKey[davobj.RecurrenceKey(stored, c)] = c
		}
		if reconcileMarks(stored, byKey, cur) {
			changed = true
		}
		resched = changedSignificantly(stored, cur)
		if !resched && restoreOverrides(stored, cur) {
			changed = true
		}
	} else if reconcileMarks(nil, byKey, cur) {
		changed = true
	}
	for _, c := range events(cur) {
		sc := byKey[davobj.RecurrenceKey(cur, c)]
		list := c.Props[ical.PropAttendee]
		for i := range list {
			p := &list[i]
			before := paramsKey(p.Params)
			sent := p.Params.Get(paramReplyStamp)
			for k := range p.Params {
				if strings.HasPrefix(k, paramPrefixOwn) {
					delete(p.Params, k)
				}
			}
			var sa *ical.Prop
			if sc != nil {
				sa = attendeeIn(sc, Address(p.Value))
			}
			if sa != nil {
				for k, v := range sa.Params {
					if strings.HasPrefix(k, paramPrefixOwn) {
						p.Params[k] = append([]string(nil), v...)
					}
				}
				if st := sa.Params.Get(paramReplyStamp); st != "" && st != sent && !resched {
					p.Params.Set(ParamPartStat, partStat(sa))
					if v := sa.Params.Get(ParamScheduleStatus); v != "" {
						p.Params.Set(ParamScheduleStatus, v)
					}
				}
			}
			if paramsKey(p.Params) != before {
				changed = true
			}
		}
	}
	return changed
}

// reconcileMarks sets the marks of server-made overrides in cur from the
// stored components (by key, of storedCal): a component keeps the mark
// only when the stored one at its key has it and nothing significant
// changed; it tells whether cur changed.
func reconcileMarks(storedCal *ical.Calendar, stored map[string]*ical.Component, cur *ical.Calendar) bool {
	changed := false
	for _, c := range events(cur) {
		sc := stored[davobj.RecurrenceKey(cur, c)]
		want := sc != nil && marked(sc) && c.Props.Get(ical.PropRecurrenceID) != nil && !componentChanged(storedCal, sc, cur, c)
		switch {
		case want && !marked(c):
			c.Props.Set(&ical.Prop{Name: propReplyOverride, Params: ical.Params{}, Value: "1"})
			changed = true
		case !want && marked(c):
			c.Props.Del(propReplyOverride)
			changed = true
		}
	}
	return changed
}

// componentChanged tells whether the time, location, summary or status of
// two versions of one occurrence (a of calendar aCal, b of bCal) differ.
// Times compare as points in time, so a program writing the end another
// way (DTEND for DURATION) changes nothing.
func componentChanged(aCal *ical.Calendar, a *ical.Component, bCal *ical.Calendar, b *ical.Component) bool {
	as, ae, ok1 := davobj.Times(aCal, a)
	bs, be, ok2 := davobj.Times(bCal, b)
	if !ok1 || !ok2 || !as.Equal(bs) || !ae.Equal(be) {
		return true
	}
	for _, name := range significant {
		switch name {
		case ical.PropDateTimeStart, ical.PropDateTimeEnd, ical.PropDuration, ical.PropDue:
			continue
		}
		if propsKey(a, name) != propsKey(b, name) {
			return true
		}
	}
	return false
}

// restoreOverrides puts the server-made overrides of stored that cur left
// out back into cur, as long as their occurrence still exists in cur's
// master; it tells whether cur changed.
func restoreOverrides(stored, cur *ical.Calendar) bool {
	have := map[string]bool{}
	for _, c := range events(cur) {
		have[davobj.RecurrenceKey(cur, c)] = true
	}
	m := master(cur)
	if m == nil || m.Props.Get(ical.PropRecurrenceID) != nil {
		return false
	}
	changed := false
	for _, sc := range events(stored) {
		k := davobj.RecurrenceKey(stored, sc)
		if !marked(sc) || k == "" || have[k] || sc.Name != m.Name {
			continue
		}
		if _, _, ok := davobj.Occurrence(cur, m, k); !ok {
			continue
		}
		cur.Children = append(cur.Children, cloneComp(sc))
		have[k] = true
		changed = true
	}
	return changed
}

// ResetSequence sets the SEQUENCE of every component of an attendee's copy
// a program stores (cur) back to the stored copy's (G5b): attendee
// programs sometimes raise it, which would make the organiser's next
// update look older. A component the stored copy has not takes the
// stored master's. It tells whether cur changed.
func ResetSequence(stored, cur *ical.Calendar) bool {
	if stored == nil {
		return false
	}
	byKey := map[string]*ical.Component{}
	for _, c := range events(stored) {
		byKey[davobj.RecurrenceKey(stored, c)] = c
	}
	base := 0
	if m := master(stored); m != nil {
		base = seqOf(m)
	}
	changed := false
	for _, c := range events(cur) {
		want := base
		if sc := byKey[davobj.RecurrenceKey(cur, c)]; sc != nil {
			want = seqOf(sc)
		}
		if c.Props.Get(ical.PropSequence) == nil && want == 0 || c.Props.Get(ical.PropSequence) != nil && seqOf(c) == want {
			continue
		}
		setSeq(c, want)
		changed = true
	}
	return changed
}

// ReconcileAttendee keeps in an attendee's copy a program stores (cur)
// the other attendees' PARTSTAT of the stored copy (stored), which the
// server keeps in step with the organiser's (G5b): an attendee's program
// cannot change them, and one writing an older copy does not undo them.
// own tells the attendee's own addresses. It tells whether cur changed.
func ReconcileAttendee(stored, cur *ical.Calendar, own func(string) bool) bool {
	if stored == nil {
		return false
	}
	byKey := map[string]*ical.Component{}
	for _, c := range events(stored) {
		byKey[davobj.RecurrenceKey(stored, c)] = c
	}
	changed := false
	for _, c := range events(cur) {
		sc := byKey[davobj.RecurrenceKey(cur, c)]
		if sc == nil {
			continue
		}
		list := c.Props[ical.PropAttendee]
		for i := range list {
			a := Address(list[i].Value)
			if a == "" || own(a) {
				continue
			}
			sa := attendeeIn(sc, a)
			if sa == nil || partStat(sa) == partStat(&list[i]) {
				continue
			}
			list[i].Params.Set(ParamPartStat, partStat(sa))
			changed = true
		}
	}
	return changed
}

// DropForceReply removes SCHEDULE-FORCE-SEND from the ORGANIZER of an
// attendee's copy (RFC 6638 section 7.2: it is never stored); it tells
// whether there was one.
func DropForceReply(cal *ical.Calendar) bool {
	changed := false
	for _, c := range events(cal) {
		list := c.Props[ical.PropOrganizer]
		for i := range list {
			if list[i].Params.Get(ParamForceSend) != "" {
				list[i].Params.Del(ParamForceSend)
				changed = true
			}
		}
	}
	return changed
}

func paramsKey(p ical.Params) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + strings.Join(p[k], ",") + ";")
	}
	return b.String()
}
