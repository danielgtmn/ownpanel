package sched

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"time"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Running scheduling jobs (G5b-1a). Every job re-checks at run time what
// held when it was written: both mailboxes still exist in one
// organisation, the organiser is not blocked, an address still leads to
// the mailbox it was resolved to. A recipient's object of the event's UID
// is only changed when it is a copy of the same organiser's event (its
// ORGANIZER leads to the organiser mailbox and is none of the recipient's
// own addresses); otherwise nothing is written for that recipient (5.1).
// Copies are written with If-Match on the ETag they were read with and
// read again when an attendee's program wrote meanwhile.

// MaxJobAttempts is how often a job is tried before its recipients get
// 5.1; jobBackoff the waits between the tries.
const MaxJobAttempts = 10

var jobBackoff = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// maxWriteTries is how often a copy is read, merged and written again
// when it changed meanwhile, before the job goes back to wait.
const maxWriteTries = 3

// Runner runs scheduling jobs.
type Runner struct {
	Store *storage.Store
	// Directory returns the current configuration view.
	Directory func() *directory.Directory
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	Log *slog.Logger
	// BeforeWrite, when set, is called before a copy is written (tests).
	BeforeWrite func(job storage.SchedJob, sid string)
	// Notify delivers a notification mail (NotificationMail) to a mailbox
	// here; nil sends none.
	Notify func(ctx context.Context, to *config.Mailbox, msg []byte) error

	// locks serialise bookings per resource (book jobs, G5b-2).
	locks resourceLocks
}

func (r *Runner) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

func (r *Runner) log() *slog.Logger {
	if r.Log == nil {
		return slog.Default()
	}
	return r.Log
}

// errPermanent marks errors a retry cannot help (5.1 at once).
var errPermanent = errors.New("not deliverable")

// permanent tells whether a storage error stays the same however often
// the write is tried.
func permanent(err error) bool {
	var uc *storage.UIDConflictError
	return errors.Is(err, errPermanent) || errors.Is(err, storage.ErrOverQuota) || errors.Is(err, storage.ErrTooManyObjects) ||
		errors.Is(err, storage.ErrTooManyCollections) || errors.Is(err, storage.ErrInvalidDAVName) || errors.Is(err, storage.ErrSchedBody) ||
		errors.As(err, &uc)
}

// RunOnce claims one job that may run now and runs it; ok is false when
// there was none.
func (r *Runner) RunOnce(ctx context.Context) (ok bool, err error) {
	job, ok, err := r.Store.ClaimSchedJob(ctx, r.now())
	if err != nil || !ok {
		return false, err
	}
	r.Run(ctx, job)
	return true, nil
}

// Run runs a claimed job to its end, or sends it back to wait after a
// transient error.
func (r *Runner) Run(ctx context.Context, job storage.SchedJob) { r.run(ctx, job, false) }

// RunInline runs a claimed job for the request handler until ctx ends
// (BookInline); a job not finished by then goes back to wait, with the
// results so far, for the worker to go on at once.
func (r *Runner) RunInline(ctx context.Context, job storage.SchedJob) { r.run(ctx, job, true) }

func (r *Runner) run(ctx context.Context, job storage.SchedJob, inline bool) {
	var err error
	switch job.Kind {
	case storage.SchedDeliver:
		err = r.deliver(ctx, &job)
	case storage.SchedReply:
		err = r.reply(ctx, &job)
	case storage.SchedRefresh:
		err = r.refresh(ctx, &job)
	case storage.SchedBook:
		err = r.book(ctx, &job)
	default:
		err = fmt.Errorf("%w: unknown kind %q", errPermanent, job.Kind)
	}
	if ctx.Err() != nil {
		if inline {
			job.State, job.NotBefore = storage.JobPending, time.Time{}
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := r.Store.SaveSchedJob(sctx, job, r.now()); err != nil {
				r.log().Error("mail: calendar scheduling job not saved", "job", job.Seq, "err", err)
			}
		}
		// Shutting down: the lease runs out and the job is claimed again.
		return
	}
	job.State = storage.JobDone
	if err != nil {
		job.Attempts++
		job.LastError = err.Error()
		r.log().Info("mail: calendar scheduling job failed", "job", job.Seq, "kind", job.Kind, "attempt", job.Attempts, "err", err)
		if job.Attempts < MaxJobAttempts && !permanent(err) {
			job.State = storage.JobPending
			job.NotBefore = r.now().Add(jobBackoff[min(job.Attempts, len(jobBackoff))-1])
			if err := r.Store.SaveSchedJob(ctx, job, r.now()); err != nil {
				r.log().Error("mail: calendar scheduling job not saved", "job", job.Seq, "err", err)
			}
			return
		}
		job.State = storage.JobFailed
		for i := range job.Recipients {
			if job.Recipients[i].Result == storage.ResultPending {
				job.Recipients[i].Result = StatusNotDelivered
			}
		}
	}
	r.finish(ctx, job)
	if err := r.Store.SaveSchedJob(ctx, job, r.now()); err != nil {
		r.log().Error("mail: calendar scheduling job not saved", "job", job.Seq, "err", err)
	}
}

