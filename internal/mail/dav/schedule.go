package dav

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/sched"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
	"github.com/danielgtmn/ownpanel/internal/mail/submission"
)

// Implicit scheduling (RFC 6638, G5a and G5b-1a): a PUT or DELETE of a
// calendar object an organiser or attendee changes sends iTIP messages by
// mail (iMIP) through the submission pipeline to addresses outside the
// organisation, and writes scheduling jobs, in the same transaction as the
// change, for attendees and organisers inside it; the worker (jobs.go)
// carries them into their calendars. Only PUT and DELETE over DAV do:
// deleting a collection, importing, restoring and deleting a mailbox never
// send. Changes are compared with the stored version, found by UID across
// all of the owner's calendars, so moving an event (PUT in the new
// calendar, then DELETE in the old one) sends nothing.

// maxChangeKeys bounds the events with recent changes kept per mailbox;
// the oldest goes when a new one comes (a variable for tests).
var maxChangeKeys = 1000

// scheduling is what a PUT schedules: decided before the object is
// stored, sent after.
type scheduling struct {
	organizer bool
	// cur is the event as stored (organiser: with SEQUENCE and
	// SCHEDULE-STATUS set by the server).
	cur      *ical.Calendar
	messages []sched.Outgoing
	from     string
	sender   string
	// data is what is stored instead of the request's body when the server
	// changed the event; nil when it did not.
	data []byte
	// owner and uid name the event for the count of changes, recorded
	// once the change is stored (when count is set).
	owner, uid string
	count      bool
	// jobs are written in the same transaction as the change (G5b).
	jobs []storage.SchedJob
	// book: jobs has book jobs, run before the PUT answers (G5b-2).
	book bool
}

// bookInline runs the book jobs of event (owner, uid) the request just
// stored, for at most sched.BookInline; what is left goes to the worker.
// It tells whether the organiser's object (obj, as stored) changed
// meanwhile.
func (h *Handler) bookInline(rq *request, res *resource, owner, uid string, obj storage.DAVObject) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rq.ctx), sched.BookInline)
	defer cancel()
	ran := false
	for ctx.Err() == nil {
		job, ok, err := rq.st.ClaimSchedJobFor(ctx, owner, uid, storage.SchedBook, h.opts.Now())
		if err != nil {
			if ctx.Err() == nil {
				h.log.Error("mail: booking", "err", err)
			}
			break
		}
		if !ok {
			break
		}
		h.jobs.RunInline(ctx, job)
		ran = true
	}
	// Whatever follows (deliver jobs, a booking not done in time) is the
	// worker's.
	h.wakeJobs()
	if !ran {
		return false
	}
	now, err := rq.st.DAVObject(context.WithoutCancel(rq.ctx), *res.coll, res.name)
	return err != nil || now.ETag() != obj.ETag()
}

// mayAs tells whether the signed-in mailbox may schedule as address from
// of the calendar's owner: on its own calendars always, on a team calendar
// of a shared mailbox with send as or send on behalf (then sender is its
// own address for the Sender field), on a calendar shared with it never.
func mayAs(rq *request, res *resource, from string) (ok bool, sender string) {
	if res.view != nil && res.view.Share != nil {
		return false, ""
	}
	if !slices.Contains(sched.Addresses(rq.dir, res.owner), from) {
		return false, ""
	}
	mode, owner := rq.dir.SendMode(rq.user, from)
	switch {
	case mode == directory.SendOwn && res.owner.StorageID == rq.user.StorageID:
		return true, ""
	case mode == directory.SendAsGrant && owner.StorageID == res.owner.StorageID:
		return true, ""
	case mode == directory.SendOnBehalfGrant && owner.StorageID == res.owner.StorageID:
		return true, rq.user.Address
	}
	return false, ""
}

// mayChange tells whether a change of an event may send mail: false when
// the event had MaxChanges such changes in the last ChangeWindow. It counts
// nothing; recordChange does, once the change is stored.
func (h *Handler) mayChange(owner, uid string) bool {
	now := h.opts.Now()
	h.cmu.Lock()
	defer h.cmu.Unlock()
	n := 0
	for _, t := range h.changes[owner][uid] {
		if now.Sub(t) < sched.ChangeWindow {
			n++
		}
	}
	return n < sched.MaxChanges
}

