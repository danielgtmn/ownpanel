package sched

import (
	"bytes"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Scheduling between mailboxes of one organisation
// (wiki/Groupware-Architecture.md, G5b-1a). An attendee whose address
// resolves to a mailbox of the organiser's organisation is not mailed: the
// server keeps a copy of the event in the attendee's calendar in step with
// the organiser's (deliver jobs), and the attendee's answer goes straight
// into the organiser's copy (reply jobs). Everything else (other
// organisations on this server, groups, the outside) stays iMIP (G5a).

// Limits of scheduling between mailboxes.
const (
	// MaxCopyBytes bounds a copy in an attendee's calendar (and the content
	// of a job); larger ones are not delivered (5.1).
	MaxCopyBytes = storage.MaxSchedBody
	// MaxNewCopies new copies per (organiser, recipient) per day; updates of
	// existing copies do not count.
	MaxNewCopies = 50
	// MaxRefreshAttendees: events with more internal attendees get no
	// refresh; their copies get the answers with the organiser's next
	// change.
	MaxRefreshAttendees = 20
)

// ResultSkipped is a recipient a job did not change anything for (an older
// update, a deleted copy that is not invited again).
const ResultSkipped = "skipped"

// KeySchedCopies + organiser storage id + ":" + recipient storage id:
// one send log entry per new copy (MaxNewCopies).
const KeySchedCopies = "schedcopy:"

// Internal is the mailbox an attendee address of an event of owner (the
// calendar's owner: the organiser mailbox) is delivered to inside the
// organisation: the mailbox itself, or the one mailbox an alias leads to
// alone, of owner's organisation. nil for every other address, and for
// those that lead to owner itself (an organiser's alias in the attendee
// list is left alone).
func Internal(dir *directory.Directory, owner *config.Mailbox, addr string) *config.Mailbox {
	m := mailboxOf(dir, addr)
	if m == nil || m.StorageID == owner.StorageID {
		return nil
	}
	o1, ok1 := dir.OrganisationOf(owner.StorageID)
	o2, ok2 := dir.OrganisationOf(m.StorageID)
	if !ok1 || !ok2 || o1 != o2 {
		return nil
	}
	return m
}

// Own tells whether addr leads to owner itself.
func Own(dir *directory.Directory, owner *config.Mailbox, addr string) bool {
	m := mailboxOf(dir, addr)
	return m != nil && m.StorageID == owner.StorageID
}

// InternalPlan is what a change of an organiser's event does inside the
// organisation: the attendees whose copies get the event (Request; Create
// set for those that may get a new copy) and those whose copies are
// cancelled (Cancel, attendees removed or the whole event deleted).
type InternalPlan struct {
	Request []storage.SchedRecipient
	// Book are the rooms and equipment among the attendees getting the
	// event (G5b-2): each gets a book job instead of a copy.
	Book   []storage.SchedRecipient
	Cancel []storage.SchedRecipient
	// cancelMsg is the CANCEL sent to Cancel.
	cancelMsg *ical.Calendar
}

// Recipients are the addresses of the plan, once each.
func (p InternalPlan) Recipients() []string {
	var out []string
	for _, r := range append(p.Delivered(), p.Cancel...) {
		if !slices.Contains(out, r.Address) {
			out = append(out, r.Address)
		}
	}
	return out
}

// Delivered are the recipients that get the event: Request and Book.
func (p InternalPlan) Delivered() []storage.SchedRecipient {
	return append(slices.Clone(p.Request), p.Book...)
}

// Empty tells whether the plan delivers nothing.
func (p InternalPlan) Empty() bool {
	return len(p.Request) == 0 && len(p.Book) == 0 && len(p.Cancel) == 0
}

// PlanInternal is the internal part of a change of an event organised by
// owner from old (nil when new) to cur (nil when deleted), with plan the
// iMIP plan of the same change (PlanOrganizer). Every change of the
// organiser's data reaches the copies (a change that is no reschedule
// silently); new attendees, a reschedule and SCHEDULE-FORCE-SEND=REQUEST
// may create copies, a deletion or removed attendees cancel them.
func PlanInternal(dir *directory.Directory, owner *config.Mailbox, old, cur *ical.Calendar, plan Plan, now time.Time) InternalPlan {
	var p InternalPlan
	if old != nil && !OrganizerSchedules(old) {
		old = nil
	}
	resource := map[string]bool{}
	rcpt := func(a string) (storage.SchedRecipient, bool) {
		m := Internal(dir, owner, a)
		if m == nil {
			return storage.SchedRecipient{}, false
		}
		resource[a] = m.Resource()
		return storage.SchedRecipient{Address: a, SID: m.StorageID, Result: storage.ResultPending}, true
	}
	if cur == nil {
		if old == nil || Cancelled(old) {
			return p
		}
		for _, a := range Attendees(old) {
			if r, ok := rcpt(a); ok {
				r.Announce = true
				p.Cancel = append(p.Cancel, r)
			}
		}
		if len(p.Cancel) > 0 {
			p.cancelMsg = cancelMessage(old, nil, now)
		}
		return p
	}
	if !OrganizerSchedules(cur) {
		return p
	}
	if old != nil && !organiserDataChanged(old, cur) && len(plan.Added) == 0 && len(plan.Forced) == 0 {
		return p
	}
	cancelled := Cancelled(cur)
	for _, a := range Attendees(cur) {
		r, ok := rcpt(a)
		if !ok {
			continue
		}
		// A new invitation, a reschedule and a cancellation are announced
		// (plan.Everyone holds for the last two); other changes reach the
		// copy silently.
		r.Announce = old == nil || plan.Everyone || slices.Contains(plan.Added, a) || slices.Contains(plan.Forced, a)
		r.Create = !cancelled && r.Announce
		if resource[a] {
			p.Book = append(p.Book, r)
		} else {
			p.Request = append(p.Request, r)
		}
	}
	if old != nil && !cancelled {
		var removed []string
		for _, a := range plan.Removed {
			if r, ok := rcpt(a); ok {
				r.Announce = true
				p.Cancel = append(p.Cancel, r)
				removed = append(removed, a)
			}
		}
		if len(removed) > 0 {
			p.cancelMsg = cancelMessage(old, removed, now)
		}
	}
	return p
}

// cancelMessage is the CANCEL of old for attendees only (all when nil),
// with the next SEQUENCE.
func cancelMessage(old *ical.Calendar, only []string, now time.Time) *ical.Calendar {
	m := clone(old)
	mc := master(m)
	setSeq(mc, maxSeq(old)+1)
	mc.Props.SetText(ical.PropStatus, "CANCELLED")
	if only != nil {
		var keep []ical.Prop
		for _, at := range mc.Props.Values(ical.PropAttendee) {
			if slices.Contains(only, Address(at.Value)) {
				keep = append(keep, at)
			}
		}
		mc.Props[ical.PropAttendee] = keep
	}
	return newMessage(MethodCancel, m, []*ical.Component{mc}, now)
}

// Jobs are the deliver jobs of the plan: the event as stored (cur, nil when
// deleted) to Request, the cancellation to Cancel. They fail with
// storage.ErrSchedBody when the event is larger than MaxCopyBytes.
//
// Book jobs come first, one per resource, so the request handler can run
// them before it answers (jobs of an event run in order).
func (p InternalPlan) Jobs(owner, actor, uid string, cur *ical.Calendar) ([]storage.SchedJob, error) {
	var jobs []storage.SchedJob
	if len(p.Delivered()) > 0 && cur != nil && len(Encode(cur)) > MaxCopyBytes {
		return nil, storage.ErrSchedBody
	}
	if cur != nil {
		for _, r := range p.Book {
			jobs = append(jobs, storage.SchedJob{Kind: storage.SchedBook, OrganiserSID: owner, UID: uid, ActorSID: actor, SourceSID: owner,
				Method: MethodRequest, Body: Encode(cur), Recipients: []storage.SchedRecipient{r}})
		}
	}
	if len(p.Request) > 0 && cur != nil {
		body := Encode(cur)
		jobs = append(jobs, storage.SchedJob{Kind: storage.SchedDeliver, OrganiserSID: owner, UID: uid, ActorSID: actor, SourceSID: owner,
			Method: MethodRequest, Body: body, Recipients: p.Request})
	}
	if len(p.Cancel) > 0 && p.cancelMsg != nil {
		body := Encode(p.cancelMsg)
		if len(body) > MaxCopyBytes {
			return nil, storage.ErrSchedBody
		}
		jobs = append(jobs, storage.SchedJob{Kind: storage.SchedDeliver, OrganiserSID: owner, UID: uid, ActorSID: actor, SourceSID: owner,
			Method: MethodCancel, Body: body, Recipients: p.Cancel})
	}
	return jobs, nil
}

// organiserDataChanged tells whether anything an attendee's copy shows
// changed between two versions of an organiser's event (the server's own
// parameters and the organiser's alarms do not count).
func organiserDataChanged(old, cur *ical.Calendar) bool {
	norm := func(cal *ical.Calendar) []byte {
		c := clone(cal)
		for _, e := range events(c) {
			clean(e)
			e.Props.Del(ical.PropDateTimeStamp)
		}
		return Encode(c)
	}
	return !bytes.Equal(norm(old), norm(cur))
}

// ReplyJob is the reply job of an attendee's answer (reply, from
// PlanAttendee) to the organiser mailbox org: it applies to org's copy
// when it runs. source is the attendee's mailbox, actor the signed-in one;
// sentBy (a holder answering for a shared mailbox) goes into the reply's
// SENT-BY. The job carries only what identifies the answer (replyBody),
// and a waiting reply of the same mailbox to the same event takes it in
// (MergeReplies) instead of a new job being added.
func ReplyJob(reply Outgoing, org *config.Mailbox, orgAddr, source, actor, sentBy string) storage.SchedJob {
	body := Encode(replyBody(reply.Cal, sentBy))
	return storage.SchedJob{Kind: storage.SchedReply, OrganiserSID: org.StorageID, UID: UID(reply.Cal), ActorSID: actor, SourceSID: source,
		Method: MethodReply, Body: body, Recipients: []storage.SchedRecipient{{Address: orgAddr, SID: org.StorageID, Result: storage.ResultPending}},
		Coalesce: func(prev []byte) []byte { return MergeReplies(prev, body) }}
}

// replyBody is a REPLY reduced to what identifies each answer: UID,
// RECURRENCE-ID, SEQUENCE, DTSTAMP, the ORGANIZER's address and the
// replying ATTENDEE with PARTSTAT (and SENT-BY), with the time zones the
// RECURRENCE-IDs name. Nothing an attendee's program writes into the copy
// besides that can grow it.
func replyBody(src *ical.Calendar, sentBy string) *ical.Calendar {
	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropVersion, "2.0")
	cal.Props.SetText(ical.PropProductID, davobj.ProdID)
	cal.Props.SetText(ical.PropMethod, MethodReply)
	tzids := map[string]bool{}
	var comps []*ical.Component
	for _, c := range events(src) {
		n := ical.NewComponent(c.Name)
		for _, name := range []string{ical.PropUID, ical.PropSequence, ical.PropDateTimeStamp} {
			if p := c.Props.Get(name); p != nil {
				n.Props.Set(&ical.Prop{Name: name, Params: ical.Params{}, Value: p.Value})
			}
		}
		if p := c.Props.Get(ical.PropRecurrenceID); p != nil {
			rid := &ical.Prop{Name: ical.PropRecurrenceID, Params: ical.Params{}, Value: p.Value}
			for _, param := range []string{ical.ParamTimezoneID, ical.ParamValue} {
				if v := p.Params.Get(param); v != "" {
					rid.Params.Set(param, v)
				}
			}
			if tz := p.Params.Get(ical.ParamTimezoneID); tz != "" {
				tzids[tz] = true
			}
			n.Props.Set(rid)
		}
		if p := c.Props.Get(ical.PropOrganizer); p != nil {
			n.Props.Set(&ical.Prop{Name: ical.PropOrganizer, Params: ical.Params{}, Value: p.Value})
		}
		if list := c.Props.Values(ical.PropAttendee); len(list) == 1 {
			at := &ical.Prop{Name: ical.PropAttendee, Params: ical.Params{}, Value: list[0].Value}
			at.Params.Set(ParamPartStat, partStat(&list[0]))
			if sentBy != "" {
				at.Params.Set(paramSentBy, "mailto:"+sentBy)
			}
			n.Props.Set(at)
		}
		comps = append(comps, n)
	}
	for _, c := range src.Children {
		if c.Name == ical.CompTimezone && tzids[propText(c, ical.PropTimezoneID)] {
			cal.Children = append(cal.Children, cloneComp(c))
		}
	}
	cal.Children = append(cal.Children, comps...)
	return cal
}