// progress stores the results so far and renews the lease.
func (r *Runner) progress(ctx context.Context, job *storage.SchedJob) error {
	return r.Store.SaveSchedJob(ctx, *job, r.now())
}

// finish writes a job's results where they are shown: a deliver job's
// failures as SCHEDULE-STATUS on the organiser's copy, a reply job's
// outcome on the ORGANIZER of the attendee's copy. Both keep the
// Schedule-Tag.
func (r *Runner) finish(ctx context.Context, job storage.SchedJob) {
	dir := r.Directory()
	org, ok := dir.MailboxByStorageID(job.OrganiserSID)
	if !ok {
		return
	}
	switch job.Kind {
	case storage.SchedDeliver, storage.SchedBook:
		statuses := map[string]string{}
		for _, rc := range job.Recipients {
			if rc.Result == StatusInvalidUser || rc.Result == StatusNotDelivered || rc.Result == StatusNoAuthority && job.Kind == storage.SchedBook {
				statuses[rc.Address] = rc.Result
			}
		}
		if len(statuses) == 0 || job.Method != MethodRequest {
			return
		}
		own := Addresses(dir, org)
		r.update(ctx, job, org.StorageID, func(cal *ical.Calendar) bool {
			if a, _ := Organizer(cal); !slices.Contains(own, a) {
				return false
			}
			return SetStatus(cal, statuses)
		})
	case storage.SchedReply:
		att, ok := dir.MailboxByStorageID(job.SourceSID)
		if !ok || len(job.Recipients) == 0 {
			return
		}
		status := job.Recipients[0].Result
		if status != StatusSuccess {
			status = StatusNotDelivered
		}
		r.update(ctx, job, att.StorageID, func(cal *ical.Calendar) bool {
			return copyOrganizerOK(dir, cal, org, att) && SetOrganizerStatus(cal, status)
		})
	}
}

// update changes the objects of the job's UID of mailbox sid with fn
// (true: changed) as the server's own change: the Schedule-Tag stays.
// Errors are logged; the status is not worth failing a job for.
func (r *Runner) update(ctx context.Context, job storage.SchedJob, sid string, fn func(*ical.Calendar) bool) {
	objs, err := r.Store.DAVObjectsByUID(ctx, sid, job.UID)
	if err != nil {
		r.log().Error("mail: calendar scheduling status", "storage_id", sid, "err", err)
		return
	}
	for _, o := range objs {
		err := r.rewrite(ctx, sid, job.UID, o, func(cal *ical.Calendar) (bool, bool, []storage.SchedJob) { return fn(cal), true, nil })
		if err != nil && !errors.Is(err, storage.ErrOverQuota) {
			r.log().Info("mail: calendar scheduling status not stored", "storage_id", sid, "err", err)
		}
	}
}

// rewrite reads object o (of mailbox sid, event uid), lets fn change it
// (changed; keep: the Schedule-Tag stays; jobs to write with it) and
// stores it with If-Match, reading it again up to maxWriteTries times when
// it changed meanwhile. An object gone meanwhile is left.
func (r *Runner) rewrite(ctx context.Context, sid, uid string, o storage.DAVObject, fn func(*ical.Calendar) (changed, keep bool, jobs []storage.SchedJob)) error {
	for try := 0; try < maxWriteTries; try++ {
		if try > 0 {
			n, found, err := r.find(ctx, sid, uid, o.CollectionID)
			if err != nil {
				return err
			}
			if !found {
				return nil
			}
			o = n
		}
		data, err := r.Store.ReadDAVObject(o)
		if errors.Is(err, storage.ErrNoObject) {
			continue
		}
		if err != nil {
			return err
		}
		cal, err := davobj.DecodeCalendar(data)
		if err != nil {
			return nil
		}
		changed, keep, jobs := fn(cal)
		if !changed {
			return nil
		}
		out := Encode(cal)
		if bytes.Equal(out, data) {
			return nil
		}
		info, _, err := davobj.ParseCalendar(out, nil)
		if err != nil {
			return fmt.Errorf("%w: %v", errPermanent, err)
		}
		_, _, err = r.Store.PutDAVObject(ctx, storage.DAVCollection{ID: o.CollectionID, StorageID: sid}, o.Name, out, info,
			storage.PutCondition{IfMatch: []string{o.ETag()}, KeepScheduleTag: keep}, jobs...)
		if errors.Is(err, storage.ErrPrecondition) {
			continue
		}
		return err
	}
	return errors.New("the object kept changing")
}