// recordChange counts a stored change of an event that sent mail. A
// mailbox keeps at most maxChangeKeys events: expired ones go first, then
// the one changed longest ago, so no mailbox can crowd out others or
// itself.
func (h *Handler) recordChange(owner, uid string) {
	now := h.opts.Now()
	h.cmu.Lock()
	defer h.cmu.Unlock()
	m := h.changes[owner]
	if m == nil {
		m = map[string][]time.Time{}
		h.changes[owner] = m
	}
	if _, ok := m[uid]; !ok && len(m) >= maxChangeKeys {
		pruneEvents(m, now)
		for len(m) >= maxChangeKeys {
			oldest, at := "", now
			for k, list := range m {
				if last := list[len(list)-1]; oldest == "" || last.Before(at) {
					oldest, at = k, last
				}
			}
			delete(m, oldest)
		}
	}
	list := slices.DeleteFunc(m[uid], func(t time.Time) bool { return now.Sub(t) >= sched.ChangeWindow })
	m[uid] = append(list, now)
}

// pruneEvents drops the events of one mailbox without a recent change.
func pruneEvents(m map[string][]time.Time, now time.Time) {
	for k, list := range m {
		if len(list) == 0 || now.Sub(list[len(list)-1]) >= sched.ChangeWindow {
			delete(m, k)
		}
	}
}

func (h *Handler) pruneChanges() {
	now := h.opts.Now()
	h.cmu.Lock()
	for owner, m := range h.changes {
		pruneEvents(m, now)
		if len(m) == 0 {
			delete(h.changes, owner)
		}
	}
	h.cmu.Unlock()
}

// previous is the stored version of an event to compare a change with:
// the object at the URL, else an object of the same UID in another of the
// owner's calendars (the event is being moved), else nil.
func (h *Handler) previous(rq *request, res *resource, uid string) (*ical.Calendar, error) {
	read := func(o storage.DAVObject) (*ical.Calendar, error) {
		data, err := rq.st.ReadDAVObject(o)
		if errors.Is(err, storage.ErrNoObject) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		cal, err := davobj.DecodeCalendar(data)
		if err != nil {
			return nil, nil
		}
		return cal, nil
	}
	if res.exists && res.obj != nil {
		return read(*res.obj)
	}
	objs, err := rq.st.DAVObjectsByUID(rq.ctx, res.owner.StorageID, uid)
	if err != nil || len(objs) == 0 {
		return nil, err
	}
	return read(objs[0])
}

// pending is the SCHEDULE-STATUS of an invitation handed over for addr.
func pending(dir *directory.Directory, addr string) string {
	if _, dom, ok := config.SplitAddress(addr); ok {
		if _, local := dir.Domain(dom); local {
			return sched.StatusDelivered
		}
	}
	return sched.StatusSent
}

// errTooManyAttendees: the event has more attendees than the server
// schedules for.
var errTooManyAttendees = errors.New("too many attendees")

// reserveInternal counts a change that delivers into calendars of the
// organisation against the sending limits of the signed-in mailbox and the
// calendar's owner; it refuses for a blocked one.
func (h *Handler) reserveInternal(rq *request, res *resource) error {
	boxes := []config.Mailbox{*rq.user}
	if res.owner.StorageID != rq.user.StorageID {
		boxes = append(boxes, *res.owner)
	}
	if p := h.opts.Backend.Sender(); p != nil {
		return p.ReserveInternal(rq.ctx, rq.dir, boxes...)
	}
	for _, b := range boxes {
		bl, err := rq.st.Blocked(rq.ctx, b.StorageID)
		if err != nil {
			return err
		}
		if bl.Blocked {
			return submission.ErrBlocked
		}
	}
	return nil
}