const paramSentBy = "SENT-BY"

// MergeReplies joins a waiting reply (prev) and a newer one (next) of the
// same attendee to the same event: next's answers, and prev's for the
// occurrences next does not answer.
func MergeReplies(prev, next []byte) []byte {
	p, err1 := davobj.DecodeCalendar(prev)
	n, err2 := davobj.DecodeCalendar(next)
	if err1 != nil || err2 != nil {
		return next
	}
	have := map[string]bool{}
	tz := map[string]bool{}
	for _, c := range n.Children {
		switch c.Name {
		case ical.CompTimezone:
			tz[propText(c, ical.PropTimezoneID)] = true
		case davobj.CompEvent, davobj.CompToDo:
			have[davobj.RecurrenceKey(n, c)] = true
		}
	}
	for _, c := range p.Children {
		switch c.Name {
		case ical.CompTimezone:
			if !tz[propText(c, ical.PropTimezoneID)] {
				tz[propText(c, ical.PropTimezoneID)] = true
				n.Children = append([]*ical.Component{cloneComp(c)}, n.Children...)
			}
		case davobj.CompEvent, davobj.CompToDo:
			if k := davobj.RecurrenceKey(p, c); !have[k] {
				have[k] = true
				n.Children = append(n.Children, cloneComp(c))
			}
		}
	}
	return Encode(n)
}