// find is the object of uid in collection coll of mailbox sid.
func (r *Runner) find(ctx context.Context, sid, uid, coll string) (storage.DAVObject, bool, error) {
	list, err := r.Store.DAVObjectsByUID(ctx, sid, uid)
	if err != nil {
		return storage.DAVObject{}, false, err
	}
	for _, n := range list {
		if n.CollectionID == coll {
			return n, true, nil
		}
	}
	return storage.DAVObject{}, false, nil
}

// ---- deliver ----

func (r *Runner) deliver(ctx context.Context, job *storage.SchedJob) error {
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
			var d delivered
			d, err = r.deliverTo(ctx, dir, org, job, body, rc)
			res = d.status
			if err != nil && !permanent(err) {
				return err
			}
			if err != nil {
				r.log().Info("mail: calendar invitation not delivered", "storage_id", rc.SID, "err", err)
				res = StatusNotDelivered
			} else if res == StatusDelivered && rc.Announce {
				if err := r.announce(ctx, dir, job, i, body, d); err != nil {
					return err
				}
			}
		}
		rc.Result = res
		if err := r.progress(ctx, job); err != nil {
			return err
		}
	}
	return nil
}

// delivered is what deliverTo did for one recipient.
type delivered struct {
	status string
	// to is the recipient's mailbox, copy the version of the event it got
	// (a REQUEST); invited: a new copy, or one cancelled before.
	to      *config.Mailbox
	copy    *ical.Calendar
	invited bool
}

// deliverTo brings the job's change into recipient rc's copies.
func (r *Runner) deliverTo(ctx context.Context, dir *directory.Directory, org *config.Mailbox, jp *storage.SchedJob, body *ical.Calendar, rc *storage.SchedRecipient) (delivered, error) {
	var d delivered
	st, err := r.deliverCopy(ctx, dir, org, jp, body, rc, &d)
	d.status = st
	return d, err
}

