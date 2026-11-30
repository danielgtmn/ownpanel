package store

import (
	"context"
	"errors"
	"testing"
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
