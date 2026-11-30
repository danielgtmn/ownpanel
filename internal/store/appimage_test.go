package store

import (
	"context"
	"errors"
	"testing"
)

// An app site has either a linked source or a ready-made image (#238),
// and runs of an image name it instead of a commit.
func TestSiteAppImage(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	if _, err := s.CreateAppSite(ctx, "web", nil, "", SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60, Image: "nginx:1.27"}, 0); err != nil {
		t.Fatal(err)
	}
	app, err := s.SiteApp(ctx, "web")
	if err != nil || app.Image != "nginx:1.27" {
		t.Fatalf("%+v %v", app, err)
	}
	// Other settings keep the image.
	if app, err = s.PutSiteApp(ctx, SiteApp{Site: "web", HealthPath: "/health", HealthTimeoutSeconds: 30}); err != nil || app.Image != "nginx:1.27" {
		t.Fatalf("%+v %v", app, err)
	}
	src := SiteSource{Site: "web", Kind: SourceGit, Repository: "https://git.invalid/web.git", Branch: "main", NotifyID: "n-web", NotifySecret: []byte("s")}
	if _, err := s.PutSiteSource(ctx, src, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("linked while it runs an image: %v", err)
	}
	if app, err = s.SetSiteAppImage(ctx, "web", ""); err != nil || app.Image != "" {
		t.Fatalf("%+v %v", app, err)
	}
	if _, err := s.PutSiteSource(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetSiteAppImage(ctx, "web", "nginx"); !errors.Is(err, ErrConflict) {
		t.Fatalf("image while linked: %v", err)
	}
	if _, err := s.CreateSite(ctx, "blog", nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetSiteAppImage(ctx, "blog", "nginx"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("static site: %v", err)
	}

	r, err := s.AddRun(ctx, Run{Site: "web", Trigger: "manual", SourceKind: SourceImage, Repository: "nginx:1.27"}, "replaced", 10)
	if err != nil || r.Repository != "nginx:1.27" || r.CommitSHA != "" {
		t.Fatalf("%+v %v", r, err)
	}
	for _, bad := range []Run{
		{Site: "web", Trigger: "manual", SourceKind: SourceImage},
		{Site: "web", Trigger: "manual", SourceKind: SourceImage, Repository: "nginx", CommitSHA: "0123456789012345678901234567890123456789", Ref: "refs/heads/main"},
		{Site: "web", Trigger: "manual", SourceKind: SourceImage, Repository: "nginx", PullRequest: 1, Preview: "pr-1"},
	} {
		if _, err := s.AddRun(ctx, bad, "replaced", 10); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}

	if err := s.AddAppVersion(ctx, AppVersion{Site: "web", Version: "v1", Image: "sha256:x", Port: 80, State: AppVersionReady,
		From: "nginx:1.27", FromDigest: "sha256:abc"}); err != nil {
		t.Fatal(err)
	}
	vs, err := s.AppVersions(ctx, "web")
	if err != nil || vs["web"]["v1"].From != "nginx:1.27" || vs["web"]["v1"].FromDigest != "sha256:abc" {
		t.Fatalf("%+v %v", vs, err)
	}
}
