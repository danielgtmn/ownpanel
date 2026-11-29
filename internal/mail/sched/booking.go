package sched

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Booking rooms and equipment (wiki/Groupware-Architecture.md, G5b-2).
//
// An invitation from inside the organisation to a resource becomes a book
// job (one per resource), which the request handler runs before it answers
// (BookInline) and the worker otherwise. Under a lock per resource, so two
// bookings never pass the check together, the job:
//
//  1. checks who books: with a list of bookers, the organiser mailbox must
//     be on it, or for a team calendar (a shared organiser) the holder who
//     made the change; else 3.8 and nothing is written;
//  2. expands the request's occurrences within the booking window and
//     declines it when there are too many, one is too long, none falls in
//     the window, or the organiser would hold more minutes than allowed;
//  3. looks for conflicts in the resource's calendars (busy times, so
//     overrides, EXDATE, TRANSP and cancellations count, DECLINED is free,
//     pending is busy), leaving out only the same event of the same
//     organiser, and declines the whole request at any overlap;
//  4. answers: accepted (copy ACCEPTED, the answer applied to the
//     organiser's copy), declined (no copy kept, the answer applied, with a
//     COMMENT naming up to three dates), or waiting for approval (copy
//     NEEDS-ACTION, every Write holder told by mail).
//
// The resource's copy keeps only the time data, SUMMARY, LOCATION, the
// ORGANIZER and the attendees. Updates that change none of the time data
// and raise no SEQUENCE keep the resource's answer; others book again.

// Limits of booking.
const (
	// MaxBookingOccurrences inside the window; more decline the request.
	MaxBookingOccurrences = 500
	// BookInline is how long the request handler runs book jobs before it
	// answers.
	BookInline = 2 * time.Second
	// maxConflictDates is how many dates a declining COMMENT names.
	maxConflictDates = 3
	// bookExpansionBudget bounds the occurrences computed for one request
	// (from the series' start, before the window).
	bookExpansionBudget = 20_000
)

// AnswerOf is the PARTSTAT of the first attendee of cal that own accepts
// (the master's, else the first component listing one), "" when none.
func AnswerOf(cal *ical.Calendar, own func(string) bool) string {
	if cal == nil {
		return ""
	}
	comps := events(cal)
	if m := master(cal); m != nil {
		comps = append([]*ical.Component{m}, comps...)
	}
	for _, c := range comps {
		for _, at := range c.Props.Values(ical.PropAttendee) {
			if own(Address(at.Value)) {
				return partStat(&at)
			}
		}
	}
	return ""
}

// KeyBookingNotice + resource + ":" + organiser + ":" + UID: one send log
// entry per approver notice (at most one an hour).
const KeyBookingNotice = "booknotice:"

// LockResource takes the lock of resource sid that bookings take, until
// the returned function is called (a holder's change in its calendar).
func (r *Runner) LockResource(ctx context.Context, sid string) (func(), error) {
	return r.locks.lock(ctx, sid)
}

// BookingConflict tells, for a holder accepting a booking that waited
// (cal, the resource's copy with the organiser org), why it collides with
// another booking or a blocked time of resource m now, or "". Call it
// under LockResource.
func (r *Runner) BookingConflict(ctx context.Context, dir *directory.Directory, org, m *config.Mailbox, cal *ical.Calendar) (string, error) {
	return r.checkBooking(ctx, dir, org, m, cal, r.now(), true)
}

// resourceLocks serialises bookings per resource. One mail service process
// owns mail.db, so a lock in memory is enough.
type resourceLocks struct {
	mu sync.Mutex
	m  map[string]chan struct{}
}

func (l *resourceLocks) lock(ctx context.Context, sid string) (func(), error) {
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]chan struct{}{}
	}
	ch := l.m[sid]
	if ch == nil {
		ch = make(chan struct{}, 1)
		l.m[sid] = ch
	}
	l.mu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// resourceProps are the properties a resource's copy keeps.
