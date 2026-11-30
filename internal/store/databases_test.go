package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A change that names the database's id does not reach another database
// made with the same name after the first was deleted.
func TestUpdateDatabaseByID(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	u, err := s.CreateUser(ctx, "acme", "", RoleAdmin, false)
	if err != nil {
		t.Fatal(err)
	}
	mk := func() Database {
		d, err := s.CreateDatabase(ctx, Database{Name: "db", OwnerID: u.ID, Engine: "postgres", Major: "17", Version: "v17", Password: []byte("sealed")})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	old := mk()
	img := "sha256:old"
	if _, err := s.UpdateDatabase(ctx, "db", DatabaseChange{ID: old.ID, Image: &img}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDatabase(ctx, "db"); err != nil {
		t.Fatal(err)
	}
	cur := mk()
	if cur.ID == old.ID {
		t.Fatal("same id")
	}
	ready := DatabaseReady
	if _, err := s.UpdateDatabase(ctx, "db", DatabaseChange{ID: old.ID, State: &ready, Image: &img}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the old id changed the new database: %v", err)
	}
	got, err := s.Database(ctx, "db")
	if err != nil || got.State == DatabaseReady || got.Image != "" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.UpdateDatabase(ctx, "db", DatabaseChange{ID: cur.ID, State: &ready}); err != nil {
		t.Fatal(err)
	}
}

// The authority of databases is made once and replaced only in place of
// the one the caller read.
func TestDatabaseCA(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	if _, err := s.DatabaseCA(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("none: %v", err)
	}
	if err := s.ReplaceDatabaseCA(ctx, "a", DatabaseCA{Cert: "b"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replace none: %v", err)
	}
	if err := s.PutDatabaseCA(ctx, DatabaseCA{Cert: "a", Key: []byte("ka")}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutDatabaseCA(ctx, DatabaseCA{Cert: "x"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("twice: %v", err)
	}
	when := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	next := DatabaseCA{Cert: "a", Key: []byte("ka"), Next: "b", NextKey: []byte("kb"), ChangedAt: when}
	if err := s.ReplaceDatabaseCA(ctx, "a", next); err != nil {
		t.Fatal(err)
	}
	got, err := s.DatabaseCA(ctx)
	if err != nil || got.Cert != "a" || got.Next != "b" || string(got.NextKey) != "kb" || !got.ChangedAt.Equal(when) {
		t.Fatalf("got %+v %v", got, err)
	}
	if err := s.ReplaceDatabaseCA(ctx, "old", DatabaseCA{Cert: "c"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale: %v", err)
	}
	if got, _ := s.DatabaseCA(ctx); got.Cert != "a" {
		t.Error("a stale replacement was stored")
	}
}
