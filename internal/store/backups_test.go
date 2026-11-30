package store

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestBackupTargetsRunsAndKey(t *testing.T) {
	eachStore(t, func(t *testing.T, s *Store) {
		u, err := s.CreateUser(ctx, "alice", "", RoleAdmin, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddBackupTarget(ctx, BackupTarget{Name: "x"}, ""); !errors.Is(err, ErrInvalid) {
			t.Fatalf("incomplete: %v", err)
		}
		a, err := s.AddBackupTarget(ctx, BackupTarget{Name: "S3", Kind: "s3", Settings: `{"type":"s3"}`, Credentials: []byte("sealed"),
			RepositoryID: "r1", Schedule: "03:00", KeepDaily: 7, AlertDays: 3}, u.ID)
		if err != nil || a.ID == "" || a.CreatedBy != "alice" || string(a.Credentials) != "sealed" || a.KeepDaily != 7 {
			t.Fatalf("%+v %v", a, err)
		}
		if _, err := s.AddBackupTarget(ctx, BackupTarget{Name: "S3", Kind: "s3", RepositoryID: "r2"}, ""); !errors.Is(err, ErrConflict) {
			t.Fatalf("same name: %v", err)
		}
		b, err := s.AddBackupTarget(ctx, BackupTarget{Name: "Box", Kind: "sftp", RepositoryID: "r2"}, "")
		if err != nil {
			t.Fatal(err)
		}
		list, err := s.BackupTargets(ctx)
		if err != nil || len(list) != 2 || list[0].Name != "Box" {
			t.Fatalf("%+v %v", list, err)
		}
		now := time.Unix(1_800_000_000, 0)
		a, err = s.UpdateBackupTarget(ctx, a.ID, func(t *BackupTarget) error {
			t.Schedule, t.KeepLast, t.AlertedAt, t.RepositoryID = "01:00 13:00", 2, &now, "changed"
			return nil
		})
		if err != nil || a.Schedule != "01:00 13:00" || a.KeepLast != 2 || a.AlertedAt == nil || a.RepositoryID != "r1" {
			t.Fatalf("%+v %v", a, err)
		}
		if _, err := s.UpdateBackupTarget(ctx, b.ID, func(t *BackupTarget) error { t.Name = "S3"; return nil }); !errors.Is(err, ErrConflict) {
			t.Fatalf("rename onto another: %v", err)
		}
		if _, err := s.UpdateBackupTarget(ctx, "nope", func(*BackupTarget) error { return nil }); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unknown: %v", err)
		}

		// Runs: once each, the newest kept, unknown targets skipped.
		run := func(i int, target, status string) BackupRun {
			at := now.Add(time.Duration(i) * time.Hour)
			return BackupRun{ID: fmt.Sprintf("%032d", i), TargetID: target, Trigger: "schedule", Status: status, StartedAt: at, FinishedAt: at}
		}
		for i := 1; i <= 5; i++ {
			status := BackupSucceeded
			if i >= 4 {
				status = BackupFailed
			}
			if added, err := s.AddBackupRun(ctx, run(i, a.ID, status), 3); err != nil || !added {
				t.Fatalf("run %d: %v %v", i, added, err)
			}
		}
		if added, err := s.AddBackupRun(ctx, run(5, a.ID, BackupFailed), 3); err != nil || added {
			t.Fatalf("again: %v %v", added, err)
		}
		if added, err := s.AddBackupRun(ctx, run(9, "gone", BackupFailed), 3); err != nil || added {
			t.Fatalf("unknown target: %v %v", added, err)
		}
		if _, err := s.AddBackupRun(ctx, BackupRun{ID: "x", TargetID: a.ID, Status: "maybe"}, 3); !errors.Is(err, ErrInvalid) {
			t.Fatalf("bad status: %v", err)
		}
		runs, err := s.BackupRuns(ctx, a.ID, 10)
		if err != nil || len(runs) != 3 || runs[0].ID != fmt.Sprintf("%032d", 5) {
			t.Fatalf("%+v %v", runs, err)
		}
		last, lastOK, err := s.LastBackupRuns(ctx, []string{a.ID, b.ID})
		if err != nil || last[a.ID].ID != fmt.Sprintf("%032d", 5) || lastOK[a.ID].ID != fmt.Sprintf("%032d", 3) ||
			last[b.ID] != nil || lastOK[b.ID] != nil {
			t.Fatalf("%v %v %v", last, lastOK, err)
		}

		// Removing a target removes its runs.
		if err := s.DeleteBackupTarget(ctx, a.ID); err != nil {
			t.Fatal(err)
		}
		if runs, _ := s.BackupRuns(ctx, a.ID, 10); len(runs) != 0 {
			t.Fatalf("runs left: %d", len(runs))
		}
		if err := s.DeleteBackupTarget(ctx, a.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("twice: %v", err)
		}

		// The recovery key: stored once, shown flag.
		if _, _, err := s.BackupKey(ctx); !errors.Is(err, ErrNotFound) {
			t.Fatalf("no key yet: %v", err)
		}
		if err := s.MarkBackupKeyShown(ctx); !errors.Is(err, ErrNotFound) {
			t.Fatalf("mark without key: %v", err)
		}
		if err := s.PutBackupKey(ctx, []byte("k1")); err != nil {
			t.Fatal(err)
		}
		if err := s.PutBackupKey(ctx, []byte("k2")); !errors.Is(err, ErrConflict) {
			t.Fatalf("second key: %v", err)
		}
		if k, shown, err := s.BackupKey(ctx); err != nil || string(k) != "k1" || shown {
			t.Fatalf("%q %v %v", k, shown, err)
		}
		if err := s.MarkBackupKeyShown(ctx); err != nil {
			t.Fatal(err)
		}
		if _, shown, _ := s.BackupKey(ctx); !shown {
			t.Fatal("not shown")
		}
	})
}

// A target of a version with e-mail may still name the mail part: it is
// dropped when read, the rest stays.
func TestBackupTargetRetiredMailPart(t *testing.T) {
	eachStore(t, func(t *testing.T, s *Store) {
		a, err := s.AddBackupTarget(ctx, BackupTarget{Name: "S3", Kind: "s3", RepositoryID: "r1",
			Parts: []string{"panel", "sites", "mail", "certificates"}}, "")
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.BackupTarget(ctx, a.ID)
		if err != nil || fmt.Sprint(got.Parts) != "[panel sites certificates]" {
			t.Fatalf("%v %v", got.Parts, err)
		}
		row, err := s.r.backupTgts.Get(ctx, a.ID)
		if err != nil || row.Parts == nil || len(*row.Parts) != 4 {
			t.Fatalf("the stored row changed: %v %v", row.Parts, err)
		}
	})
}