func (r *Runner) deliverCopy(ctx context.Context, dir *directory.Directory, org *config.Mailbox, jp *storage.SchedJob, body *ical.Calendar, rc *storage.SchedRecipient, d *delivered) (string, error) {
	job := *jp
	m := Internal(dir, org, rc.Address)
	if m == nil || m.StorageID != rc.SID {
		return StatusInvalidUser, nil
	}
	d.to = m
	objs, err := r.Store.DAVObjectsByUID(ctx, m.StorageID, job.UID)
	if err != nil {
		return "", err
	}
	// Every object of the UID must be a copy of this organiser's event;
	// the recipient's own data, or another organiser's event that shares
	// the UID, is never overwritten.
	var copies []storage.DAVObject
	for _, o := range objs {
		data, err := r.Store.ReadDAVObject(o)
		if errors.Is(err, storage.ErrNoObject) {
			continue
		}
		if err != nil {
			return "", err
		}
		cal, err := davobj.DecodeCalendar(data)
		if err != nil || !copyOrganizerOK(dir, cal, org, m) {
			return StatusNotDelivered, nil
		}
		copies = append(copies, o)
	}
	var in *ical.Calendar
	if job.Method == MethodRequest {
		if in = CopyFor(body, rc.Address); in == nil {
			return ResultSkipped, nil
		}
		if len(Encode(in)) > MaxCopyBytes {
			return StatusNotDelivered, nil
		}
	}
	d.copy = in
	if len(copies) == 0 {
		if job.Method != MethodRequest || !rc.Create || Cancelled(body) || attendeePartStat(body, rc.Address) == "DECLINED" {
			return ResultSkipped, nil
		}
		d.invited = true
		return r.create(ctx, jp, rc, org, m, in)
	}
	if in != nil {
		// A calendar takes only its component set: an event that became a
		// task does not go into a calendar for events.
		colls, err := r.Store.DAVCollections(ctx, m.StorageID, davobj.Calendar)
		if err != nil {
			return "", err
		}
		comp := davobj.CompEvent
		if mc := master(in); mc != nil {
			comp = mc.Name
		}
		for _, o := range copies {
			for _, c := range colls {
				if c.ID == o.CollectionID && len(c.Components) > 0 && !slices.Contains(c.Components, comp) {
					return StatusNotDelivered, nil
				}
			}
		}
	}
	result := ResultSkipped
	for _, o := range copies {
		applied, tooLarge := false, false
		err := r.rewrite(ctx, m.StorageID, job.UID, o, func(stored *ical.Calendar) (bool, bool, []storage.SchedJob) {
			applied = false
			if maxSeq(body) < maxSeq(stored) && !(job.Method == MethodRequest && Cancelled(stored)) {
				return false, false, nil
			}
			applied = true
			if job.Method == MethodRequest && Cancelled(stored) && !Cancelled(in) {
				d.invited = true
			}
			var next *ical.Calendar
			if job.Method == MethodCancel {
				next = clone(stored)
				if !CancelCopy(next, body) {
					return false, false, nil
				}
			} else {
				next = MergeCopy(stored, in, rc.Address)
			}
			keep := OnlyOthersAnswers(stored, next, rc.Address)
			if len(Encode(next)) > MaxCopyBytes {
				applied, tooLarge = false, true
				return false, false, nil
			}
			if r.BeforeWrite != nil {
				r.BeforeWrite(job, m.StorageID)
			}
			stored.Children = next.Children
			stored.Props = next.Props
			return true, keep, nil
		})
		if err != nil {
			return "", err
		}
		if tooLarge {
			return StatusNotDelivered, nil
		}
		if applied {
			result = StatusDelivered
		}
	}
	return result, nil
}

// announce tells recipient i of a deliver job, whose copy the job changed
// (d), about a new invitation, a reschedule or a cancellation (G5b-1b):
// the iTIP message as an item of their scheduling inbox, named after the
// job and recipient so that a retry never doubles it, and a notification
// mail unless they turned it off. Mailboxes nobody signs in to get
// neither; a full mailbox gets no item (the copy is what counts).
func (r *Runner) announce(ctx context.Context, dir *directory.Directory, job *storage.SchedJob, i int, body *ical.Calendar, d delivered) error {
	m := d.to
	if m == nil || m.NoSignIn() {
		return nil
	}
	rc := &job.Recipients[i]
	kind := NoticeChanged
	var msg *ical.Calendar
	switch {
	case job.Method == MethodCancel:
		kind, msg = NoticeCancelled, clone(body)
	case d.copy == nil:
		return nil
	case Cancelled(d.copy):
		kind, msg = NoticeCancelled, clone(d.copy)
		msg.Props.SetText(ical.PropMethod, MethodCancel)
	default:
		if d.invited {
			kind = NoticeInvited
		}
		msg = clone(d.copy)
		msg.Props.SetText(ical.PropMethod, MethodRequest)
	}
	data := Encode(msg)
	if info, _, err := davobj.ParseCalendar(data, nil); err == nil {
		err := r.Store.AddDAVInboxItem(ctx, m.StorageID, fmt.Sprintf("%s-%d.ics", job.ID, i), data, info)
		if err != nil && !errors.Is(err, storage.ErrOverQuota) {
			return err
		}
	}
	if rc.Notified || r.Notify == nil {
		return nil
	}
	on, err := r.Store.InvitationMail(ctx, m.StorageID)
	if err != nil || !on {
		return err
	}
	from, _ := Organizer(body)
	org, ok := dir.MailboxByStorageID(job.OrganiserSID)
	if from == "" || !ok {
		return nil
	}
	// Handed over at most once: a retry after a crash sends none rather
	// than a second one.
	rc.Notified = true
	if err := r.progress(ctx, job); err != nil {
		return err
	}
	allowed, last, err := r.mayNotify(ctx, org.StorageID, m.StorageID)
	if err != nil || !allowed {
		// Past the limits only the notice in the inbox remains.
		return err
	}
	view := msg
	if d.copy != nil {
		view = d.copy
	}
	n := Notice{Kind: kind, FromName: org.DisplayName, From: from, To: rc.Address, Cal: view, Host: dir.Hostname(), Last: last}
	if job.ActorSID != "" && job.ActorSID != job.OrganiserSID {
		// A holder of the organiser's calendar made the change.
		if actor, ok := dir.MailboxByStorageID(job.ActorSID); ok {
			n.Sender = actor.Address
		}
	}
	mail := NotificationMail(n, r.now())
	if err := r.Notify(ctx, m, mail); err != nil {
		r.log().Info("mail: calendar notification not delivered", "storage_id", m.StorageID, "err", err)
	}
	return nil
}

