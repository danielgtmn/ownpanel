package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTemplateInstalls(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	u, err := s.CreateUser(ctx, "bob", "", RoleMember, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TemplateInstall(ctx, "notes"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("none: %v", err)
	}
	in := TemplateInstall{Site: "notes", Template: "notes", OwnerID: u.ID, Databases: []string{"notes-db", "notes-cache"}, Step: "site"}
	got, err := s.StartTemplateInstall(ctx, in)
	if err != nil || got.State != TemplateInstalling || len(got.Databases) != 2 || got.OwnerID != u.ID {
		t.Fatalf("start: %+v %v", got, err)
	}
	if _, err := s.StartTemplateInstall(ctx, in); !errors.Is(err, ErrConflict) {
		t.Errorf("twice: %v", err)
	}
	step, failed, msg := "links", TemplateInstallFailed, "why"
	if got, err = s.UpdateTemplateInstall(ctx, "notes", TemplateInstallChange{Step: &step}); err != nil || got.Step != "links" || got.State != TemplateInstalling {
		t.Fatalf("step: %+v %v", got, err)
	}
	// What it created is recorded; other changes keep it.
	made := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	if got, err = s.UpdateTemplateInstall(ctx, "notes", TemplateInstallChange{SiteCreatedAt: &made, DatabaseIDs: []string{"id1", "id2"}}); err != nil {
		t.Fatal(err)
	}
	if got, err = s.UpdateTemplateInstall(ctx, "notes", TemplateInstallChange{State: &failed, Message: &msg}); err != nil || got.Message != "why" {
		t.Fatalf("failed: %+v %v", got, err)
	}
	if got, err = s.TemplateInstall(ctx, "notes"); err != nil || !got.SiteCreatedAt.Equal(made) || len(got.DatabaseIDs) != 2 || got.DatabaseIDs[1] != "id2" {
		t.Fatalf("what it created: %+v %v", got, err)
	}
	// A failed one is replaced by a new install.
	if got, err = s.StartTemplateInstall(ctx, TemplateInstall{Site: "notes", Template: "notes", OwnerID: u.ID}); err != nil ||
		got.State != TemplateInstalling || got.Message != "" || len(got.Databases) != 0 || !got.SiteCreatedAt.IsZero() || got.DatabaseIDs != nil {
		t.Fatalf("again: %+v %v", got, err)
	}
	all, err := s.TemplateInstalls(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("all: %+v %v", all, err)
	}
	if err := s.DeleteTemplateInstall(ctx, "notes"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTemplateInstall(ctx, "notes"); err != nil {
		t.Errorf("again: %v", err)
	}
	if _, err := s.UpdateTemplateInstall(ctx, "notes", TemplateInstallChange{Step: &step}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update gone: %v", err)
	}
	// The user's installs go with the user.
	if _, err := s.StartTemplateInstall(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(ctx, u.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TemplateInstall(ctx, "notes"); !errors.Is(err, ErrNotFound) {
		t.Errorf("after the user: %v", err)
	}
}
