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
//     change reschedules the event, which asks everybody again.
func Reconcile(stored, cur *ical.Calendar) bool {
	byKey := map[string]*ical.Component{}
	resched := false
	if stored != nil {
		for _, c := range events(stored) {
			byKey[davobj.RecurrenceKey(stored, c)] = c
		}
		resched = changedSignificantly(stored, cur)
	}
	changed := false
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