// RefreshJob is the refresh of the copies of an event of organiser org
// after an answer changed org's copy (cal), or nil when there is nothing
// to refresh: no internal attendee but the one who answered (replier), or
// more than MaxRefreshAttendees.
func RefreshJob(dir *directory.Directory, org *config.Mailbox, cal *ical.Calendar, replier string) []storage.SchedJob {
	n, others := 0, 0
	for _, a := range Attendees(cal) {
		if Internal(dir, org, a) == nil {
			continue
		}
		n++
		if a != replier {
			others++
		}
	}
	if others == 0 || n > MaxRefreshAttendees {
		return nil
	}
	return []storage.SchedJob{{Kind: storage.SchedRefresh, OrganiserSID: org.StorageID, UID: UID(cal), ActorSID: org.StorageID, SourceSID: org.StorageID,
		Method: MethodRequest}}
}

func cloneProps(list []ical.Prop) []ical.Prop {
	out := make([]ical.Prop, len(list))
	for i, p := range list {
		params := make(ical.Params, len(p.Params))
		for k, v := range p.Params {
			params[k] = append([]string(nil), v...)
		}
		out[i] = ical.Prop{Name: p.Name, Params: params, Value: p.Value}
	}
	return out
}

// lists tells whether component c lists attendee addr.
func lists(c *ical.Component, addr string) bool { return attendeeIn(c, addr) != nil }

