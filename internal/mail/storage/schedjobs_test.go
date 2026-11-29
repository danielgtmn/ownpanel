package storage

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
)

func job(kind, uid string) SchedJob {
	return SchedJob{Kind: kind, OrganiserSID: idA, UID: uid, ActorSID: idA, SourceSID: idA, Method: "REQUEST", Body: []byte("x"),
		Recipients: []SchedRecipient{{Address: "b@example.org", SID: idB, Result: ResultPending, Create: true}}}
}

func TestSchedJobsWrittenWithTheChange(t *testing.T) {
	ctx := context.Background()
	s := open(t, t.TempDir(), 0)
	var woken atomic.Int32
	s.SetSchedJobHook(func() { woken.Add(1) })
	c := defaultCalendar(t, s, idA)
	data := davEvent("e1")
	info, _, _ := davobj.ParseCalendar(data, nil)
	// A change that fails writes no job.
	if _, _, err := s.PutDAVObject(ctx, c, "e1.ics", data, info, PutCondition{IfMatch: []string{"nope"}}, job(SchedDeliver, "e1")); !errors.Is(err, ErrPrecondition) {
		t.Fatal(err)
	}
	if list, _ := s.SchedJobs(ctx, idA, "e1"); len(list) != 0 || woken.Load() != 0 {
		t.Fatalf("job of a refused change: %+v", list)
	}
	if _, _, err := s.PutDAVObject(ctx, c, "e1.ics", data, info, PutCondition{}, job(SchedDeliver, "e1")); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDAVObject(ctx, c, "e1.ics", PutCondition{}, job(SchedDeliver, "e1")); err != nil {
		t.Fatal(err)
	}
	list, err := s.SchedJobs(ctx, idA, "e1")
	if err != nil || len(list) != 2 || woken.Load() != 2 {
		t.Fatalf("%d jobs, woken %d, %v", len(list), woken.Load(), err)
	}
	if list[0].Seq >= list[1].Seq || list[0].State != JobPending || list[0].Recipients[0].SID != idB || !list[0].Recipients[0].Create {
		t.Fatalf("jobs %+v", list)
	}
	big := job(SchedDeliver, "e2")
	big.Body = make([]byte, MaxSchedBody+1)
	if err := s.AddSchedJobs(ctx, big); !errors.Is(err, ErrSchedBody) {
		t.Fatalf("large body: %v", err)
	}
}

func TestSchedJobClaim(t *testing.T) {
	ctx := context.Background()
	s := open(t, t.TempDir(), 0)
	now := time.Now()
	if err := s.AddSchedJobs(ctx, job(SchedDeliver, "a"), job(SchedReply, "a"), job(SchedDeliver, "b")); err != nil {
		t.Fatal(err)
	}
	// First of a, then b (a's second waits for its first).
	j1, ok, err := s.ClaimSchedJob(ctx, now)
	if err != nil || !ok || j1.UID != "a" || j1.Kind != SchedDeliver || j1.State != JobRunning {
		t.Fatalf("%+v %v %v", j1, ok, err)
	}
	j2, ok, _ := s.ClaimSchedJob(ctx, now)
	if !ok || j2.UID != "b" {
		t.Fatalf("second claim %+v", j2)
	}
	if _, ok, _ := s.ClaimSchedJob(ctx, now); ok {
		t.Fatal("claimed a job whose event has an unfinished earlier one")
	}
	// The first worker died: its lease runs out, the job is claimed again.
	later := now.Add(SchedLease + 2*time.Second)
	again, ok, _ := s.ClaimSchedJob(ctx, later)
	if !ok || again.ID != j1.ID {
		t.Fatalf("not resumed: %+v", again)
	}
	again.State = JobDone
	again.Recipients[0].Result = "1.2"
	if err := s.SaveSchedJob(ctx, again, later); err != nil {
		t.Fatal(err)
	}
	// a's reply may run now; b's lease ran out as well: in order.
	n2, _, _ := s.ClaimSchedJob(ctx, later)
	n1, ok, _ := s.ClaimSchedJob(ctx, later)
	if n1.UID != "b" || !ok || n2.Kind != SchedReply {
		t.Fatalf("order: %+v, %+v", n2, n1)
	}
	// Backoff: a job sent back waits for not_before.
	n2.State, n2.NotBefore, n2.Attempts = JobPending, later.Add(time.Minute), 1
	if err := s.SaveSchedJob(ctx, n2, later); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ClaimSchedJob(ctx, later.Add(30*time.Second)); ok {
		t.Fatal("claimed before not_before")
	}
	n3, ok, _ := s.ClaimSchedJob(ctx, later.Add(61*time.Second))
	if !ok || n3.ID != n2.ID || n3.Attempts != 1 {
		t.Fatalf("after backoff %+v", n3)
	}
}

func TestSchedRefreshCoalesced(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	s, err := Open(t.TempDir(), Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.AddSchedJobs(ctx, job(SchedRefresh, "r"), job(SchedRefresh, "r")); err != nil {
		t.Fatal(err)
	}
	list, _ := s.SchedJobs(ctx, idA, "r")
	if len(list) != 1 || list[0].NotBefore.Before(now.Add(RefreshDelay-time.Second)) {
		t.Fatalf("refresh jobs %+v", list)
	}
	// A refresh waiting does not hold up a later delivery of the event.
	if err := s.AddSchedJobs(ctx, job(SchedDeliver, "r")); err != nil {
		t.Fatal(err)
	}
	d, ok, _ := s.ClaimSchedJob(ctx, now)
	if !ok || d.Kind != SchedDeliver {
		t.Fatalf("delivery held up: %+v", d)
	}
	d.State = JobDone
	s.SaveSchedJob(ctx, d, now)
	r, ok, _ := s.ClaimSchedJob(ctx, now.Add(RefreshDelay))
	if !ok || r.Kind != SchedRefresh {
		t.Fatalf("refresh not claimed: %+v", r)
	}
	r.State = JobDone
	s.SaveSchedJob(ctx, r, now)
	// The next one waits until RefreshEvery after the last.
	now = now.Add(2 * time.Minute)
	if err := s.AddSchedJobs(ctx, job(SchedRefresh, "r")); err != nil {
		t.Fatal(err)
	}
	list, _ = s.SchedJobs(ctx, idA, "r")
	last := list[len(list)-1]
	if last.Kind != SchedRefresh || last.NotBefore.Before(r.NotBefore.Add(RefreshEvery-time.Second)) {
		t.Fatalf("refresh too early: %v, last %v", last.NotBefore, r.NotBefore)
	}
	// Done jobs go after a day.
	now = now.Add(SchedJobRetention + time.Hour)
	if err := s.PruneSchedJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.SchedJobs(ctx, idA, "r"); len(list) != 1 {
		t.Fatalf("after pruning %d", len(list))
	}
}
