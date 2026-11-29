package dav

import (
	"bytes"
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

// Implicit scheduling (RFC 6638, G5a): a PUT or DELETE of a calendar
// object an organiser or attendee changes sends iTIP messages by mail
// (iMIP) through the submission pipeline. Only PUT and DELETE over DAV do:
// deleting a collection, importing, restoring and deleting a mailbox never
// send. Changes are compared with the stored version, found by UID across
// all of the owner's calendars, so moving an event (PUT in the new
// calendar, then DELETE in the old one) sends nothing.

// maxChangeKeys bounds the table of changes per event.
const maxChangeKeys = 100_000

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

// countChange counts a change of an event that sends mail; false when the
// event had MaxChanges such changes in the last ChangeWindow.
func (h *Handler) countChange(owner, uid string) bool {
	key := owner + "\x00" + uid
	now := h.opts.Now()
	h.cmu.Lock()
	defer h.cmu.Unlock()
	list := slices.DeleteFunc(h.changes[key], func(t time.Time) bool { return now.Sub(t) >= sched.ChangeWindow })
	if len(list) >= sched.MaxChanges {
		h.changes[key] = list
		return false
	}
	if len(list) == 0 && len(h.changes) >= maxChangeKeys {
		return false
	}
	h.changes[key] = append(list, now)
	return true
}

func (h *Handler) pruneChanges() {
	now := h.opts.Now()
	h.cmu.Lock()
	for k, list := range h.changes {
		if len(list) == 0 || now.Sub(list[len(list)-1]) >= sched.ChangeWindow {
			delete(h.changes, k)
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

// schedulePut decides what a PUT of cal schedules; nil when nothing.
func (h *Handler) schedulePut(rq *request, res *resource, cal *ical.Calendar) (*scheduling, error) {
	org, _ := sched.Organizer(cal)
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
	if !own(org) {
		reply, me := sched.PlanAttendee(old, cal, own, now)
		if reply == nil {
			return nil, nil
		}
		ok, sender := mayAs(rq, res, me)
		if !ok {
			return nil, nil
		}
		if !h.countChange(res.owner.StorageID, uid) {
			h.log.Info("mail: calendar reply not sent: too many changes of the event", "storage_id", res.owner.StorageID)
			return nil, nil
		}
		return &scheduling{cur: cal, messages: []sched.Outgoing{*reply}, from: me, sender: sender}, nil
	}
	if !sched.OrganizerSchedules(cal) {
		return nil, nil
	}
	if len(sched.Attendees(cal)) > sched.MaxAttendees {
		return nil, errTooManyAttendees
	}
	plan := sched.PlanOrganizer(old, cal, now)
	recips := plan.Recipients()
	s := &scheduling{organizer: true, cur: cal, from: org}
	statuses := map[string]string{}
	changed := false
	ok, sender := mayAs(rq, res, org)
	switch {
	case len(recips) == 0:
		changed = plan.Changes()
		plan.Apply(cal)
	case !ok:
		// Someone the calendar is shared with changed it: nothing is
		// sent in the owner's name.
		for _, a := range recips {
			statuses[a] = sched.StatusNoScheduling
		}
	case !h.countChange(res.owner.StorageID, uid):
		for _, a := range recips {
			statuses[a] = sched.StatusNotDelivered
		}
	default:
		changed = plan.Changes()
		plan.Apply(cal)
		s.messages, s.sender = plan.Messages, sender
		for _, a := range recips {
			statuses[a] = pending(rq.dir, a)
		}
	}
	if sched.SetStatus(cal, statuses) {
		changed = true
	}
	if changed {
		s.data = sched.Encode(cal)
	}
	if s.data == nil && len(s.messages) == 0 {
		return nil, nil
	}
	return s, nil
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
	if s == nil || len(s.messages) == 0 {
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

// afterDelete sends what deleting an event schedules: CANCEL from its
// organiser, REPLY DECLINED from an attendee; nothing when the event is
// still in another of the owner's calendars (it was moved).
func (h *Handler) afterDelete(rq *request, res *resource, old *ical.Calendar) {
	org, _ := sched.Organizer(old)
	if org == "" {
		return
	}
	uid := sched.UID(old)
	if objs, err := rq.st.DAVObjectsByUID(rq.ctx, res.owner.StorageID, uid); err != nil || len(objs) > 0 {
		return
	}
	addrs := sched.Addresses(rq.dir, res.owner)
	own := func(a string) bool { return slices.Contains(addrs, a) }
	now := h.opts.Now()
	var msgs []sched.Outgoing
	from := org
	if own(org) {
		msgs = sched.PlanOrganizer(old, nil, now).Messages
	} else if reply, me := sched.PlanAttendee(old, nil, own, now); reply != nil {
		msgs, from = []sched.Outgoing{*reply}, me
	}
	if len(msgs) == 0 {
		return
	}
	ok, sender := mayAs(rq, res, from)
	if !ok {
		return
	}
	if !h.countChange(res.owner.StorageID, uid) {
		h.log.Info("mail: calendar message not sent: too many changes of the event", "storage_id", res.owner.StorageID)
		return
	}
	h.send(rq, res, msgs, from, sender)
}
