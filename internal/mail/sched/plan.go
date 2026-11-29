package sched

import (
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
)

// Outgoing is one iTIP message to send: its method, the addresses it goes
// to and the calendar it carries.
type Outgoing struct {
	Method string
	To     []string
	Cal    *ical.Calendar
	// Update: a REQUEST that changes an invitation sent before.
	Update bool
}

// Plan is what a change of an organiser's event sends.
type Plan struct {
	Messages []Outgoing
	// Added are the attendees new in this change, Removed those no longer
	// in it, Forced those asked again with SCHEDULE-FORCE-SEND=REQUEST.
	Added, Removed, Forced []string
	// Everyone: the change reschedules or cancels the event, so it goes to
	// every attendee.
	Everyone bool
	// raise is the SEQUENCE the stored event gets (0: unchanged); force
	// tells that SCHEDULE-FORCE-SEND goes from it, forced lists those
	// sent to because of it.
	raise  int
	force  bool
	forced []string
}

// Recipients are the addresses of all messages of the plan, once each.
func (p Plan) Recipients() []string {
	var out []string
	for _, m := range p.Messages {
		for _, a := range m.To {
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}

// Keep leaves in the plan's messages only the recipients keep accepts and
// drops messages left without any (G5b: attendees inside the
// organisation are not mailed, their copies are kept in step instead).
func (p *Plan) Keep(keep func(addr string) bool) {
	msgs := p.Messages[:0]
	for _, m := range p.Messages {
		to := slices.DeleteFunc(slices.Clone(m.To), func(a string) bool { return !keep(a) })
		if len(to) == 0 {
			continue
		}
		m.To = to
		msgs = append(msgs, m)
	}
	p.Messages = msgs
}

// Changes tells whether Apply changes the stored event.
func (p Plan) Changes() bool { return p.raise > 0 || p.force }

// Apply makes the stored event what the plan's messages say: SEQUENCE
// raised where the program did not, SCHEDULE-FORCE-SEND removed (RFC 6638
// section 7.2). Only call it when the messages are sent.
func (p Plan) Apply(cur *ical.Calendar) {
	for _, c := range events(cur) {
		if p.raise > 0 && seqOf(c) < p.raise {
			setSeq(c, p.raise)
		}
		list := c.Props[ical.PropAttendee]
		for i := range list {
			list[i].Params.Del(ParamForceSend)
			if slices.Contains(p.forced, Address(list[i].Value)) {
				list[i].Params.Del(paramNotInvited)
			}
		}
	}
}

// MarkNotInvited marks attendees of cal as added without an invitation
// (see paramNotInvited).
func MarkNotInvited(cal *ical.Calendar, addrs []string) {
	for _, c := range events(cal) {
		list := c.Props[ical.PropAttendee]
		for i := range list {
			if slices.Contains(addrs, Address(list[i].Value)) {
				list[i].Params.Set(paramNotInvited, "TRUE")
			}
		}
	}
}

// Attendees are the attendees the server schedules for: every ATTENDEE of
// any component with a mail address, not the organiser, without
// SCHEDULE-AGENT=CLIENT or NONE and not marked as never invited, in order.
func Attendees(cal *ical.Calendar) []string {
	org, _ := Organizer(cal)
	var out []string
	for _, c := range events(cal) {
		for _, p := range c.Props.Values(ical.PropAttendee) {
			a := Address(p.Value)
			if a == "" || a == org || !serverAgent(&p) || p.Params.Get(paramNotInvited) != "" || slices.Contains(out, a) {
				continue
			}
			out = append(out, a)
		}
	}
	return out
}

// OrganizerSchedules tells whether the server schedules an event for its
// organiser: it has an ORGANIZER whose SCHEDULE-AGENT is the server's.
func OrganizerSchedules(cal *ical.Calendar) bool {
	_, p := Organizer(cal)
	return p != nil && serverAgent(p)
}

// significant are the properties whose change sends the invitation to
// everybody again (RFC 5546 section 2.1.4 calls such changes
// rescheduling; LOCATION and SUMMARY are added as people expect).
var significant = []string{ical.PropDateTimeStart, ical.PropDateTimeEnd, ical.PropDuration, ical.PropDue,
	ical.PropRecurrenceRule, ical.PropRecurrenceDates, ical.PropExceptionDates, ical.PropLocation, ical.PropSummary, ical.PropStatus}

func propsKey(c *ical.Component, name string) string {
	var b strings.Builder
	for _, p := range c.Props.Values(name) {
		b.WriteString(strings.ToUpper(p.Params.Get(ical.ParamTimezoneID)))
		b.WriteByte(';')
		b.WriteString(strings.ToUpper(p.Params.Get(ical.ParamValue)))
		b.WriteByte(':')
		b.WriteString(strings.TrimSpace(p.Value))
		b.WriteByte('\n')
	}
	return b.String()
}

// changedSignificantly tells whether the date, time, recurrence, location,
// summary or status of any occurrence changed, or occurrences were added
// or removed. Overrides the server made for answers (marked) count on
// neither side: their appearance or loss is no change of the event.
func changedSignificantly(old, cur *ical.Calendar) bool {
	byKey := func(cal *ical.Calendar) map[string]*ical.Component {
		m := map[string]*ical.Component{}
		for _, c := range events(cal) {
			if marked(c) {
				continue
			}
			m[davobj.RecurrenceKey(cal, c)] = c
		}
		return m
	}
	o, n := byKey(old), byKey(cur)
	if len(o) != len(n) {
		return true
	}
	for k, nc := range n {
		oc, ok := o[k]
		if !ok {
			return true
		}
		for _, name := range significant {
			if propsKey(oc, name) != propsKey(nc, name) {
				return true
			}
		}
	}
	return false
}

// PlanOrganizer compares an organiser's event before (old; nil when new)
// and after a change (cur; nil when deleted) and returns what to send:
//
//   - REQUEST to new attendees, and to all when date, time, recurrence,
//     location or summary changed (then SEQUENCE is raised unless the
//     program did), and to those marked SCHEDULE-FORCE-SEND=REQUEST;
//   - CANCEL to removed attendees, and to all when the event is deleted or
//     cancelled (unless it was cancelled already).
//
// Neither calendar is changed; Apply changes cur once the messages go.
func PlanOrganizer(old, cur *ical.Calendar, now time.Time) Plan {
	var p Plan
	if old != nil && !OrganizerSchedules(old) {
		old = nil
	}
	if cur == nil {
		if old == nil || Cancelled(old) {
			return p
		}
		if to := Attendees(old); len(to) > 0 {
			m := clone(old)
			mc := master(m)
			setSeq(mc, maxSeq(old)+1)
			mc.Props.SetText(ical.PropStatus, "CANCELLED")
			p.Messages = append(p.Messages, Outgoing{Method: MethodCancel, To: to, Cal: newMessage(MethodCancel, m, []*ical.Component{mc}, now)})
		}
		return p
	}
	if !OrganizerSchedules(cur) {
		return p
	}
	all := Attendees(cur)
	var before []string
	if old != nil {
		before = Attendees(old)
	}
	var added, removed, forced []string
	for _, a := range all {
		if !slices.Contains(before, a) {
			added = append(added, a)
		}
	}
	for _, a := range before {
		if !slices.Contains(all, a) {
			removed = append(removed, a)
		}
	}
	org, _ := Organizer(cur)
	for _, c := range events(cur) {
		for _, at := range c.Props.Values(ical.PropAttendee) {
			if at.Params.Get(ParamForceSend) != "" {
				p.force = true
				if strings.EqualFold(at.Params.Get(ParamForceSend), "REQUEST") {
					if a := Address(at.Value); a != "" && a != org && serverAgent(&at) && !slices.Contains(forced, a) {
						forced = append(forced, a)
					}
				}
			}
		}
	}
	p.Added, p.Removed, p.forced, p.Forced = added, removed, forced, forced
	nowCancelled := Cancelled(cur) && (old == nil || !Cancelled(old))
	everyone := old != nil && changedSignificantly(old, cur) || nowCancelled
	p.Everyone = everyone
	if everyone && old != nil && maxSeq(cur) <= maxSeq(old) {
		p.raise = maxSeq(old) + 1
	}
	sent := clone(cur)
	p.Apply(sent)
	switch {
	case Cancelled(cur) && !nowCancelled:
		// Cancelled before: nothing more to say.
	case nowCancelled:
		if len(all) > 0 {
			p.Messages = append(p.Messages, Outgoing{Method: MethodCancel, To: all, Cal: newMessage(MethodCancel, sent, events(sent), now)})
		}
	default:
		to := added
		if everyone {
			to = all
		}
		for _, a := range forced {
			if !slices.Contains(to, a) {
				to = append(to, a)
			}
		}
		if len(to) > 0 {
			p.Messages = append(p.Messages, Outgoing{Method: MethodRequest, To: to, Cal: newMessage(MethodRequest, sent, events(sent), now),
				Update: old != nil && len(Attendees(old)) > 0 && !onlyNew(to, added)})
		}
	}
	if len(removed) > 0 && !Cancelled(cur) {
		m := clone(old)
		mc := master(m)
		setSeq(mc, max(maxSeq(old), maxSeq(sent))+1)
		mc.Props.SetText(ical.PropStatus, "CANCELLED")
		var keep []ical.Prop
		for _, at := range mc.Props.Values(ical.PropAttendee) {
			if slices.Contains(removed, Address(at.Value)) {
				keep = append(keep, at)
			}
		}
		mc.Props[ical.PropAttendee] = keep
		p.Messages = append(p.Messages, Outgoing{Method: MethodCancel, To: removed, Cal: newMessage(MethodCancel, m, []*ical.Component{mc}, now)})
	}
	return p
}

func onlyNew(to, added []string) bool {
	for _, a := range to {
		if !slices.Contains(added, a) {
			return false
		}
	}
	return true
}

// PlanAttendee compares an attendee's copy of an event organised by
// someone else before (old; nil when new) and after a change (cur; nil
// when deleted). own tells the attendee's own addresses. It returns the
// REPLY to send and the attendee address it comes from, or nil:
//
//   - a change of the attendee's PARTSTAT (for the whole event or single
//     occurrences) replies with the new one;
//   - a deletion replies DECLINED unless the event was cancelled or
//     declined already.
func PlanAttendee(old, cur *ical.Calendar, own func(string) bool, now time.Time) (*Outgoing, string) {
	ref := cur
	if ref == nil {
		ref = old
	}
	if ref == nil {
		return nil, ""
	}
	org, orgProp := Organizer(ref)
	if org == "" || own(org) || orgProp == nil {
		return nil, ""
	}
	me := ""
	for _, c := range events(ref) {
		for _, at := range c.Props.Values(ical.PropAttendee) {
			if a := Address(at.Value); a != "" && own(a) {
				if !serverAgent(&at) {
					return nil, ""
				}
				me = a
				break
			}
		}
		if me != "" {
			break
		}
	}
	if me == "" {
		return nil, ""
	}
	var replies []*ical.Component
	if cur == nil {
		if Cancelled(old) {
			return nil, ""
		}
		mc := master(old)
		at := attendeeIn(mc, me)
		if at == nil || partStat(at) == "DECLINED" {
			return nil, ""
		}
		replies = append(replies, replyComp(mc, me, "DECLINED"))
	} else {
		// SCHEDULE-FORCE-SEND=REPLY on the ORGANIZER answers again.
		force := strings.EqualFold(orgProp.Params.Get(ParamForceSend), MethodReply)
		prev := map[string]string{}
		prevSeq := map[string]int{}
		oldMaster, oldMasterSeq := "", 0
		if old != nil {
			for _, c := range events(old) {
				if at := attendeeIn(c, me); at != nil {
					k := davobj.RecurrenceKey(old, c)
					prev[k], prevSeq[k] = partStat(at), seqOf(c)
					if k == "" {
						oldMaster, oldMasterSeq = partStat(at), seqOf(c)
					}
				}
			}
		}
		for _, c := range events(cur) {
			at := attendeeIn(c, me)
			if at == nil {
				continue
			}
			k := davobj.RecurrenceKey(cur, c)
			before, ok := prev[k]
			seq := prevSeq[k]
			if !ok {
				before, seq = oldMaster, oldMasterSeq
			}
			if before == "" {
				before = "NEEDS-ACTION"
			}
			// NEEDS-ACTION answers nothing; a raised SEQUENCE is the
			// organiser's update arriving (the program resets the answer),
			// not the attendee answering.
			if old != nil && seqOf(c) > seq {
				continue
			}
			if ps := partStat(at); force && ps != "NEEDS-ACTION" || ps != before && ps != "NEEDS-ACTION" {
				replies = append(replies, replyComp(c, me, ps))
			}
		}
		// An occurrence the attendee took out of their copy (a new EXDATE)
		// is declined (G5b).
		if old != nil {
			replies = append(replies, exdateReplies(old, cur, me)...)
		}
	}
	if len(replies) == 0 {
		return nil, ""
	}
	cal := newMessage(MethodReply, ref, replies, now)
	return &Outgoing{Method: MethodReply, To: []string{org}, Cal: cal}, me
}

// exdateValues are the EXDATE values of a component, each with the
// parameters of its property.
func exdateValues(c *ical.Component) map[string]ical.Prop {
	out := map[string]ical.Prop{}
	if c == nil {
		return out
	}
	for _, p := range c.Props.Values(ical.PropExceptionDates) {
		for _, v := range strings.Split(p.Value, ",") {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			key := strings.ToUpper(p.Params.Get(ical.ParamTimezoneID)) + ";" + v
			out[key] = ical.Prop{Name: p.Name, Params: p.Params, Value: v}
		}
	}
	return out
}

// exdateReplies are the DECLINED answers for occurrences the attendee me
// took out of the series (EXDATEs in cur's master that old's has not).
func exdateReplies(old, cur *ical.Calendar, me string) []*ical.Component {
	om, cm := master(old), master(cur)
	if om == nil || cm == nil || om.Props.Get(ical.PropRecurrenceID) != nil || cm.Props.Get(ical.PropRecurrenceID) != nil || attendeeIn(cm, me) == nil {
		return nil
	}
	before := exdateValues(om)
	now := exdateValues(cm)
	keys := make([]string, 0, len(now))
	for k := range now {
		if _, ok := before[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var out []*ical.Component
	for _, k := range keys {
		ex := now[k]
		n := replyComp(cm, me, "DECLINED")
		for _, name := range []string{ical.PropDateTimeStart, ical.PropDateTimeEnd, ical.PropDuration, ical.PropDue} {
			n.Props.Del(name)
		}
		rid := ical.Prop{Name: ical.PropRecurrenceID, Params: ical.Params{}, Value: ex.Value}
		for _, param := range []string{ical.ParamTimezoneID, ical.ParamValue} {
			if v := ex.Params.Get(param); v != "" {
				rid.Params.Set(param, v)
			}
		}
		n.Props.Set(&rid)
		out = append(out, n)
	}
	return out
}

// replyComp is the part of a REPLY for one component: what identifies the
// event and occurrence, its time and summary, the organiser and only the
// replying attendee.
func replyComp(c *ical.Component, me, partstat string) *ical.Component {
	n := ical.NewComponent(c.Name)
	for _, name := range []string{ical.PropUID, ical.PropRecurrenceID, ical.PropSequence, ical.PropOrganizer,
		ical.PropDateTimeStart, ical.PropDateTimeEnd, ical.PropDuration, ical.PropDue, ical.PropSummary} {
		if list := c.Props.Values(name); len(list) > 0 {
			p := list[0]
			params := make(ical.Params, len(p.Params))
			for k, v := range p.Params {
				params[k] = append([]string(nil), v...)
			}
			n.Props.Set(&ical.Prop{Name: p.Name, Params: params, Value: p.Value})
		}
	}
	at := attendeeIn(c, me)
	a := ical.Prop{Name: ical.PropAttendee, Params: ical.Params{}, Value: at.Value}
	if cn := at.Params.Get(ical.ParamCommonName); cn != "" {
		a.Params.Set(ical.ParamCommonName, cn)
	}
	a.Params.Set(ParamPartStat, partstat)
	n.Props.Set(&a)
	return n
}