// CopyFor is attendee addr's copy of the organiser's event org: only the
// components that list addr (a master that lists them with the overrides
// that do, the overrides that do not becoming EXDATEs of the master; or
// only the overrides that list them), cleaned of what only the organiser
// sees (scheduling parameters, the server's own values, alarms, inline
// attachments). nil when no component lists addr.
func CopyFor(org *ical.Calendar, addr string) *ical.Calendar {
	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropVersion, "2.0")
	cal.Props.SetText(ical.PropProductID, davobj.ProdID)
	for _, c := range org.Children {
		if c.Name == ical.CompTimezone {
			cal.Children = append(cal.Children, cloneComp(c))
		}
	}
	var m *ical.Component
	for _, c := range events(org) {
		if c.Props.Get(ical.PropRecurrenceID) == nil {
			m = c
		}
	}
	masterListed := m != nil && lists(m, addr)
	var comps []*ical.Component
	var exdates []ical.Prop
	for _, c := range events(org) {
		rid := c.Props.Get(ical.PropRecurrenceID)
		switch {
		case lists(c, addr):
			comps = append(comps, cleanCopy(c))
		case rid != nil && masterListed:
			ex := ical.Prop{Name: ical.PropExceptionDates, Params: ical.Params{}, Value: rid.Value}
			for _, param := range []string{ical.ParamTimezoneID, ical.ParamValue} {
				if v := rid.Params.Get(param); v != "" {
					ex.Params.Set(param, v)
				}
			}
			exdates = append(exdates, ex)
		}
	}
	if len(comps) == 0 {
		return nil
	}
	if masterListed {
		for _, c := range comps {
			if c.Props.Get(ical.PropRecurrenceID) == nil {
				c.Props[ical.PropExceptionDates] = append(c.Props[ical.PropExceptionDates], exdates...)
			}
		}
	}
	cal.Children = append(cal.Children, comps...)
	return cal
}

