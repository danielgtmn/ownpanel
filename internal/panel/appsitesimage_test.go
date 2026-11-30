package panel

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/appimage/appimagetest"
	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/build/buildtest"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// imageSiteService is a panel with builds, apps and the runner, and a
// member bob; every build reports digest[n] for its n-th ready-made image.
func imageSiteService(t *testing.T) (*Service, *buildtest.Fake, func() []string) {
	t.Helper()
	oldDrain, oldPoll := appDrain, appPoll
	appDrain, appPoll = 30*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { appDrain, appPoll = oldDrain, oldPoll })
	svc, _, _ := newService(t)
	addUser(t, svc, "bob", store.RoleMember)
	fake := buildtest.Start(t)
	svc.builds = fake.Client()
	svc.build.poll = 5 * time.Millisecond
	svc.runner.poll = time.Hour // runs must wake the runner
	archive, id := appimagetest.Archive(appimagetest.Image{Ports: []int{80}})
	var mu sync.Mutex
	var digests []string
	fake.Result = func(spec build.Spec) buildtest.Result {
		mu.Lock()
		defer mu.Unlock()
		d := "sha256:" + strings.Repeat(string(rune('a'+len(digests))), 64)
		digests = append(digests, d)
		return buildtest.Result{Image: archive, ImageID: id, FromDigest: d, Log: "fetched\n"}
	}
	svc.apps = newFakeRunner()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); svc.RunBuilds(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return svc, fake, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), digests...)
	}
}

// waitVersions waits until the site has n versions and the newest is live.
func waitVersions(t *testing.T, svc *Service, a Actor, site string, n int) Site {
	t.Helper()
	var v Site
	waitFor(t, func() bool {
		var err error
		v, err = svc.Site(context.Background(), a, site)
		return err == nil && len(v.Versions) == n && v.Current == v.Versions[0].ID
	})
	return v
}

