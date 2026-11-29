package storage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/danielgtmn/ablage"
)

// Scheduling jobs between mailboxes (wiki/Groupware-Architecture.md, G5b):
// a change of an event that concerns other mailboxes of the organisation
// (an invitation, an answer) writes a job in the same transaction as the
// change itself (PutDAVObject, DeleteDAVObject), so the work is never lost
// and never done for a change that was not stored. The DAV handler's
// worker claims jobs (ClaimSchedJob) and runs them; jobs of one event
// (organiser, UID) run one after the other in the order they were written.

// Kinds of scheduling jobs.
const (
	// SchedDeliver brings an organiser's change (REQUEST or CANCEL) into
	// the attendees' copies.
	SchedDeliver = "deliver"
	// SchedReply applies an attendee's answer to the organiser's copy.
	SchedReply = "reply"
	// SchedRefresh brings the other attendees' answers into the copies.
	SchedRefresh = "refresh"
	// SchedBook books a room or equipment (G5b-2): the organiser's
	// REQUEST to one resource, checked against its booking policy and
	// calendar, answered at once. The request handler runs it inline.
	SchedBook = "book"
)

// States of scheduling jobs.
const (
	JobPending = "pending"
	JobRunning = "running"
	JobDone    = "done"
	JobFailed  = "failed"
)

// Timing of scheduling jobs.
const (
	// SchedLease is how long a claimed job belongs to its worker; after
	// that (a crash, a restart) it is claimed again.
	SchedLease = 30 * time.Second
	// SchedJobRetention: done and failed jobs are deleted after it.
	SchedJobRetention = 24 * time.Hour
	// RefreshDelay is how long a refresh waits, so that several answers
	// make one; RefreshEvery is the least time between two refreshes of an
	// event.
	RefreshDelay = time.Minute
	RefreshEvery = 15 * time.Minute
	// MaxSchedBody bounds the iTIP content of a job.
	MaxSchedBody = 256 << 10
)

// MaxPendingSchedJobs bounds the unfinished jobs (refreshes aside) one
// mailbox's changes may have waiting; more refuse the change.
const MaxPendingSchedJobs = 500

// ErrSchedBody: a job's content is larger than MaxSchedBody.
var ErrSchedBody = errors.New("scheduling content too large")

// ErrTooManySchedJobs: the mailbox has MaxPendingSchedJobs jobs waiting.
var ErrTooManySchedJobs = errors.New("too many scheduling jobs waiting")

// SchedRecipient is one recipient of a job: its address, its storage id
// as resolved when the job was written, and what became of it (Result:
// "pending" until done, then a SCHEDULE-STATUS code or "skipped").
type SchedRecipient struct {
	Address string `json:"address"`
	SID     string `json:"sid"`
	Result  string `json:"result"`
	// Create: the recipient may get a new copy (a new invitation or a
	// reschedule); otherwise only existing copies change.
	Create bool `json:"create,omitempty"`
	// Counted: a new copy for this recipient was counted against the daily
	// number of new copies already (a retry does not count again).
	Counted bool `json:"counted,omitempty"`
	// Announce: the change is announced to the recipient (a new
	// invitation, a reschedule or a cancellation: an item in the
	// scheduling inbox and a notification mail, G5b-1b); otherwise it
	// reaches the copy silently.
	Announce bool `json:"announce,omitempty"`
	// Notified: the notification mail was handed over (a retry does not
	// send it again); for a resource, its approvers were told about this
	// request (G5b-2).
	Notified bool `json:"notified,omitempty"`
}

// ResultPending is the result of a recipient not handled yet.
const ResultPending = "pending"

// SchedJob is one scheduling job.
type SchedJob struct {
	ID   string
	Seq  int64
	Kind string
	// OrganiserSID and UID name the event; jobs of one event run in order.
	OrganiserSID string
	UID          string
	// ActorSID is the signed-in mailbox that made the change; SourceSID the
	// mailbox whose calendar changed (the attendee's for a reply).
	ActorSID   string
	SourceSID  string
	Method     string
	Body       []byte
	Recipients []SchedRecipient
	State      string
	LeaseUntil time.Time
	NotBefore  time.Time
	Attempts   int
	LastError  string
	Created    time.Time
	// Coalesce, for a reply job: when a reply of the same attendee mailbox
	// (SourceSID) to the same event is still waiting, its body is replaced
	// in place by Coalesce(its body) instead of a new job being added.
	Coalesce func(prev []byte) []byte
}