// cleanCopy is a component of the organiser's event as an attendee's copy
// carries it.
func cleanCopy(c *ical.Component) *ical.Component {
	n := cloneComp(c)
	clean(n)
	for name := range n.Props {
		if strings.HasPrefix(strings.ToUpper(name), paramPrefixOwn) {
			delete(n.Props, name)
		}
	}
	attach := n.Props[ical.PropAttach][:0:0]
	for _, p := range n.Props[ical.PropAttach] {
		if !strings.EqualFold(p.Params.Get(ical.ParamValue), "BINARY") && p.Params.Get(ical.ParamEncoding) == "" {
			attach = append(attach, p)
		}
	}
	if len(attach) == 0 {
		delete(n.Props, ical.PropAttach)
	} else {
		n.Props[ical.PropAttach] = attach
	}
	return n
}

// timingKey is what decides which occurrences a master has.
func timingKey(c *ical.Component) string {
	if c == nil {
		return ""
	}
	return propsKey(c, ical.PropDateTimeStart) + propsKey(c, ical.PropRecurrenceRule) + propsKey(c, ical.PropRecurrenceDates)
}

// MergeCopy merges the organiser's version for attendee addr (in, from
// CopyFor) into the attendee's stored copy (stored) and returns the new
// copy. The organiser's components replace the copy's; kept from the
// stored copy, per component, are the attendee's alarms, TRANSP,
// CATEGORIES, X- properties and the SCHEDULE-STATUS of the ORGANIZER; the
// EXDATEs and overrides the attendee added while the occurrences they name
// still exist (the series' start and rule unchanged; an override only
// when the change is no reschedule); and the attendee's own PARTSTAT,
// unless the change reschedules (SEQUENCE raised) or invites again into a
// cancelled copy.
func MergeCopy(stored, in *ical.Calendar, addr string) *ical.Calendar {
	out := clone(in)
	if stored == nil {
		return out
	}
	resched := maxSeq(in) > maxSeq(stored) || Cancelled(stored) && !Cancelled(in)
	byKey := map[string]*ical.Component{}
	for _, c := range events(stored) {
		byKey[davobj.RecurrenceKey(stored, c)] = c
	}
	seen := map[string]bool{}
	sameTiming := timingKey(master(stored)) == timingKey(master(in))
	overrides := map[string]bool{}
	for _, c := range events(in) {
		if p := c.Props.Get(ical.PropRecurrenceID); p != nil {
			overrides[strings.ToUpper(p.Params.Get(ical.ParamTimezoneID))+";"+strings.TrimSpace(p.Value)] = true
		}
	}
	for _, c := range events(out) {
		k := davobj.RecurrenceKey(out, c)
		seen[k] = true
		sc := byKey[k]
		if sc == nil {
			continue
		}
		for _, ch := range sc.Children {
			if ch.Name == ical.CompAlarm {
				c.Children = append(c.Children, cloneComp(ch))
			}
		}
		for name, list := range sc.Props {
			if name == ical.PropTransparency || name == ical.PropCategories || strings.HasPrefix(strings.ToUpper(name), "X-") {
				c.Props[name] = cloneProps(list)
			}
		}
		if so := sc.Props.Get(ical.PropOrganizer); so != nil {
			if st := so.Params.Get(ParamScheduleStatus); st != "" {
				if o := c.Props.Get(ical.PropOrganizer); o != nil {
					o.Params.Set(ParamScheduleStatus, st)
				}
			}
		}
		if !resched {
			if sa, a := attendeeIn(sc, addr), attendeeIn(c, addr); sa != nil && a != nil {
				a.Params.Set(ParamPartStat, partStat(sa))
			}
		}
		if k == "" && sameTiming {
			// Only the EXDATEs the attendee added (marked on their PUT):
			// an occurrence the organiser restored shows again, and one
			// the organiser invites the attendee to again (an override
			// listing them) is not also excluded.
			have := exdateValues(c)
			var add []ical.Prop
			for key, ex := range exdateValues(sc) {
				if _, ok := have[key]; ok || ex.Params.Get(paramDeclined) == "" || overrides[key] {
					continue
				}
				add = append(add, cloneProps([]ical.Prop{ex})...)
			}
			slices.SortFunc(add, func(a, b ical.Prop) int { return strings.Compare(a.Value, b.Value) })
			c.Props[ical.PropExceptionDates] = append(c.Props[ical.PropExceptionDates], add...)
		}
	}
	// Overrides the attendee made for their own answer.
	if !resched && sameTiming && master(out) != nil && master(out).Props.Get(ical.PropRecurrenceID) == nil && lists(master(out), addr) {
		excluded := exdateValues(master(out))
		for _, sc := range events(stored) {
			k := davobj.RecurrenceKey(stored, sc)
			rid := sc.Props.Get(ical.PropRecurrenceID)
			if k == "" || seen[k] || rid == nil {
				continue
			}
			if _, ok := excluded[strings.ToUpper(rid.Params.Get(ical.ParamTimezoneID))+";"+strings.TrimSpace(rid.Value)]; ok {
				continue
			}
			out.Children = append(out.Children, cloneComp(sc))
		}
	}
	// Time zones the kept parts need.
	have := map[string]bool{}
	for _, c := range out.Children {
		if c.Name == ical.CompTimezone {
			have[propText(c, ical.PropTimezoneID)] = true
		}
	}
	for _, c := range stored.Children {
		if c.Name == ical.CompTimezone && !have[propText(c, ical.PropTimezoneID)] {
			out.Children = append([]*ical.Component{cloneComp(c)}, out.Children...)
		}
	}
	return out
}