var resourceProps = []string{
	ical.PropUID, ical.PropDateTimeStamp, ical.PropSequence, ical.PropStatus,
	ical.PropDateTimeStart, ical.PropDateTimeEnd, ical.PropDuration,
	ical.PropRecurrenceRule, ical.PropRecurrenceDates, ical.PropExceptionDates, ical.PropRecurrenceID,
	ical.PropSummary, ical.PropLocation, ical.PropOrganizer, ical.PropAttendee,
}

// ResourceCopy reduces a copy (from CopyFor or MergeCopy) to what a
// resource's calendar keeps: the time data and recurrence, SUMMARY,
// LOCATION, the ORGANIZER and the attendees; no DESCRIPTION, ATTACH, URL,
// CONFERENCE or alarms. It changes cal in place and returns it.
func ResourceCopy(cal *ical.Calendar) *ical.Calendar {
	for _, c := range events(cal) {
		for name := range c.Props {
			if !slices.Contains(resourceProps, name) {
				delete(c.Props, name)
			}
		}
		c.Children = nil
	}
	return cal
}

// timeData is what decides when a booking takes place: per component the
// time properties as written and, since the same text means other times
// under another zone definition, every VTIMEZONE they name (its offsets,
// rules, X-LIC-LOCATION, a Windows name: all of it), so a change of only
// a zone books again.
func timeData(cal *ical.Calendar) string {
	var keys []string
	tzids := map[string]bool{}
	for _, c := range events(cal) {
		k := davobj.RecurrenceKey(cal, c) + "|" + strings.ToUpper(propText(c, ical.PropStatus))
		for _, name := range []string{ical.PropDateTimeStart, ical.PropDateTimeEnd, ical.PropDuration, ical.PropRecurrenceRule,
			ical.PropRecurrenceDates, ical.PropExceptionDates, ical.PropRecurrenceID} {
			k += "|" + propsKey(c, name)
			for _, p := range c.Props.Values(name) {
				if id := p.Params.Get(ical.ParamTimezoneID); id != "" {
					tzids[id] = true
				}
			}
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var zones []string
	for _, c := range cal.Children {
		if c.Name == ical.CompTimezone && tzids[propText(c, ical.PropTimezoneID)] {
			zones = append(zones, compKey(c))
		}
	}
	sort.Strings(zones)
	return strings.Join(keys, "\n") + "\n--\n" + strings.Join(zones, "\n")
}

// compKey is a component with its properties, parameters and children in
// a fixed order.
func compKey(c *ical.Component) string {
	var lines []string
	for name := range c.Props {
		for _, p := range c.Props.Values(name) {
			lines = append(lines, name+";"+paramsKey(p.Params)+":"+strings.TrimSpace(p.Value))
		}
	}
	sort.Strings(lines)
	var kids []string
	for _, ch := range c.Children {
		kids = append(kids, compKey(ch))
	}
	sort.Strings(kids)
	return "BEGIN:" + c.Name + "\n" + strings.Join(lines, "\n") + "\n" + strings.Join(kids, "") + "END:" + c.Name + "\n"
}

// setPartStat sets addr's PARTSTAT in every component that lists them
// (without the organiser's RSVP and SENT-BY on it).
func setPartStat(cal *ical.Calendar, addr, ps string) {
	for _, c := range events(cal) {
		if at := attendeeIn(c, addr); at != nil {
			at.Params.Set(ParamPartStat, ps)
			at.Params.Del("RSVP")
			at.Params.Del(paramSentBy)
		}
	}
}

// MayBook tells whether resource m takes bookings of organiser org made by
// actor: everyone of the organisation without a list of bookers;
// otherwise org must be listed, or, when org is a shared mailbox (a team
// calendar), actor, a holder with Write on it.
func MayBook(dir *directory.Directory, m, org *config.Mailbox, actor string) bool {
	p := m.Policy()
	if len(p.Bookers) == 0 || slices.Contains(p.Bookers, org.StorageID) {
		return true
	}
	return org.Shared() && actor != org.StorageID && slices.Contains(p.Bookers, actor) &&
		dir.Rights(org.StorageID, actor).Has(config.Write)
}

// occurrences are the occurrences of cal's events overlapping [qs, qe),
// transparent or not; ok false when there are too many to compute.
func occurrences(cal *ical.Calendar, qs, qe time.Time) ([]davobj.Period, bool) {
	c := clone(cal)
	for _, e := range events(c) {
		e.Props.Del(ical.PropTransparency)
		if a := e.Props.Values(ical.PropAttendee); len(a) > 0 {
			// The resource's own answer does not hide its occurrences.
			delete(e.Props, ical.PropAttendee)
		}
	}
	budget := bookExpansionBudget
	p, ok := davobj.BusyPeriods(c, qs, qe, davobj.BusyOptions{Budget: &budget})
	sort.Slice(p, func(i, j int) bool { return p[i].Start.Before(p[j].Start) })
	return p, ok
}

// clipped is the minutes of p inside [qs, qe).
func clipped(p davobj.Period, qs, qe time.Time) time.Duration {
	s, e := p.Start, p.End
	if s.Before(qs) {
		s = qs
	}
	if e.After(qe) {
		e = qe
	}
	if !e.After(s) {
		return 0
	}
	return e.Sub(s)
}

// bookingDate is how a date is named in a declining COMMENT.
func bookingDate(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// checkBooking decides whether resource m can take the request (in, the
// resource's copy) of organiser org now: "" when it can, else why not
// (the COMMENT of the declining answer).
//
// With conflictsOnly (a holder accepting a booking that waited), only
// collisions with other bookings and blocked times count, not the rules.
func (r *Runner) checkBooking(ctx context.Context, dir *directory.Directory, org, m *config.Mailbox, in *ical.Calendar, now time.Time,
	conflictsOnly bool) (string, error) {
	p := m.Policy()
	end := now.AddDate(0, 0, p.WindowDays)
	shape, err := davobj.ShapeOf(in)
	if err != nil {
		return "Declined: the dates cannot be read.", nil
	}
	if !conflictsOnly {
		switch {
		case shape.Unexpanded:
			return "Declined: the event repeats more often than once an hour; book a series that repeats daily or less often.", nil
		case shape.Periods:
			return "Declined: extra dates with a length of their own cannot be booked; book them as separate dates.", nil
		case shape.Floating:
			return "Declined: the times have no time zone; set one in the calendar program.", nil
		case shape.Longest > time.Duration(p.MaxMinutes)*time.Minute:
			// Every occurrence counts, also overrides beyond the window.
			return fmt.Sprintf("Declined: a date is longer than %d minutes.", p.MaxMinutes), nil
		}
	}
	occ, ok := occurrences(in, now, end)
	if !ok || len(occ) > MaxBookingOccurrences {
		if conflictsOnly {
			return "The calendar is too full to be checked.", nil
		}
		return fmt.Sprintf("Declined: more than %d dates fall within the next %d days.", MaxBookingOccurrences, p.WindowDays), nil
	}
	if len(occ) == 0 {
		if conflictsOnly {
			return "", nil
		}
		if later, _ := occurrences(in, end, end.AddDate(20, 0, 0)); len(later) > 0 {
			return fmt.Sprintf("Declined: this can be booked at most %d days ahead.", p.WindowDays), nil
		}
		return "Declined: the dates lie in the past.", nil
	}
	var mine time.Duration
	for _, o := range occ {
		mine += clipped(o, now, end)
	}
	colls, err := r.Store.DAVCollections(ctx, m.StorageID, davobj.Calendar)
	if err != nil {
		return "", err
	}
	own := Addresses(dir, m)
	uid := UID(in)
	budget := NewBudget()
	var conflicts []time.Time
	for _, c := range colls {
		objs, err := r.Store.DAVObjects(ctx, c, now.Unix(), end.Unix())
		if err != nil {
			return "", err
		}
		for _, o := range objs {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if o.Component != davobj.CompEvent {
				continue
			}
			if budget.Objects <= 0 {
				return "Declined: the calendar is too full to be checked.", nil
			}
			budget.Objects--
			data, err := r.Store.ReadDAVObject(o)
			if errors.Is(err, storage.ErrNoObject) {
				continue
			}
			if err != nil {
				return "", err
			}
			cal, err := davobj.DecodeCalendar(data)
			if err != nil {
				continue
			}
			a, _ := Organizer(cal)
			sameOrg := a != "" && mailboxOf(dir, a) != nil && mailboxOf(dir, a).StorageID == org.StorageID
			if sameOrg && o.UID == uid {
				// The same event of the same organiser: rescheduling never
				// conflicts with itself.
				continue
			}
			// Rules that are never expanded are busy for their whole span.
			busy, ok := davobj.BusyPeriods(cal, now, end, davobj.BusyOptions{Attendance: attendance(own), Budget: &budget.Instances, Unexpanded: true})
			if !ok {
				return "Declined: the calendar is too full to be checked.", nil
			}
			if s, err := davobj.ShapeOf(cal); err == nil && s.Floating {
				// A floating time (a blocked time someone entered without a
				// zone) is read as UTC; it may mean any zone, so it blocks
				// as widely as the index finds it.
				for i := range busy {
					busy[i].Start, busy[i].End = busy[i].Start.Add(-davobj.FloatWiden), busy[i].End.Add(davobj.FloatWiden)
				}
			}
			for _, b := range busy {
				if sameOrg {
					mine += clipped(b, now, end)
				}
				for _, q := range occ {
					if q.Start.Before(b.End) && b.Start.Before(q.End) && !slices.ContainsFunc(conflicts, q.Start.Equal) {
						conflicts = append(conflicts, q.Start)
					}
				}
			}
		}
	}
	if len(conflicts) > 0 {
		slices.SortFunc(conflicts, func(a, b time.Time) int { return a.Compare(b) })
		var names []string
		for _, t := range conflicts[:min(len(conflicts), maxConflictDates)] {
			names = append(names, bookingDate(t))
		}
		more := ""
		if len(conflicts) > maxConflictDates {
			more = fmt.Sprintf(" and %d more", len(conflicts)-maxConflictDates)
		}
		return "Declined: already booked on " + strings.Join(names, ", ") + more + ".", nil
	}
	if !conflictsOnly && mine > time.Duration(p.MaxBookedMinutes)*time.Minute {
		return fmt.Sprintf("Declined: one organiser may book at most %d minutes within the next %d days.", p.MaxBookedMinutes, p.WindowDays), nil
	}
	return "", nil
}

// bookingReply is the resource's answer (ps) to its copy, for every
// component of it, with comment (if any) as COMMENT.
func bookingReply(cp *ical.Calendar, addr, ps, comment string, now time.Time) *ical.Calendar {
	var comps []*ical.Component
	for _, c := range events(cp) {
		if attendeeIn(c, addr) == nil {
			continue
		}
		n := replyComp(c, addr, ps)
		if comment != "" {
			n.Props.SetText(ical.PropComment, comment)
		}
		comps = append(comps, n)
	}
	return newMessage(MethodReply, cp, comps, now)
}

// ---- book ----

func (r *Runner) book(ctx context.Context, job *storage.SchedJob) error {
	dir := r.Directory()
	org, orgOK := dir.MailboxByStorageID(job.OrganiserSID)
	body, err := davobj.DecodeCalendar(job.Body)
	if err != nil {
		return fmt.Errorf("%w: %v", errPermanent, err)
	}
	blocked := false
	if orgOK {
		b, err := r.Store.Blocked(ctx, org.StorageID)
		if err != nil {
			return err
		}
		blocked = b.Blocked
	}
	for i := range job.Recipients {
		rc := &job.Recipients[i]
		if rc.Result != storage.ResultPending {
			continue
		}
		var res string
		switch {
		case !orgOK:
			res = StatusInvalidUser
		case blocked:
			res = StatusNotDelivered
		default:
			res, err = r.bookFor(ctx, dir, org, job, body, rc)
			if err != nil && !permanent(err) {
				return err
			}
			if err != nil {
				r.log().Info("mail: booking not handled", "storage_id", rc.SID, "err", err)
				res = StatusNotDelivered
			}
		}
		rc.Result = res
		if err := r.progress(ctx, job); err != nil {
			return err
		}
	}
	return nil
}

// bookFor handles the request of the job for resource rc.
func (r *Runner) bookFor(ctx context.Context, dir *directory.Directory, org *config.Mailbox, job *storage.SchedJob, body *ical.Calendar, rc *storage.SchedRecipient) (string, error) {
	m := Internal(dir, org, rc.Address)
	if m == nil || m.StorageID != rc.SID {
		return StatusInvalidUser, nil
	}
	if !m.Resource() {
		// No longer a resource: it gets a copy like everyone else.
		return r.deliverTo(ctx, dir, org, job, body, rc)
	}
	unlock, err := r.locks.lock(ctx, m.StorageID)
	if err != nil {
		return "", err
	}
	defer unlock()
	if !MayBook(dir, m, org, job.ActorSID) {
		return StatusNoAuthority, nil
	}
	in := CopyFor(body, rc.Address)
	if in == nil {
		return ResultSkipped, nil
	}
	ResourceCopy(in)
	if mc := master(in); mc == nil || mc.Name != davobj.CompEvent {
		// Rooms and equipment take events only.
		return StatusNotDelivered, nil
	}
	if len(Encode(in)) > MaxCopyBytes {
		return StatusNotDelivered, nil
	}
	objs, err := r.Store.DAVObjectsByUID(ctx, m.StorageID, job.UID)
	if err != nil {
		return "", err
	}
	var existing *storage.DAVObject
	var stored *ical.Calendar
	for i, o := range objs {
		data, err := r.Store.ReadDAVObject(o)
		if errors.Is(err, storage.ErrNoObject) {
			continue
		}
		if err != nil {
			return "", err
		}
		cal, err := davobj.DecodeCalendar(data)
		if err != nil || !copyOrganizerOK(dir, cal, org, m) {
			// Another organiser's event (or a blocked time) with the same
			// UID: it is never overwritten, and this request cannot be
			// stored next to it.
			if !rc.Create || Cancelled(body) {
				return StatusNotDelivered, nil
			}
			return r.answerOrganiser(ctx, dir, org, m, job.UID,
				bookingReply(in, rc.Address, "DECLINED", "Declined: this collides with another booking.", r.now()), rc.Address)
		}
		if existing == nil {
			existing, stored = &objs[i], cal
		}
	}
	if existing == nil {
		if !rc.Create || Cancelled(body) {
			return ResultSkipped, nil
		}
		return r.decide(ctx, dir, org, m, job, rc, nil, in)
	}
	if maxSeq(body) < maxSeq(stored) && !Cancelled(stored) {
		return ResultSkipped, nil
	}
	// For a resource a reschedule is a change of the dates (or inviting it
	// again after a cancellation); a raised SEQUENCE alone (a new title)
	// does not ask again.
	if !Cancelled(in) && (Cancelled(stored) || timeData(stored) != timeData(in)) {
		return r.decide(ctx, dir, org, m, job, rc, existing, in)
	}
	// The copy follows, the resource's answer stays.
	ps := attendeePartStat(stored, rc.Address)
	err = r.rewrite(ctx, m.StorageID, job.UID, *existing, func(cal *ical.Calendar) (bool, bool, []storage.SchedJob) {
		next := ResourceCopy(MergeCopy(cal, in, rc.Address))
		if ps != "" {
			setPartStat(next, rc.Address, ps)
		}
		keep := OnlyOthersAnswers(cal, next, rc.Address)
		cal.Children, cal.Props = next.Children, next.Props
		return true, keep, nil
	})
	if err != nil {
		return "", err
	}
	// An organiser's program resets the answers when it raises SEQUENCE:
	// the resource answers again what it answered before.
	if (ps == "ACCEPTED" || ps == "DECLINED") && attendeePartStat(body, rc.Address) != ps && !Cancelled(in) {
		return r.answerOrganiser(ctx, dir, org, m, job.UID, bookingReply(in, rc.Address, ps, "", r.now()), rc.Address)
	}
	return StatusDelivered, nil
}

// decide checks the request in for resource m and answers it; existing
// is the resource's copy so far (nil when none).
func (r *Runner) decide(ctx context.Context, dir *directory.Directory, org, m *config.Mailbox, job *storage.SchedJob, rc *storage.SchedRecipient, existing *storage.DAVObject, in *ical.Calendar) (string, error) {
	now := r.now()
	why, err := r.checkBooking(ctx, dir, org, m, in, now, false)
	if err != nil {
		return "", err
	}
	if why != "" {
		// Declined: no copy is kept.
		if existing != nil {
			err := r.Store.DeleteDAVObject(ctx, storage.DAVCollection{ID: existing.CollectionID, StorageID: m.StorageID}, existing.Name,
				storage.PutCondition{IfMatch: []string{existing.ETag()}})
			if err != nil && !errors.Is(err, storage.ErrNoObject) {
				return "", err
			}
		}
		return r.answerOrganiser(ctx, dir, org, m, job.UID, bookingReply(in, rc.Address, "DECLINED", why, now), rc.Address)
	}
	ps := "ACCEPTED"
	if m.Policy().Auto == config.BookManual {
		ps = "NEEDS-ACTION"
	}
	setPartStat(in, rc.Address, ps)
	if existing == nil {
		res, err := r.create(ctx, job, rc, org, m, in)
		if err != nil || res != StatusDelivered {
			return res, err
		}
	} else {
		err := r.rewrite(ctx, m.StorageID, job.UID, *existing, func(cal *ical.Calendar) (bool, bool, []storage.SchedJob) {
			next := ResourceCopy(MergeCopy(cal, in, rc.Address))
			setPartStat(next, rc.Address, ps)
			cal.Children, cal.Props = next.Children, next.Props
			return true, false, nil
		})
		if err != nil {
			return "", err
		}
	}
	if ps == "NEEDS-ACTION" {
		if !rc.Notified {
			// At most one notice per resource, organiser and event an hour:
			// recorded before it goes out, so a job resumed after the
			// inline limit (or a rescheduling burst) does not send again.
			key := KeyBookingNotice + m.StorageID + ":" + org.StorageID + ":" + job.UID
			ok, err := r.Store.ReserveMarks(ctx, key, 1, 1, now.Add(-time.Hour), now)
			if err != nil {
				return "", err
			}
			rc.Notified = true
			if err := r.progress(ctx, job); err != nil {
				return "", err
			}
			if ok {
				r.notifyApprovers(ctx, dir, org, m, in, now)
			}
		}
		return StatusDelivered, nil
	}
	return r.answerOrganiser(ctx, dir, org, m, job.UID, bookingReply(in, rc.Address, ps, "", now), rc.Address)
}

// answerOrganiser applies the resource's answer to the organiser's copy.
// The answer counts as given once the resource decided, so an organiser's
// copy that is gone or changed meanwhile does not fail the job.
func (r *Runner) answerOrganiser(ctx context.Context, dir *directory.Directory, org, m *config.Mailbox, uid string, reply *ical.Calendar, from string) (string, error) {
	res, err := r.applyReplyTo(ctx, dir, org, uid, reply, from)
	if err != nil {
		return "", err
	}
	if res != StatusSuccess {
		r.log().Info("mail: booking answer not applied to the organiser's event", "storage_id", m.StorageID)
	}
	return StatusSuccess, nil
}

// notifyApprovers tells every holder with Write on resource m by mail that
// a booking waits for approval. The mail is delivered here directly; a
// full mailbox is skipped.
func (r *Runner) notifyApprovers(ctx context.Context, dir *directory.Directory, org, m *config.Mailbox, cp *ical.Calendar, now time.Time) {
	var when string
	if occ, _ := occurrences(cp, now, now.AddDate(0, 0, m.Policy().WindowDays)); len(occ) > 0 {
		when = bookingDate(occ[0].Start)
		if len(occ) > 1 {
			when += fmt.Sprintf(" (and %d more dates)", len(occ)-1)
		}
	}
	summary := oneLine(propText(master(cp), ical.PropSummary), 200)
	if summary == "" {
		summary = "(no title)"
	}
	for _, g := range dir.Grantees(m.StorageID) {
		if !g.Rights.Has(config.Write) || g.Mailbox.NoSignIn() {
			continue
		}
		msg := approvalMessage(dir.Hostname(), m, org, g.Mailbox, summary, when, now)
		if _, err := r.Store.Append(ctx, g.Mailbox.StorageID, storage.Inbox, bytes.NewReader(msg), storage.AppendOptions{}); err != nil &&
			!errors.Is(err, storage.ErrOverQuota) {
			r.log().Info("mail: booking approval notice not delivered", "storage_id", g.Mailbox.StorageID, "err", err)
		}
	}
}

// label is a mailbox's display name, else its address.
func label(m *config.Mailbox) string {
	if n := oneLine(m.DisplayName, 100); n != "" {
		return n
	}
	return m.Address
}

// approvalMessage is the notice to approver to of a booking of resource m
// by organiser org: plain text, no calendar part (a mail program would
// offer to accept it into the reader's own calendar).
func approvalMessage(host string, m, org, to *config.Mailbox, summary, when string, now time.Time) []byte {
	subject := "Booking request for " + label(m) + ": " + summary
	text := label(org) + " (" + org.Address + ") asks to book " + label(m) + " for \"" + summary + "\""
	if when != "" {
		text += " on " + when
	}
	text += ".\n\nThe booking waits for approval. Open the calendar of " + label(m) +
		" and accept or decline it there.\n"
	var b bytes.Buffer
	hdr := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	hdr("From", mime.QEncoding.Encode("utf-8", label(m))+" <"+m.Address+">")
	hdr("To", "<"+to.Address+">")
	hdr("Subject", mime.QEncoding.Encode("utf-8", subject))
	hdr("Date", now.Format(time.RFC1123Z))
	hdr("Message-ID", "<booking-"+randomSuffix()+"@"+host+">")
	hdr("Auto-Submitted", "auto-generated")
	hdr("MIME-Version", "1.0")
	hdr("Content-Type", "text/plain; charset=utf-8")
	hdr("Content-Transfer-Encoding", "quoted-printable")
	b.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&b)
	qp.Write([]byte(strings.ReplaceAll(text, "\n", "\r\n")))
	qp.Close()
	return b.Bytes()
}

// KeepOnlyPartStat makes a holder's change of a resource's copy (cur) the
// stored copy (old) with only the resource's PARTSTAT taken from cur, per
// component: the organiser's data cannot be changed there, so a booking
// cannot be moved. own tells the resource's addresses. It tells whether
// cur changed.
func KeepOnlyPartStat(old, cur *ical.Calendar, own func(string) bool) bool {
	byKey := map[string]*ical.Component{}
	for _, c := range events(cur) {
		byKey[davobj.RecurrenceKey(cur, c)] = c
	}
	out := clone(old)
	for _, c := range events(out) {
		cc := byKey[davobj.RecurrenceKey(out, c)]
		if cc == nil {
			continue
		}
		list := c.Props[ical.PropAttendee]
		for i := range list {
			a := Address(list[i].Value)
			if a == "" || !own(a) {
				continue
			}
			if ca := attendeeIn(cc, a); ca != nil {
				if ps := partStat(ca); tokenRe.MatchString(ps) {
					list[i].Params.Set(ParamPartStat, ps)
				}
			}
		}
	}
	changed := !bytes.Equal(Encode(out), Encode(cur))
	cur.Props, cur.Children = out.Props, out.Children
	return changed
}