// replyAs is how the signed-in mailbox answers for the attendee of a
// calendar to an organiser inside the organisation: on its own calendars
// as itself, on a team calendar (Write on the shared mailbox) with
// SENT-BY its address; a holder of a share (G4b) does not answer for the
// owner.
func replyAs(rq *request, res *resource) (ok bool, sentBy string) {
	switch {
	case res.view != nil && res.view.Share != nil:
		return false, ""
	case res.view != nil && res.view.Team:
		return res.privs.Has(PrivWriteContent), rq.user.Address
	}
	return res.owner.StorageID == rq.user.StorageID, ""
}

// internalOnly tells whether an attendee address is not mailed: it leads
// to a mailbox of the organiser's organisation (its copy is kept in step)
// or to the organiser mailbox itself (left alone).
func internalOnly(dir *directory.Directory, owner *config.Mailbox) func(string) bool {
	return func(a string) bool { return sched.Internal(dir, owner, a) != nil || sched.Own(dir, owner, a) }
}

// errResourceBooking: a holder tried to create or turn something into a
// booking directly in a resource's calendar; bookings come only from the
// organiser's invitation.
var errResourceBooking = errors.New("bookings come from invitations")

// resourcePut is a holder's PUT in the calendar of a room or equipment
// (G5b-2). An event without organiser (blocking a time) is stored as it
// is. A booking (the stored version has an organiser) keeps everything
// but the resource's PARTSTAT from the stored version, so a holder can
// approve or decline but never move it; the answer then goes to the
// organiser as an attendee's would, with SENT-BY. A new booking, or
// turning a blocked time into one, is refused. It returns the organiser
// of the event to schedule and whether cal was changed.
//
// Every such change holds the resource's booking lock until it is stored,
// so a booking never passes its check against a calendar about to change.
// Accepting a booking that waited is refused (errBookingConflict) when it
// now collides with another booking or a blocked time.
func (h *Handler) resourcePut(rq *request, res *resource, cal *ical.Calendar, org string) (string, bool, error) {
	ctx, cancel := context.WithTimeout(rq.ctx, resourceLockWait)
	unlock, err := h.jobs.LockResource(ctx, res.owner.StorageID)
	cancel()
	if err != nil {
		return "", false, errResourceBusy
	}
	rq.release = append(rq.release, unlock)
	old, err := h.previous(rq, res, sched.UID(cal))
	if err != nil {
		return "", false, err
	}
	oldOrg := ""
	if old != nil {
		oldOrg, _ = sched.Organizer(old)
	}
	switch {
	case oldOrg == "" && org == "":
		return "", false, nil
	case oldOrg == "":
		return "", false, errResourceBooking
	}
	addrs := sched.Addresses(rq.dir, res.owner)
	own := func(a string) bool { return slices.Contains(addrs, a) }
	before := sched.AnswerOf(old, own)
	held := sched.KeepOnlyPartStat(old, cal, own)
	if sched.AnswerOf(cal, own) == "ACCEPTED" && before != "ACCEPTED" {
		if orgBox := sched.Internal(rq.dir, res.owner, oldOrg); orgBox != nil {
			why, err := h.jobs.BookingConflict(rq.ctx, rq.dir, orgBox, res.owner, cal)
			if err != nil {
				return "", false, err
			}
			if why != "" {
				return "", false, &bookingConflict{why: why}
			}
		}
	}
	return oldOrg, held, nil
}

// resourceLockWait bounds how long a holder's change waits for a booking
// of the same resource.
const resourceLockWait = 10 * time.Second

// errResourceBusy: the resource's bookings kept it busy too long.
var errResourceBusy = errors.New("the room or equipment is busy with another booking")

// bookingConflict: a holder accepted a booking that collides.
type bookingConflict struct{ why string }

func (e *bookingConflict) Error() string { return e.why }

