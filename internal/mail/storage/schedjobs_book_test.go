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
