package storage

import (
	"context"
	"testing"
	"time"
)

func TestSchedClaimFor(t *testing.T) {
	ctx := context.Background()
	s := open(t, t.TempDir(), 0)
	now := time.Now()
	if err := s.AddSchedJobs(ctx, job(SchedBook, "a"), job(SchedDeliver, "a"), job(SchedDeliver, "b"), job(SchedBook, "b")); err != nil {
		t.Fatal(err)
	}
	// a's book job is its first: claimed; b's waits behind a deliver job.
	j, ok, err := s.ClaimSchedJobFor(ctx, idA, "a", SchedBook, now)
	if err != nil || !ok || j.Kind != SchedBook || j.UID != "a" || j.State != JobRunning {
		t.Fatalf("%+v %v %v", j, ok, err)
	}
	if _, ok, _ := s.ClaimSchedJobFor(ctx, idA, "a", SchedBook, now); ok {
		t.Fatal("claimed a running job, or one of another kind")
	}
	if _, ok, _ := s.ClaimSchedJobFor(ctx, idA, "b", SchedBook, now); ok {
		t.Fatal("claimed a job behind an earlier one of its event")
	}
	// Back to pending (the inline time ran out): claimed again.
	j.State = JobPending
	if err := s.SaveSchedJob(ctx, j, now); err != nil {
		t.Fatal(err)
	}
	if again, ok, _ := s.ClaimSchedJobFor(ctx, idA, "a", SchedBook, now); !ok || again.ID != j.ID {
		t.Fatalf("not claimed again: %+v", again)
	}
}

// A book job held back for the request that wrote it: the worker leaves it
// until not_before, the request claims it at once.
func TestSchedBookJobHeldForTheRequest(t *testing.T) {
	ctx := context.Background()
	s := open(t, t.TempDir(), 0)
	now := time.Now()
	j := job(SchedBook, "h")
	j.NotBefore = now.Add(2 * time.Second)
	if err := s.AddSchedJobs(ctx, j); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ClaimSchedJob(ctx, now); ok {
		t.Fatal("the worker took a book job held for its request")
	}
	if got, ok, _ := s.ClaimSchedJobFor(ctx, idA, "h", SchedBook, now); !ok || got.UID != "h" {
		t.Fatalf("the request could not claim its book job: %+v", got)
	}
}