// CancelCopy marks an attendee's copy cancelled by msg (a CANCEL):
// STATUS:CANCELLED on every component and the cancellation's SEQUENCE.
// The copy is kept, so its owner sees what happened. It tells whether the
// copy changed.
func CancelCopy(copy, msg *ical.Calendar) bool {
	seq := maxSeq(msg)
	changed := false
	for _, c := range events(copy) {
		if !strings.EqualFold(propText(c, ical.PropStatus), "CANCELLED") {
			c.Props.SetText(ical.PropStatus, "CANCELLED")
			changed = true
		}
		if seqOf(c) < seq {
			setSeq(c, seq)
			changed = true
		}
	}
	return changed
}

// RefreshCopy sets the PARTSTAT of the other attendees in attendee addr's
// copy to the organiser's (org) and changes nothing else; it tells whether
// anything changed.
func RefreshCopy(copy, org *ical.Calendar, addr string) bool {
	byKey := map[string]*ical.Component{}
	for _, c := range events(org) {
		byKey[davobj.RecurrenceKey(org, c)] = c
	}
	changed := false
	for _, c := range events(copy) {
		oc := byKey[davobj.RecurrenceKey(copy, c)]
		if oc == nil {
			continue
		}
		list := c.Props[ical.PropAttendee]
		for i := range list {
			a := Address(list[i].Value)
			if a == "" || a == addr {
				continue
			}
			if oa := attendeeIn(oc, a); oa != nil && partStat(oa) != partStat(&list[i]) {
				list[i].Params.Set(ParamPartStat, partStat(oa))
				changed = true
			}
		}
	}
	return changed
}

// OnlyOthersAnswers tells whether two versions of attendee addr's copy
// differ in nothing but other attendees' PARTSTAT (such a change keeps the
// copy's Schedule-Tag).
func OnlyOthersAnswers(a, b *ical.Calendar, addr string) bool {
	norm := func(cal *ical.Calendar) []byte {
		c := clone(cal)
		for _, e := range events(c) {
			list := e.Props[ical.PropAttendee]
			for i := range list {
				if Address(list[i].Value) != addr {
					list[i].Params.Del(ParamPartStat)
				}
			}
		}
		return Encode(c)
	}
	return bytes.Equal(norm(a), norm(b))
}

