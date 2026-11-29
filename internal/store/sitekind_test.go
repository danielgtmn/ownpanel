package store

import (
	"context"
	"errors"
	"testing"
)

func TestChangeSiteKind(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	u, err := s.CreateUser(ctx, "acme", "", RoleAdmin, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSite(ctx, "shop", nil, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MakeFilesSite(ctx, "shop"); !errors.Is(err, ErrConflict) {
		t.Fatalf("files to files: %v", err)
	}
	site, err := s.MakeAppSite(ctx, "shop", SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60})
	if err != nil || site.Kind != SiteKindApp {
		t.Fatalf("%+v %v", site, err)
	}
	first, err := s.SiteApp(ctx, "shop")
	if err != nil || first.ID == "" || first.CreatedAt.IsZero() {
		t.Fatalf("%+v %v", first, err)
	}
	if _, err := s.MakeAppSite(ctx, "shop", SiteApp{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("app to app: %v", err)
	}
	if err := s.AddAppVersion(ctx, AppVersion{Site: "shop", Version: "v1", Image: "sha256:x", Port: 8080, State: AppVersionReady}); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitAppSettings(ctx, "shop", AppSettingsChange{App: &SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60},
		Port: 4000, Variables: []byte("sealed"), By: u.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.DropAppRows(ctx, "shop"); !errors.Is(err, ErrConflict) {
		t.Fatalf("dropped the rows of an app: %v", err)
	}

	// Kind only, then back: the rows stay.
	if site, err := s.MakeFilesSite(ctx, "shop"); err != nil || site.Kind != "" {
		t.Fatalf("%+v %v", site, err)
	}
	if site, err := s.RevertFilesSite(ctx, "shop"); err != nil || site.Kind != SiteKindApp {
		t.Fatalf("%+v %v", site, err)
	}
	if _, err := s.AppVersion(ctx, "shop", "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MakeFilesSite(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if err := s.DropAppRows(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SiteApp(ctx, "shop"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("settings kept: %v", err)
	}
	if _, err := s.AppVersion(ctx, "shop", "v1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("version kept: %v", err)
	}
	if env, err := s.AppEnv(ctx, "shop"); err != nil || env.Port != 0 || env.Variables != nil {
		t.Fatalf("variables kept: %+v %v", env, err)
	}

	// An app again: new settings with a new id (the key of its data).
	if _, err := s.MakeAppSite(ctx, "shop", SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	if again, err := s.SiteApp(ctx, "shop"); err != nil || again.ID == first.ID {
		t.Fatalf("%+v %v", again, err)
	}
	if _, err := s.MakeAppSite(ctx, "nope", SiteApp{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing site: %v", err)
	}
}
