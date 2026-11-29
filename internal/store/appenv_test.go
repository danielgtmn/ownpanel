package store

import (
	"context"
	"errors"
	"testing"
)

func TestAppEnv(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	u, err := s.CreateUser(ctx, "acme", "", RoleAdmin, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAppSite(ctx, "shop", nil, u.ID, SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60}, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.AddAppVersion(ctx, AppVersion{Site: "shop", Version: "v1", Image: "sha256:x", Port: 8080, State: AppVersionReady}); err != nil {
		t.Fatal(err)
	}
	// Nothing set: the zero value.
	if env, err := s.AppEnv(ctx, "shop"); err != nil || env.Site != "shop" || env.Port != 0 || env.Variables != nil {
		t.Fatalf("%+v %v", env, err)
	}
	if n, err := s.NextAppRun(ctx, "shop"); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if n, _ := s.NextAppRun(ctx, "shop"); n != 2 {
		t.Fatalf("%d", n)
	}
	err = s.CommitAppSettings(ctx, "shop", AppSettingsChange{App: &SiteApp{HealthPath: "/h", HealthTimeoutSeconds: 30},
		Port: 4000, Variables: []byte("sealed"), By: u.ID, Live: "v1", Instance: "v1-s2", Upstream: "127.0.0.1:20005"})
	if err != nil {
		t.Fatal(err)
	}
	env, _ := s.AppEnv(ctx, "shop")
	if env.Port != 4000 || string(env.Variables) != "sealed" || env.Instance != "v1-s2" || env.Runs != 2 || env.UpdatedBy != "acme" {
		t.Fatalf("%+v", env)
	}
	if v, _ := s.AppVersion(ctx, "shop", "v1"); v.Upstream != "127.0.0.1:20005" {
		t.Fatalf("%+v", v)
	}
	if set, _ := s.SiteApp(ctx, "shop"); set.HealthPath != "/h" {
		t.Fatalf("%+v", set)
	}
	// A version that is gone undoes the whole change.
	err = s.CommitAppSettings(ctx, "shop", AppSettingsChange{Port: 5000, Live: "v9", Instance: "v9-s3"})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if env, _ := s.AppEnv(ctx, "shop"); env.Port != 4000 || env.Instance != "v1-s2" {
		t.Fatalf("changed halfway: %+v", env)
	}
	if err := s.SetAppInstance(ctx, "shop", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitAppSettings(ctx, "missing", AppSettingsChange{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing site: %v", err)
	}
	// Created with its port in the same transaction; a failed creation
	// leaves no row behind.
	if _, err := s.CreateAppSite(ctx, "cafe", nil, u.ID, SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60}, 3000); err != nil {
		t.Fatal(err)
	}
	if env, _ := s.AppEnv(ctx, "cafe"); env.Port != 3000 || env.UpdatedBy != "acme" {
		t.Fatalf("%+v", env)
	}
	if _, err := s.CreateAppSite(ctx, "cafe2", nil, "no-such-user", SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60}, 3000); err == nil {
		t.Fatal("created for a missing user")
	}
	if env, _ := s.AppEnv(ctx, "cafe2"); env.Port != 0 {
		t.Fatalf("left a row: %+v", env)
	}
	// Deleted with the site.
	if err := s.DeleteSite(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAppSite(ctx, "shop", nil, u.ID, SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60}, 0); err != nil {
		t.Fatal(err)
	}
	if env, _ := s.AppEnv(ctx, "shop"); env.Port != 0 || env.Variables != nil || env.Runs != 0 {
		t.Fatalf("kept after the site was deleted: %+v", env)
	}
}