func TestAppSiteFromImage(t *testing.T) {
	svc, fake, digests := imageSiteService(t)
	ctx := context.Background()
	for _, bad := range []string{"localhost/app", "oci-archive:/tmp/x", "$IMAGE", "10.0.0.1/app:1", "scratch"} {
		if _, err := svc.CreateAppSite(ctx, bob, "web", nil, AppSettings{Image: bad}); KindOf(err) != Invalid {
			t.Errorf("%s: %v", bad, err)
		}
	}
	site, err := svc.CreateAppSite(ctx, bob, "web", []string{"web.example.com"}, AppSettings{Image: " nginx:1.27 "})
	if err != nil || site.App == nil || site.App.Image != "nginx:1.27" {
		t.Fatalf("%+v %v", site.App, err)
	}
	// It is fetched at once and goes live; the version names the digest.
	v := waitVersions(t, svc, bob, "web", 1)
	first := v.Versions[0]
	if first.App == nil || first.App.From != "nginx:1.27" || first.App.FromDigest != digests()[0] || first.App.Recipe != build.RecipeImage {
		t.Fatalf("%+v", first.App)
	}
	specs := fake.Specs()
	if len(specs) != 1 || specs[0].From != "nginx:1.27" || specs[0].Kind != build.KindImage || specs[0].Preset != "" ||
		specs[0].Folder != "" || specs[0].Dockerfile != "" || len(specs[0].Env)+len(specs[0].Secrets) != 0 {
		t.Fatalf("%+v", specs)
	}
	if fake.Source(specs[0].ID) != nil {
		t.Error("a ready-made image was sent a source tree")
	}
	var runs SiteRuns
	waitFor(t, func() bool {
		runs, err = svc.ListSiteRuns(ctx, bob, "web")
		return err == nil && len(runs.Runs) == 1 && store.RunFinished(runs.Runs[0].Status)
	})
	if len(runs.Runs) != 1 || runs.Runs[0].Image != "nginx:1.27" || runs.Runs[0].Repository != "" || runs.Runs[0].Status != RunSucceeded {
		t.Fatalf("%+v %v", runs.Runs, err)
	}

	// "Build now" fetches the tag again: a new version with its digest.
	if r, err := svc.StartSiteBuild(ctx, bob, "web"); err != nil || r.Image != "nginx:1.27" {
		t.Fatalf("%+v %v", r, err)
	}
	v = waitVersions(t, svc, bob, "web", 2)
	if v.Versions[0].App.FromDigest != digests()[1] || v.Versions[1].App.FromDigest != digests()[0] {
		t.Fatalf("%+v / %+v", v.Versions[0].App, v.Versions[1].App)
	}

	// A new image starts a build of it.
	got, err := svc.SetSiteImage(ctx, bob, "web", "ghcr.io/acme/web:2")
	if err != nil || got.App.Image != "ghcr.io/acme/web:2" {
		t.Fatalf("%+v %v", got.App, err)
	}
	v = waitVersions(t, svc, bob, "web", 3)
	if v.Versions[0].App.From != "ghcr.io/acme/web:2" {
		t.Fatalf("%+v", v.Versions[0].App)
	}
	waitFor(t, func() bool {
		runs, _ = svc.ListSiteRuns(ctx, bob, "web")
		return len(runs.Runs) == 3 && store.RunFinished(runs.Runs[0].Status)
	})
	if _, err := svc.SetSiteImage(ctx, bob, "web", "localhost:5000/x"); KindOf(err) != Invalid {
		t.Errorf("bad image: %v", err)
	}

	// Others see nothing; read-only tokens change nothing; static sites
	// have no image.
	eve := Actor{UserID: "3", Name: "eve", Via: ViaSession}
	if _, err := svc.SetSiteImage(ctx, eve, "web", "nginx"); KindOf(err) != NotFound {
		t.Errorf("other user: %v", err)
	}
	if _, err := svc.SetSiteImage(ctx, Actor{UserID: bob.UserID, Name: "bob", Via: ViaToken, ReadOnly: true}, "web", "nginx"); KindOf(err) != Forbidden {
		t.Errorf("read-only: %v", err)
	}
	if _, err := svc.SaveSite(ctx, bob, "blog", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetSiteImage(ctx, bob, "blog", "nginx"); KindOf(err) != NotFound {
		t.Errorf("static site: %v", err)
	}

	// Either a linked source or an image.
	if _, err := svc.store.PutSiteSource(ctx, store.SiteSource{Site: "web", Kind: store.SourceGit,
		Repository: "https://git.invalid/web.git", Branch: "main", NotifyID: "n-web", NotifySecret: []byte("secret")}, ""); !errorsIsConflict(err) {
		t.Errorf("linked while it runs an image: %v", err)
	}
	if got, err := svc.SetSiteImage(ctx, bob, "web", ""); err != nil || got.App.Image != "" {
		t.Fatalf("cleared: %+v %v", got.App, err)
	}
	linkSource(t, svc, "web")
	if _, err := svc.SetSiteImage(ctx, bob, "web", "nginx"); KindOf(err) != Conflict {
		t.Errorf("image while a source is linked: %v", err)
	}
	if n := len(fake.Specs()); n != 3 {
		t.Errorf("%d builds", n)
	}
}

// A run of an image that is no longer the site's is not built.
func TestImageRunOfChangedImage(t *testing.T) {
	svc, fake, _ := imageSiteService(t)
	ctx := context.Background()
	svc.runner.mu.Lock() // hold the runner off: nothing is built yet
	if _, err := svc.CreateAppSite(ctx, bob, "web", nil, AppSettings{Image: "nginx:1"}); err != nil {
		svc.runner.mu.Unlock()
		t.Fatal(err)
	}
	if _, err := svc.store.SetSiteAppImage(ctx, "web", "nginx:2"); err != nil {
		svc.runner.mu.Unlock()
		t.Fatal(err)
	}
	svc.runner.mu.Unlock()
	svc.wakeRunner()
	var runs SiteRuns
	waitFor(t, func() bool {
		runs, _ = svc.ListSiteRuns(ctx, bob, "web")
		return len(runs.Runs) == 1 && store.RunFinished(runs.Runs[0].Status)
	})
	if r := runs.Runs[0]; r.Status != RunFailed || !strings.Contains(r.Detail, "changed") {
		t.Fatalf("%+v", r)
	}
	if len(fake.Specs()) != 0 {
		t.Errorf("built: %+v", fake.Specs())
	}
}

func errorsIsConflict(err error) bool { return KindOf(storeError(err)) == Conflict }