// attendeePartStat is addr's PARTSTAT in the master of cal (else the
// first component listing them), "" when not listed.
func attendeePartStat(cal *ical.Calendar, addr string) string {
	if m := master(cal); m != nil {
		if at := attendeeIn(m, addr); at != nil {
			return partStat(at)
		}
	}
	for _, c := range events(cal) {
		if at := attendeeIn(c, addr); at != nil {
			return partStat(at)
		}
	}
	return ""
}

// copyOrganizerOK tells whether an object of a recipient (cal) is a copy
// of org's event: its ORGANIZER leads to org and is none of the
// recipient's own addresses.
func copyOrganizerOK(dir *directory.Directory, cal *ical.Calendar, org, rcpt *config.Mailbox) bool {
	a, _ := Organizer(cal)
	if a == "" {
		return false
	}
	m := mailboxOf(dir, a)
	if m == nil || m.StorageID != org.StorageID {
		return false
	}
	return !slices.Contains(Addresses(dir, rcpt), a)
}

// SetOrganizerStatus sets SCHEDULE-STATUS on the ORGANIZER of every
// component of an attendee's copy; it tells whether anything changed.
func SetOrganizerStatus(cal *ical.Calendar, status string) bool {
	changed := false
	for _, c := range events(cal) {
		list := c.Props[ical.PropOrganizer]
		for i := range list {
			if list[i].Params.Get(ParamScheduleStatus) != status {
				list[i].Params.Set(ParamScheduleStatus, status)
				changed = true
			}
		}
	}
	return changed
}

// setSentBy writes the SENT-BY of an internal reply (a holder answering
// for a shared mailbox; the server wrote it into the job) onto the
// answering ATTENDEE of the organiser's copy, so the organiser sees who
// answered; an answer without one removes it.
func setSentBy(stored, reply *ical.Calendar, from string) {
	byKey := map[string]*ical.Component{}
	for _, c := range events(stored) {
		byKey[davobj.RecurrenceKey(stored, c)] = c
	}
	for _, rc := range events(reply) {
		target := byKey[davobj.RecurrenceKey(reply, rc)]
		ra := attendeeIn(rc, from)
		if target == nil || ra == nil {
			continue
		}
		at := attendeeIn(target, from)
		if at == nil {
			continue
		}
		if v := ra.Params.Get(paramSentBy); v != "" {
			at.Params.Set(paramSentBy, v)
		} else {
			at.Params.Del(paramSentBy)
		}
	}
}

// paramDeclined marks an EXDATE of an attendee's copy that the attendee
// added (an occurrence they declined), as opposed to the organiser's.
const paramDeclined = "X-OWNPANEL-DECLINED"

// MarkAttendeeExdates marks, in an attendee's copy a program stores (cur),
// the EXDATEs of the master the attendee added: those the stored copy
// (stored) has not, and those it had marked. Every other EXDATE is the
// organiser's and loses a mark a program set. It tells whether cur
// changed.
func MarkAttendeeExdates(stored, cur *ical.Calendar) bool {
	sm, cm := master(stored), master(cur)
	if sm == nil || cm == nil || sm.Props.Get(ical.PropRecurrenceID) != nil || cm.Props.Get(ical.PropRecurrenceID) != nil {
		return false
	}
	before := exdateValues(sm)
	now := exdateValues(cm)
	keys := make([]string, 0, len(now))
	for k := range now {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var out []ical.Prop
	for _, k := range keys {
		ex := now[k]
		p := ical.Prop{Name: ical.PropExceptionDates, Params: ical.Params{}, Value: ex.Value}
		for _, param := range []string{ical.ParamTimezoneID, ical.ParamValue} {
			if v := ex.Params.Get(param); v != "" {
				p.Params.Set(param, v)
			}
		}
		if old, had := before[k]; !had || old.Params.Get(paramDeclined) != "" {
			p.Params.Set(paramDeclined, "TRUE")
		}
		out = append(out, p)
	}
	key := func(list []ical.Prop) string {
		var b strings.Builder
		for _, p := range list {
			b.WriteString(paramsKey(p.Params) + ":" + p.Value + "\n")
		}
		return b.String()
	}
	if key(out) == key(cm.Props.Values(ical.PropExceptionDates)) {
		return false
	}
	if len(out) == 0 {
		delete(cm.Props, ical.PropExceptionDates)
	} else {
		cm.Props[ical.PropExceptionDates] = out
	}
	return true
}