// mayNotify counts a notification mail from organiser org to mailbox
// rcpt against its limits (MaxNoticeMailsPerHour and MaxNoticeMailsPerDay
// per pair, MaxNoticeMailsPerOrganiser per organiser and hour); ok is false
// beyond them. last tells that this mail uses up a pair's limit, so it says
// that further changes only show in the calendar for a while.
func (r *Runner) mayNotify(ctx context.Context, org, rcpt string) (ok, last bool, err error) {
	now := r.now()
	pair, own := KeyNoticeMails+org+":"+rcpt, KeyNoticeMails+org
	hour, day := now.Add(-time.Hour), now.Add(-24*time.Hour)
	inHour, err := r.Store.CountMarks(ctx, pair, hour)
	if err != nil || inHour >= MaxNoticeMailsPerHour {
		return false, false, err
	}
	inDay, err := r.Store.CountMarks(ctx, pair, day)
	if err != nil || inDay >= MaxNoticeMailsPerDay {
		return false, false, err
	}
	if ok, err := r.Store.ReserveMarks(ctx, own, 1, MaxNoticeMailsPerOrganiser, hour, now); err != nil || !ok {
		return false, false, err
	}
	if _, err := r.Store.ReserveMarks(ctx, pair, 1, MaxNoticeMailsPerDay, day, now); err != nil {
		return false, false, err
	}
	return true, inHour+1 == MaxNoticeMailsPerHour || inDay+1 == MaxNoticeMailsPerDay, nil
}

// create stores a new copy in the recipient's default calendar. The new
// copy counts against MaxNewCopies once per job and recipient, however
// often the job is tried. A name taken by another object gives way to one
// with a random suffix.
func (r *Runner) create(ctx context.Context, job *storage.SchedJob, rc *storage.SchedRecipient, org, m *config.Mailbox, in *ical.Calendar) (string, error) {
	now := r.now()
	if !rc.Counted {
		ok, err := r.Store.ReserveMarks(ctx, KeySchedCopies+org.StorageID+":"+m.StorageID, 1, MaxNewCopies, now.Add(-24*time.Hour), now)
		if err != nil {
			return "", err
		}
		if !ok {
			return StatusNotDelivered, nil
		}
		rc.Counted = true
		if err := r.progress(ctx, job); err != nil {
			return "", err
		}
	}
	comp := davobj.CompEvent
	if mc := master(in); mc != nil {
		comp = mc.Name
	}
	coll, err := r.defaultCalendar(ctx, m.StorageID, comp)
	if err != nil {
		return "", err
	}
	out := Encode(in)
	info, _, err := davobj.ParseCalendar(out, coll.Components)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errPermanent, err)
	}
	if r.BeforeWrite != nil {
		r.BeforeWrite(*job, m.StorageID)
	}
	name := copyName(job.UID, "")
	for try := 0; try < 5; try++ {
		_, _, err = r.Store.PutDAVObject(ctx, coll, name, out, info, storage.PutCondition{IfNoneMatch: []string{"*"}})
		var uc *storage.UIDConflictError
		switch {
		case err == nil:
			return StatusDelivered, nil
		case errors.Is(err, storage.ErrPrecondition):
			// The name belongs to another object.
			name = copyName(job.UID, randomSuffix())
		case errors.As(err, &uc):
			// The recipient's program stored the UID meanwhile: the next
			// try looks at it.
			return "", errors.New("the event was stored meanwhile")
		default:
			return "", err
		}
	}
	return "", fmt.Errorf("%w: no free name", errPermanent)
}

func randomSuffix() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