// schedulePut decides what a PUT of cal schedules; nil when nothing.
func (h *Handler) schedulePut(rq *request, res *resource, cal *ical.Calendar) (*scheduling, error) {
	org, _ := sched.Organizer(cal)
	held := false
	if res.owner.Resource() {
		var err error
		if org, held, err = h.resourcePut(rq, res, cal, org); err != nil {
			return nil, err
		}
	}
	if org == "" {
		return nil, nil
	}
	uid := sched.UID(cal)
	old, err := h.previous(rq, res, uid)
	if err != nil {
		return nil, err
	}
	addrs := sched.Addresses(rq.dir, res.owner)
	own := func(a string) bool { return slices.Contains(addrs, a) }
	now := h.opts.Now()
	// The server's own state (replies applied, attendees never invited)
	// comes from the stored version, never from the program.
	changed := sched.Reconcile(old, cal) || held
	s := &scheduling{cur: cal, from: org, owner: res.owner.StorageID, uid: uid}
	if !own(org) {
		h.attendeePut(rq, res, s, old, cal, own, &changed)
		if changed {
			s.data = sched.Encode(cal)
		}
		if s.data == nil && len(s.messages) == 0 && len(s.jobs) == 0 {
			return nil, nil
		}
		return s, nil
	}
	if !sched.OrganizerSchedules(cal) {
		if changed {
			s.data = sched.Encode(cal)
			return s, nil
		}
		return nil, nil
	}
	if len(sched.Attendees(cal)) > sched.MaxAttendees {
		return nil, errTooManyAttendees
	}
	plan := sched.PlanOrganizer(old, cal, now)
	ip := sched.PlanInternal(rq.dir, res.owner, old, cal, plan, now)
	inside := internalOnly(rq.dir, res.owner)
	plan.Keep(func(a string) bool { return !inside(a) })
	recips := plan.Recipients()
	irecips := ip.Recipients()
	s.organizer = true
	statuses := map[string]string{}
	ok, sender := mayAs(rq, res, org)
	deliver := false
	switch {
	case len(recips) == 0 && ip.Empty():
		changed = plan.Changes() || changed
		plan.Apply(cal)
	case !ok:
		// Someone the calendar is shared with changed it: nothing is
		// sent or delivered in the owner's name. Attendees they added count
		// as never invited, so the owner's next change does not invite them
		// either.
		for _, a := range append(recips, irecips...) {
			statuses[a] = sched.StatusNoScheduling
		}
		if len(plan.Added) > 0 {
			sched.MarkNotInvited(cal, plan.Added)
			changed = true
		}
	case !h.mayChange(res.owner.StorageID, uid):
		for _, a := range append(recips, irecips...) {
			statuses[a] = sched.StatusNotDelivered
		}
	default:
		changed = plan.Changes() || changed
		plan.Apply(cal)
		s.messages, s.sender, s.count = plan.Messages, sender, true
		for _, a := range recips {
			statuses[a] = pending(rq.dir, a)
		}
		if !ip.Empty() {
			if err := h.reserveInternal(rq, res); err != nil {
				h.log.Info("mail: calendar invitations inside the organisation not delivered", "storage_id", res.owner.StorageID, "err", err)
				for _, r := range ip.Delivered() {
					statuses[r.Address] = sched.StatusNotDelivered
				}
			} else {
				deliver = true
				for _, r := range ip.Delivered() {
					statuses[r.Address] = sched.StatusDelivered
				}
			}
		}
	}
	if sched.SetStatus(cal, statuses) {
		changed = true
	}
	if deliver {
		jobs, err := ip.Jobs(res.owner.StorageID, rq.user.StorageID, uid, cal)
		if errors.Is(err, storage.ErrSchedBody) {
			// Too large to be copied: 5.1 for the attendees inside.
			st := map[string]string{}
			for _, r := range ip.Delivered() {
				st[r.Address] = sched.StatusNotDelivered
			}
			if sched.SetStatus(cal, st) {
				changed = true
			}
		} else if err != nil {
			return nil, err
		}
		// Book jobs are the request's own for BookInline: the worker, woken
		// by the commit, must not take them first, or the PUT would answer
		// before the room did. The inline run claims them regardless; a run
		// that runs out of time hands them back at once.
		for i := range jobs {
			if jobs[i].Kind == storage.SchedBook {
				jobs[i].NotBefore = now.Add(sched.BookInline)
				s.book = true
			}
		}
		s.jobs = jobs
	}
	if changed {
		s.data = sched.Encode(cal)
	}
	if s.data == nil && len(s.messages) == 0 && len(s.jobs) == 0 {
		return nil, nil
	}
	return s, nil
}