func (r schedJobRec) job() SchedJob {
	j := SchedJob{ID: r.ID, Seq: r.Seq, Kind: r.Kind, OrganiserSID: r.OrganiserSID, UID: r.UID, ActorSID: r.ActorSID, SourceSID: r.SourceSID,
		Method: r.Method, Body: []byte(r.Body), State: r.State, LeaseUntil: r.LeaseUntil.UTC(), NotBefore: r.NotBefore.UTC(),
		Attempts: int(r.Attempts), LastError: r.LastError, Created: r.Created.UTC()}
	if r.Recipients != "" {
		json.Unmarshal([]byte(r.Recipients), &j.Recipients)
	}
	return j
}

func encodeRecipients(list []SchedRecipient) (string, error) {
	if len(list) == 0 {
		return "", nil
	}
	b, err := json.Marshal(list)
	return string(b), err
}

const metaSchedJobSeq = "sched_job_seq"

// SetSchedJobHook sets fn to be called after every commit that added
// scheduling jobs (the worker's wake-up). fn must return quickly and must
// not call the store.
func (s *Store) SetSchedJobHook(fn func()) {
	if fn == nil {
		s.jobHook.Store(nil)
		return
	}
	s.jobHook.Store(&fn)
}

// insertSchedJobs writes jobs in a write transaction. A refresh is
// coalesced: none is added while one of the event is still waiting, and it
// waits RefreshDelay, and RefreshEvery after the last one of the event. A
// reply is coalesced with a waiting reply of the same attendee mailbox to
// the same event (Coalesce), and replaces that pair's finished replies, so
// an attendee changing their answer again and again keeps at most one
// waiting, one running and one finished job. Other jobs are refused with
// ErrTooManySchedJobs beyond MaxPendingSchedJobs unfinished ones of the
// same SourceSID.
func (s *Store) insertSchedJobs(ctx context.Context, tx *repos, ch *changes, jobs []SchedJob) error {
	now := s.now()
	for _, j := range jobs {
		if len(j.Body) > MaxSchedBody {
			return ErrSchedBody
		}
		if err := checkID(j.OrganiserSID); err != nil {
			return err
		}
		if j.Kind == SchedReply {
			same := ablage.And(ablage.Eq("kind", SchedReply), ablage.Eq("organiser_sid", j.OrganiserSID), ablage.Eq("uid", j.UID),
				ablage.Eq("source_sid", j.SourceSID))
			if _, err := tx.schedJobs.DeleteWhere(ctx, ablage.And(same, ablage.In("state", JobDone, JobFailed))); err != nil {
				return err
			}
			prev, err := tx.schedJobs.First(ctx, ablage.Query{Where: ablage.And(same, ablage.Eq("state", JobPending))})
			if err == nil {
				body := j.Body
				if j.Coalesce != nil {
					body = j.Coalesce([]byte(prev.Body))
				}
				if len(body) > MaxSchedBody {
					return ErrSchedBody
				}
				rcpts, err := encodeRecipients(j.Recipients)
				if err != nil {
					return err
				}
				if err := tx.schedJobs.Patch(ctx, prev.ID, ablage.Row{"body": string(body), "actor_sid": j.ActorSID, "recipients": rcpts,
					"attempts": int64(0), "last_error": "", "not_before": sec(time.Time{})}); err != nil {
					return err
				}
				ch.jobs = true
				continue
			} else if !errors.Is(err, ablage.ErrNotFound) {
				return err
			}
		}
		if j.Kind != SchedRefresh {
			n, err := tx.schedJobs.Count(ctx, ablage.And(ablage.Eq("source_sid", j.SourceSID), ablage.In("state", JobPending, JobRunning),
				ablage.Ne("kind", SchedRefresh)))
			if err != nil {
				return err
			}
			if n >= MaxPendingSchedJobs {
				return ErrTooManySchedJobs
			}
		}
		notBefore := j.NotBefore
		if j.Kind == SchedRefresh {
			last, err := tx.schedJobs.First(ctx, ablage.Query{Where: ablage.And(ablage.Eq("organiser_sid", j.OrganiserSID), ablage.Eq("uid", j.UID),
				ablage.Eq("kind", SchedRefresh)), OrderBy: []ablage.Order{ablage.Desc("seq")}})
			switch {
			case err == nil && last.State == JobPending:
				continue
			case err == nil:
				notBefore = maxTime(now.Add(RefreshDelay), last.NotBefore.Add(RefreshEvery))
			case errors.Is(err, ablage.ErrNotFound):
				notBefore = now.Add(RefreshDelay)
			default:
				return err
			}
		}
		seq, err := nextMeta(ctx, tx, metaSchedJobSeq)
		if err != nil {
			return err
		}
		rcpts, err := encodeRecipients(j.Recipients)
		if err != nil {
			return err
		}
		rec := schedJobRec{Seq: seq, Kind: j.Kind, OrganiserSID: j.OrganiserSID, UID: j.UID, ActorSID: j.ActorSID, SourceSID: j.SourceSID,
			Method: j.Method, Body: string(j.Body), Recipients: rcpts, State: JobPending, NotBefore: sec(notBefore), Created: sec(now)}
		if err := tx.schedJobs.Create(ctx, &rec); err != nil {
			return err
		}
		ch.jobs = true
	}
	return nil
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// AddSchedJobs writes jobs on their own.
func (s *Store) AddSchedJobs(ctx context.Context, jobs ...SchedJob) error {
	if len(jobs) == 0 {
		return nil
	}
	return s.write(ctx, func(tx *repos, ch *changes) error {
		return s.insertSchedJobs(ctx, tx, ch, jobs)
	})
}

// ClaimSchedJob claims the next job that may run at now: pending, or
// running with an expired lease; not_before reached; and no earlier
// unfinished job of the same event (refresh jobs, which read the current
// state when they run, never hold others up). The job becomes running
// with a lease of SchedLease. ok is false when there is none. Jobs that
// wait for an earlier one of their event never hide runnable jobs behind
// them: the ready jobs are read page by page until one may run.
func (s *Store) ClaimSchedJob(ctx context.Context, now time.Time) (job SchedJob, ok bool, err error) {
	err = s.write(ctx, func(tx *repos, _ *changes) error {
		// The first unfinished (non-refresh) job of every event.
		heads, err := tx.schedJobs.Aggregate(ctx, ablage.Aggregation{
			Where:   ablage.And(ablage.In("state", JobPending, JobRunning), ablage.Ne("kind", SchedRefresh)),
			GroupBy: []string{"organiser_sid", "uid"}, Values: []ablage.Agg{ablage.Min("seq", "first")}})
		if err != nil {
			return err
		}
		first := map[[2]string]int64{}
		for _, h := range heads {
			first[[2]string{h["organiser_sid"].(string), h["uid"].(string)}] = h["first"].(int64)
		}
		ready := ablage.And(ablage.Lte("not_before", sec(now)), ablage.Or(ablage.Eq("state", JobPending),
			ablage.And(ablage.Eq("state", JobRunning), ablage.Lt("lease_until", sec(now)))))
		after := int64(0)
		for {
			list, err := tx.schedJobs.Find(ctx, ablage.Query{Where: ablage.And(ready, ablage.Gt("seq", after)), OrderBy: []ablage.Order{ablage.Asc("seq")}, Limit: 200})
			if err != nil || len(list) == 0 {
				return err
			}
			for _, r := range list {
				after = r.Seq
				f, has := first[[2]string{r.OrganiserSID, r.UID}]
				if has && f < r.Seq {
					continue
				}
				lease := sec(now.Add(SchedLease))
				if err := tx.schedJobs.Patch(ctx, r.ID, ablage.Row{"state": JobRunning, "lease_until": lease}); err != nil {
					return err
				}
				r.State, r.LeaseUntil = JobRunning, lease
				job, ok = r.job(), true
				return nil
			}
		}
	})
	return job, ok, err
}

// ClaimSchedJobFor claims the first unfinished job of the event
// (organiser, uid) when it is of kind and may run at now (pending, or
// running with an expired lease; not_before reached, except for book
// jobs, whose not_before only keeps the worker away while the request
// that wrote them runs them), as ClaimSchedJob would; ok is false
// otherwise. The request handler uses it to run the book jobs of a change
// it just stored.
func (s *Store) ClaimSchedJobFor(ctx context.Context, organiser, uid, kind string, now time.Time) (job SchedJob, ok bool, err error) {
	err = s.write(ctx, func(tx *repos, _ *changes) error {
		r, err := tx.schedJobs.First(ctx, ablage.Query{Where: ablage.And(ablage.Eq("organiser_sid", organiser), ablage.Eq("uid", uid),
			ablage.In("state", JobPending, JobRunning), ablage.Ne("kind", SchedRefresh)), OrderBy: []ablage.Order{ablage.Asc("seq")}})
		if errors.Is(err, ablage.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		// not_before does not hold the request back: a book job waits only
		// for the worker, so the request that wrote it can run it first.
		if r.Kind != kind || kind != SchedBook && r.NotBefore.After(now) || r.State == JobRunning && !r.LeaseUntil.Before(now) {
			return nil
		}
		lease := sec(now.Add(SchedLease))
		if err := tx.schedJobs.Patch(ctx, r.ID, ablage.Row{"state": JobRunning, "lease_until": lease}); err != nil {
			return err
		}
		r.State, r.LeaseUntil = JobRunning, lease
		job, ok = r.job(), true
		return nil
	})
	return job, ok, err
}

// SaveSchedJob stores a job's progress: its recipients' results, state,
// attempts, last error and not_before. A running job's lease is renewed;
// a job going back to pending gets none. jobs are added in the same
// transaction.
func (s *Store) SaveSchedJob(ctx context.Context, j SchedJob, now time.Time, jobs ...SchedJob) error {
	rcpts, err := encodeRecipients(j.Recipients)
	if err != nil {
		return err
	}
	set := ablage.Row{"recipients": rcpts, "state": j.State, "attempts": int64(j.Attempts), "last_error": j.LastError,
		"not_before": sec(j.NotBefore), "lease_until": time.Time{}}
	if j.State == JobRunning {
		set["lease_until"] = sec(now.Add(SchedLease))
	}
	return s.write(ctx, func(tx *repos, ch *changes) error {
		if err := tx.schedJobs.Patch(ctx, j.ID, set); err != nil {
			return err
		}
		return s.insertSchedJobs(ctx, tx, ch, jobs)
	})
}

// SchedJobs lists the jobs of an event, in order (tests, diagnostics).
func (s *Store) SchedJobs(ctx context.Context, organiser, uid string) ([]SchedJob, error) {
	list, err := s.r.schedJobs.Find(ctx, ablage.Query{Where: ablage.And(ablage.Eq("organiser_sid", organiser), ablage.Eq("uid", uid)),
		OrderBy: []ablage.Order{ablage.Asc("seq")}})
	if err != nil {
		return nil, err
	}
	out := make([]SchedJob, len(list))
	for i, r := range list {
		out[i] = r.job()
	}
	return out, nil
}

// NextSchedJob is the earliest not_before of a pending job, ok false when
// there is none.
func (s *Store) NextSchedJob(ctx context.Context) (t time.Time, ok bool, err error) {
	r, err := s.r.schedJobs.First(ctx, ablage.Query{Where: ablage.Eq("state", JobPending), OrderBy: []ablage.Order{ablage.Asc("not_before")}})
	if errors.Is(err, ablage.ErrNotFound) {
		return t, false, nil
	}
	if err != nil {
		return t, false, err
	}
	return r.NotBefore.UTC(), true, nil
}

// PruneSchedJobs deletes done and failed jobs older than
// SchedJobRetention.
func (s *Store) PruneSchedJobs(ctx context.Context) error {
	cutoff := sec(s.now().Add(-SchedJobRetention))
	return s.write(ctx, func(tx *repos, _ *changes) error {
		_, err := tx.schedJobs.DeleteWhere(ctx, ablage.And(ablage.In("state", JobDone, JobFailed), ablage.Lt("created", cutoff)))
		return err
	})
}