var simpleName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]{0,100}$`)

// copyName is the object name of a new copy: the UID when it is a simple
// name, else a hash of it, with suffix (if any) after a dash.
func copyName(uid, suffix string) string {
	base := uid
	if !simpleName.MatchString(uid) {
		sum := sha256.Sum256([]byte(uid))
		base = hex.EncodeToString(sum[:16])
	}
	if suffix != "" {
		base += "-" + suffix
	}
	return base + ".ics"
}

// defaultCalendar is where a new copy of a component goes in mailbox sid:
// the calendar the person chose (schedule-default-calendar-URL), else the
// calendar "calendar", else the first own calendar that takes the
// component; "calendar" is created when the mailbox has none of that name.
func (r *Runner) defaultCalendar(ctx context.Context, sid, comp string) (storage.DAVCollection, error) {
	colls, err := r.Store.DAVCollections(ctx, sid, davobj.Calendar)
	if err != nil {
		return storage.DAVCollection{}, err
	}
	takes := func(c storage.DAVCollection) bool {
		return len(c.Components) == 0 || slices.Contains(c.Components, comp)
	}
	chosen, err := r.Store.ScheduleDefault(ctx, sid)
	if err != nil {
		return storage.DAVCollection{}, err
	}
	for _, c := range colls {
		if chosen != "" && c.ID == chosen && takes(c) {
			return c, nil
		}
	}
	haveDefault := false
	for _, c := range colls {
		if c.Name == storage.DefaultCalendar {
			haveDefault = true
			if takes(c) {
				return c, nil
			}
		}
	}
	for _, c := range colls {
		if takes(c) {
			return c, nil
		}
	}
	if haveDefault {
		return storage.DAVCollection{}, fmt.Errorf("%w: no calendar takes %s", errPermanent, comp)
	}
	c, err := r.Store.CreateDAVCollection(ctx, sid, storage.DAVCollection{Kind: davobj.Calendar, Name: storage.DefaultCalendar, DisplayName: "Calendar"})
	if errors.Is(err, storage.ErrCollectionExists) {
		return r.Store.DAVCollection(ctx, sid, davobj.Calendar, storage.DefaultCalendar)
	}
	return c, err
}

// ---- reply ----

func (r *Runner) reply(ctx context.Context, job *storage.SchedJob) error {
	if len(job.Recipients) == 0 || job.Recipients[0].Result != storage.ResultPending {
		return nil
	}
	rc := &job.Recipients[0]
	res, err := r.applyReply(ctx, *job)
	if err != nil && !permanent(err) {
		return err
	}
	if err != nil {
		res = StatusNotDelivered
	}
	rc.Result = res
	return nil
}

func (r *Runner) applyReply(ctx context.Context, job storage.SchedJob) (string, error) {
	dir := r.Directory()
	org, ok1 := dir.MailboxByStorageID(job.OrganiserSID)
	att, ok2 := dir.MailboxByStorageID(job.SourceSID)
	if !ok1 || !ok2 {
		return StatusInvalidUser, nil
	}
	o1, ok1 := dir.OrganisationOf(org.StorageID)
	o2, ok2 := dir.OrganisationOf(att.StorageID)
	if !ok1 || !ok2 || o1 != o2 {
		return StatusInvalidUser, nil
	}
	reply, err := davobj.DecodeCalendar(job.Body)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errPermanent, err)
	}
	from := ""
	for _, c := range events(reply) {
		if list := c.Props.Values(ical.PropAttendee); len(list) == 1 {
			from = Address(list[0].Value)
		}
		break
	}
	if from == "" || !slices.Contains(Addresses(dir, att), from) {
		return StatusNotDelivered, nil
	}
	return r.applyReplyTo(ctx, dir, org, job.UID, reply, from, job.ID+"-0.ics")
}

// applyReplyTo applies reply, the answer of attendee address from, to
// org's copy of event uid (with a refresh of the other attendees).
func (r *Runner) applyReplyTo(ctx context.Context, dir *directory.Directory, org *config.Mailbox, uid string, reply *ical.Calendar, from, item string) (string, error) {
	objs, err := r.Store.DAVObjectsByUID(ctx, org.StorageID, uid)
	if err != nil {
		return "", err
	}
	own := Addresses(dir, org)
	found, refused := false, false
	var notice *ical.Calendar
	now := r.now()
	for _, o := range objs {
		var tried *ical.Calendar
		err := r.rewrite(ctx, org.StorageID, uid, o, func(stored *ical.Calendar) (bool, bool, []storage.SchedJob) {
			tried = nil
			if a, _ := Organizer(stored); a == "" || !slices.Contains(own, a) {
				return false, false, nil
			}
			for _, c := range events(stored) {
				if attendeeIn(c, from) != nil {
					found = true
				}
			}
			applied, no := applyReply(stored, reply, from, now)
			refused = refused || no
			if len(applied) == 0 {
				return false, false, nil
			}
			// Only what was applied shows in the organiser's inbox.
			tried = replyNotice(stored, applied, from, replyComment(reply), now)
			setSentBy(stored, reply, from)
			return true, true, RefreshJob(dir, org, stored, from)
		})
		if errors.Is(err, storage.ErrOverQuota) {
			return StatusNotDelivered, nil
		}
		if err != nil {
			return "", err
		}
		if tried != nil && notice == nil {
			notice = tried
		}
	}
	// A reply applied in part is a success (2.0); 5.1 only when nothing
	// of it could be applied because of the limits of overrides.
	if !found || refused && notice == nil {
		return StatusNotDelivered, nil
	}
	// The organiser's scheduling inbox shows the answer (G5b-1b).
	if !org.NoSignIn() && notice != nil {
		data := Encode(notice)
		if info, _, err := davobj.ParseCalendar(data, nil); err == nil {
			err := r.Store.AddDAVInboxItem(ctx, org.StorageID, item, data, info)
			if err != nil && !errors.Is(err, storage.ErrOverQuota) {
				return "", err
			}
		}
	}
	return StatusSuccess, nil
}

// replyComment is the COMMENT of a reply (a room's reason for declining,
// G5b-2), "" when it has none. People's replies are reduced to what
// identifies the answer (replyBody), so only the server's own carry one.
func replyComment(reply *ical.Calendar) string {
	for _, c := range events(reply) {
		if v := propText(c, ical.PropComment); v != "" {
			return v
		}
	}
	return ""
}

// replyNotice is the REPLY of attendee from as the organiser's inbox
// shows it: per component of the organiser's event (stored) the reply
// changed (applied, from applyReply), its time and summary with only that
// attendee and their answer. nil when none.
func replyNotice(stored *ical.Calendar, applied []*ical.Component, from, comment string, now time.Time) *ical.Calendar {
	var comps []*ical.Component
	for _, c := range applied {
		if at := attendeeIn(c, from); at != nil {
			n := replyComp(c, from, partStat(at))
			if comment != "" {
				n.Props.SetText(ical.PropComment, comment)
			}
			comps = append(comps, n)
		}
	}
	if len(comps) == 0 {
		return nil
	}
	return newMessage(MethodReply, stored, comps, now)
}

// ---- refresh ----

func (r *Runner) refresh(ctx context.Context, job *storage.SchedJob) error {
	dir := r.Directory()
	org, ok := dir.MailboxByStorageID(job.OrganiserSID)
	if !ok {
		return nil
	}
	objs, err := r.Store.DAVObjectsByUID(ctx, org.StorageID, job.UID)
	if err != nil {
		return err
	}
	own := Addresses(dir, org)
	var orgCal *ical.Calendar
	for _, o := range objs {
		data, err := r.Store.ReadDAVObject(o)
		if errors.Is(err, storage.ErrNoObject) {
			continue
		}
		if err != nil {
			return err
		}
		cal, err := davobj.DecodeCalendar(data)
		if err != nil {
			continue
		}
		if a, _ := Organizer(cal); a != "" && slices.Contains(own, a) {
			orgCal = cal
			break
		}
	}
	if orgCal == nil {
		return nil
	}
	var targets []*config.Mailbox
	var addrs []string
	for _, a := range Attendees(orgCal) {
		if m := Internal(dir, org, a); m != nil {
			targets, addrs = append(targets, m), append(addrs, a)
		}
	}
	if len(targets) > MaxRefreshAttendees {
		return nil
	}
	for i, m := range targets {
		list, err := r.Store.DAVObjectsByUID(ctx, m.StorageID, job.UID)
		if err != nil {
			return err
		}
		for _, o := range list {
			err := r.rewrite(ctx, m.StorageID, job.UID, o, func(cal *ical.Calendar) (bool, bool, []storage.SchedJob) {
				if !copyOrganizerOK(dir, cal, org, m) {
					return false, false, nil
				}
				return RefreshCopy(cal, orgCal, addrs[i]), true, nil
			})
			if err != nil && !errors.Is(err, storage.ErrOverQuota) && !permanent(err) {
				return err
			}
		}
	}
	return nil
}