// attendeePut is the attendee's side of a PUT: an answer to an organiser
// inside the organisation becomes a reply job, one to an organiser outside
// an iMIP REPLY (G5a). A copy of an event organised inside the
// organisation keeps the stored copy's SEQUENCE and the other attendees'
// answers, which the server keeps in step with the organiser's.
func (h *Handler) attendeePut(rq *request, res *resource, s *scheduling, old, cal *ical.Calendar, own func(string) bool, changed *bool) {
	org := s.from
	orgBox := sched.Internal(rq.dir, res.owner, org)
	if orgBox != nil && old != nil {
		if sched.ResetSequence(old, cal) {
			*changed = true
		}
		if sched.ReconcileAttendee(old, cal, own) {
			*changed = true
		}
		if sched.MarkAttendeeExdates(old, cal) {
			*changed = true
		}
	}
	reply, me := sched.PlanAttendee(old, cal, own, h.opts.Now())
	if sched.DropForceReply(cal) {
		*changed = true
	}
	if reply == nil {
		return
	}
	if orgBox != nil {
		if ok, sentBy := replyAs(rq, res); ok {
			s.jobs = []storage.SchedJob{sched.ReplyJob(*reply, orgBox, org, res.owner.StorageID, rq.user.StorageID, sentBy)}
		}
		return
	}
	ok, sender := mayAs(rq, res, me)
	switch {
	case !ok:
	case !h.mayChange(res.owner.StorageID, s.uid):
		h.log.Info("mail: calendar reply not sent: too many changes of the event", "storage_id", res.owner.StorageID)
	default:
		s.messages, s.from, s.sender, s.count = []sched.Outgoing{*reply}, me, sender, true
	}
}

// send sends the messages; it returns the recipients of those that could
// not be sent (a sending limit, a blocked mailbox).
func (h *Handler) send(rq *request, res *resource, msgs []sched.Outgoing, from, sender string) []string {
	var failed []string
	p := h.opts.Backend.Sender()
	name := res.owner.DisplayName
	client := "unknown"
	if rq.ip != "" {
		client = "[" + rq.ip + "]"
	}
	for _, o := range msgs {
		msg := sched.Message(o, sched.Sending{FromName: name, From: from, Sender: sender, Host: rq.dir.Hostname()}, h.opts.Now())
		var err error
		if p == nil {
			err = errors.New("sending is not available")
		} else {
			err = p.Send(rq.ctx, *rq.user, submission.Envelope{From: from, To: o.To}, bytes.NewReader(msg),
				submission.Via{From: client, With: "HTTPS (calendar)"})
		}
		if err != nil {
			h.log.Info("mail: calendar message not sent", "storage_id", rq.user.StorageID, "method", o.Method, "err", err)
			failed = append(failed, o.To...)
		}
	}
	return failed
}

// afterPut sends what a stored PUT schedules. When invitations could not
// be sent, the organiser's event is stored again with SCHEDULE-STATUS 5.1
// on those attendees; it returns the object and data as stored then.
func (h *Handler) afterPut(rq *request, res *resource, s *scheduling, obj storage.DAVObject, data []byte) (storage.DAVObject, []byte) {
	if s == nil {
		return obj, data
	}
	if s.count {
		h.recordChange(s.owner, s.uid)
	}
	if len(s.messages) == 0 {
		return obj, data
	}
	failed := h.send(rq, res, s.messages, s.from, s.sender)
	if !s.organizer || len(failed) == 0 {
		return obj, data
	}
	statuses := map[string]string{}
	for _, a := range failed {
		statuses[a] = sched.StatusNotDelivered
	}
	if !sched.SetStatus(s.cur, statuses) {
		return obj, data
	}
	out := sched.Encode(s.cur)
	info, _, err := davobj.ParseCalendar(out, res.coll.Components)
	if err != nil {
		return obj, data
	}
	o2, _, err := rq.st.PutDAVObject(rq.ctx, *res.coll, res.name, out, info,
		storage.PutCondition{IfMatch: []string{obj.ETag()}, KeepScheduleTag: true})
	if err != nil {
		h.log.Info("mail: calendar sending status not stored", "storage_id", res.owner.StorageID, "err", err)
		return obj, data
	}
	return o2, out
}

