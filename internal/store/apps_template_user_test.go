package store

import (
	"context"
	"testing"
)

// A template's user and memory belong to its image: setting the same image
// again keeps them, another image (or none, for a build of the site's
// source) clears them (#243).
func TestSetSiteAppImageClearsTemplateUser(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	if _, err := s.CreateAppSite(ctx, "memos", nil, "", SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60, Image: "memos:1", User: "10001:10001", MemoryBytes: 256 << 20}, 0); err != nil {
		t.Fatal(err)
	}
	app, err := s.SetSiteAppImage(ctx, "memos", "memos:1")
	if err != nil || app.User != "10001:10001" || app.MemoryBytes != 256<<20 {
		t.Fatalf("same image: %+v %v", app, err)
	}
	app, err = s.SetSiteAppImage(ctx, "memos", "nginx:1.27")
	if err != nil || app.User != "" || app.MemoryBytes != 0 {
		t.Fatalf("another image: %+v %v", app, err)
	}
}