// scheduleDelete decides what deleting an event (old) schedules, before
// it is deleted: CANCEL from its organiser, REPLY DECLINED from an
// attendee (none with noReply, Schedule-Reply: F, RFC 6638 section 8.1);
// nothing when the event is in another of the owner's calendars too (it is
// being moved). nil when nothing.
func (h *Handler) scheduleDelete(rq *request, res *resource, old *ical.Calendar, noReply bool) (*scheduling, error) {
	org, _ := sched.Organizer(old)
	if org == "" {
		return nil, nil
	}
	uid := sched.UID(old)
	objs, err := rq.st.DAVObjectsByUID(rq.ctx, res.owner.StorageID, uid)
	if err != nil {
		return nil, err
	}
	for _, o := range objs {
		if o.CollectionID != res.coll.ID {
			return nil, nil
		}
	}
	addrs := sched.Addresses(rq.dir, res.owner)
	own := func(a string) bool { return slices.Contains(addrs, a) }
	now := h.opts.Now()
	s := &scheduling{from: org, owner: res.owner.StorageID, uid: uid}
	if own(org) {
		plan := sched.PlanOrganizer(old, nil, now)
		ip := sched.PlanInternal(rq.dir, res.owner, old, nil, plan, now)
		inside := internalOnly(rq.dir, res.owner)
		plan.Keep(func(a string) bool { return !inside(a) })
		if len(plan.Messages) == 0 && ip.Empty() {
			return nil, nil
		}
		ok, sender := mayAs(rq, res, org)
		if !ok {
			return nil, nil
		}
		if !h.mayChange(res.owner.StorageID, uid) {
			h.log.Info("mail: calendar message not sent: too many changes of the event", "storage_id", res.owner.StorageID)
			return nil, nil
		}
		s.organizer, s.messages, s.sender, s.count = true, plan.Messages, sender, true
		if !ip.Empty() {
			err := h.reserveInternal(rq, res)
			if err == nil {
				s.jobs, err = ip.Jobs(res.owner.StorageID, rq.user.StorageID, uid, nil)
			}
			if err != nil {
				h.log.Info("mail: calendar cancellations inside the organisation not delivered", "storage_id", res.owner.StorageID, "err", err)
				s.jobs = nil
			}
		}
		return s, nil
	}
	if noReply {
		return nil, nil
	}
	reply, me := sched.PlanAttendee(old, nil, own, now)
	if reply == nil {
		return nil, nil
	}
	if orgBox := sched.Internal(rq.dir, res.owner, org); orgBox != nil {
		if ok, sentBy := replyAs(rq, res); ok {
			s.jobs = []storage.SchedJob{sched.ReplyJob(*reply, orgBox, org, res.owner.StorageID, rq.user.StorageID, sentBy)}
			return s, nil
		}
		return nil, nil
	}
	ok, sender := mayAs(rq, res, me)
	if !ok {
		return nil, nil
	}
	if !h.mayChange(res.owner.StorageID, uid) {
		h.log.Info("mail: calendar message not sent: too many changes of the event", "storage_id", res.owner.StorageID)
		return nil, nil
	}
	s.messages, s.from, s.sender, s.count = []sched.Outgoing{*reply}, me, sender, true
	return s, nil
}

// afterDelete sends what a deletion scheduled.
func (h *Handler) afterDelete(rq *request, res *resource, s *scheduling) {
	if s == nil {
		return
	}
	if s.count {
		h.recordChange(s.owner, s.uid)
	}
	if len(s.messages) > 0 {
		h.send(rq, res, s.messages, s.from, s.sender)
	}
}
