package panel

import (
	"compress/gzip"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/appimage/appimagetest"
	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/build/buildtest"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// filesSiteService is a panel that can build and run apps, with the site
// of files "acme" of the admin: one live version of files and a linked
// source.
func filesSiteService(t *testing.T) (*Service, *fakeRunner, *fakeWeb, string) {
	t.Helper()
	oldDrain, oldPoll := appDrain, appPoll
	appDrain, appPoll = 30*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { appDrain, appPoll = oldDrain, oldPoll })
	svc, web, _ := newService(t)
	fake := buildtest.Start(t)
	svc.builds = fake.Client()
	svc.build.poll = 5 * time.Millisecond
	archive, id := appimagetest.Archive(appimagetest.Image{Ports: []int{3000}})
	fake.Result = func(spec build.Spec) buildtest.Result {
		return buildtest.Result{Image: archive, ImageID: id, Recipe: build.RecipeDockerfile, Log: "built\n"}
	}
	runner := newFakeRunner()
	svc.apps = runner
	ctx := context.Background()
	if _, err := svc.SaveSite(ctx, admin, "acme", []string{"acme.example.com"}); err != nil {
		t.Fatal(err)
	}
	p, err := svc.PublishVersion(ctx, admin, "acme", tarGz(t, map[string]string{"index.html": "files"}), true)
	if err != nil {
		t.Fatal(err)
	}
	linkSource(t, svc, "acme")
	return svc, runner, web, p.Release
}

func linkSource(t *testing.T, svc *Service, site string) {
	t.Helper()
	if _, err := svc.store.PutSiteSource(context.Background(), store.SiteSource{Site: site, Kind: store.SourceGit,
		Repository: "https://git.invalid/acme.git", Branch: "main", NotifyID: "n-" + site, NotifySecret: []byte("secret")}, ""); err != nil {
		t.Fatal(err)
	}
}

func servesApp(web *fakeWeb) bool { return strings.Contains(appConfig(web), `"dial"`) }

func versionOf(site Site, id string) (Version, bool) {
	for _, v := range site.Versions {
		if v.ID == id {
			return v, true
		}
	}
	return Version{}, false
}

func TestChangeSiteKindFilesToAppAndBack(t *testing.T) {
	svc, runner, web, files := filesSiteService(t)
	ctx := context.Background()

	out, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Site.Kind != "app" || out.Site.App == nil || out.Site.App.HealthPath != DefaultAppHealthPath ||
		out.Site.App.HealthTimeoutSeconds != DefaultAppHealthTimeout {
		t.Fatalf("%+v", out.Site)
	}
	// The source can't be reached here: the change stands, the answer says
	// why no build started.
	if out.Build != nil || out.BuildError == "" {
		t.Errorf("build %+v %q", out.Build, out.BuildError)
	}
	// The version of files stays live and is served from its files.
	if out.Site.Current != files || servesApp(web) {
		t.Fatalf("live %q, app served: %v", out.Site.Current, servesApp(web))
	}
	if v, _ := versionOf(out.Site, files); v.Kind != "static" || v.App != nil {
		t.Errorf("files version %+v", v)
	}
	// Uploads are refused, versions of files can't be made live.
	if _, err := svc.Publish(ctx, admin, "acme", tarGz(t, map[string]string{"index.html": "x"})); CodeOf(err) != CodeSiteKind {
		t.Errorf("upload to the app: %v", err)
	}
	if _, err := svc.MakeLive(ctx, admin, "acme", files); KindOf(err) != Conflict || CodeOf(err) != CodeSiteKind {
		t.Errorf("files made live on an app: %v", err)
	}

	// A first version that never answers: the files keep serving.
	bad, err := buildApp(t, svc, false)
	if err != nil {
		t.Fatal(err)
	}
	runner.behave[bad] = "crash"
	loaded := web.count()
	if _, err := svc.MakeLive(ctx, admin, "acme", bad); CodeOf(err) != CodeAppUnhealthy {
		t.Fatalf("crashing version: %v", err)
	}
	if svc.deploys.Current("acme") != files || servesApp(web) || web.count() != loaded {
		t.Fatal("the files were taken offline by a version that never answered")
	}

	// A healthy one takes over; the files were served until then.
	v1, err := buildApp(t, svc, true)
	if err != nil {
		t.Fatal(err)
	}
	row, _ := svc.store.AppVersion(ctx, "acme", v1)
	if svc.deploys.Current("acme") != v1 || !strings.Contains(appConfig(web), row.Upstream) {
		t.Fatal("not switched to the app")
	}
	web.mu.Lock()
	for _, cfg := range web.cfgs[loaded:] {
		if strings.Contains(cfg, `"dial"`) && !strings.Contains(cfg, row.Upstream) {
			t.Errorf("a config sends visitors to an app that does not run: %s", cfg)
		}
	}
	web.mu.Unlock()
	if strings.Contains(strings.Join(runner.calls, " "), "forget acme/"+files) {
		t.Error("the version of files was let go as if it were an app")
	}
	// Going back to the files is refused, with the reason.
	if _, err := svc.MakeLive(ctx, admin, "acme", ""); CodeOf(err) != CodeSiteKind {
		t.Errorf("back to files: %v", err)
	}

	// App → files: only with the confirmation.
	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "static"}); KindOf(err) != Invalid {
		t.Fatalf("without confirmation: %v", err)
	}
	if !runner.running("acme", v1) {
		t.Fatal("the app stopped without confirmation")
	}
	out, err = svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "static", DeleteData: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Site.Kind != "static" || out.Site.App != nil || out.Site.Current != files || servesApp(web) {
		t.Fatalf("%+v", out.Site)
	}
	if runner.running("acme", v1) || runner.keeps("acme", v1) {
		t.Error("the app or its image is left")
	}
	if _, err := svc.store.SiteApp(ctx, "acme"); err == nil {
		t.Error("the app's settings are left")
	}
	if v, ok := versionOf(out.Site, v1); !ok || v.Kind != "app" || v.PreviewURL != "" {
		t.Errorf("app version %+v %v", v, ok)
	}
	if _, err := svc.MakeLive(ctx, admin, "acme", v1); CodeOf(err) != CodeSiteKind {
		t.Errorf("app version made live on files: %v", err)
	}
	// Files can be uploaded again.
	if _, err := svc.Publish(ctx, admin, "acme", tarGz(t, map[string]string{"index.html": "again"})); err != nil {
		t.Errorf("upload: %v", err)
	}
	acts, _ := svc.store.Activities(ctx, 50)
	n := 0
	for _, a := range acts {
		if a.Action == "site.kind" && a.Target == "acme" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d activity entries for the kind", n)
	}
}

// An app without a version of files answers like a site without content.
func TestChangeAppWithoutFilesToFiles(t *testing.T) {
	svc, runner, web := appSiteService(t)
	ctx := context.Background()
	v1, err := buildApp(t, svc, true)
	if err != nil {
		t.Fatal(err)
	}
	// The web server refuses: nothing changes, the app keeps serving.
	web.mu.Lock()
	web.fail = errors.New("caddy said no")
	web.mu.Unlock()
	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "static", DeleteData: true}); KindOf(err) != Unavailable {
		t.Fatalf("web server refused: %v", err)
	}
	web.mu.Lock()
	web.fail = nil
	web.mu.Unlock()
	if st, _ := svc.store.Site(ctx, "acme"); st.Kind != store.SiteKindApp || svc.deploys.Current("acme") != v1 || !runner.running("acme", v1) {
		t.Fatal("not put back after the web server refused")
	}
	if _, err := svc.store.SiteApp(ctx, "acme"); err != nil {
		t.Fatal("the app's settings went")
	}

	out, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "static", DeleteData: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Site.Current != "" || !strings.Contains(appConfig(web), "no content yet") || runner.running("acme", v1) {
		t.Fatalf("%+v", out.Site)
	}
}

func TestChangeSiteKindRefused(t *testing.T) {
	svc, _, _, _ := filesSiteService(t)
	ctx := context.Background()
	addUser(t, svc, "bob", store.RoleMember)

	for _, c := range []struct {
		a    Actor
		want Kind
	}{
		{nobody, Unauthenticated},
		{bob, NotFound},
		{Actor{UserID: "1", Name: "root", Admin: true, Via: ViaToken, ReadOnly: true, tokenName: "r"}, Forbidden},
	} {
		if _, err := svc.ChangeSiteKind(ctx, c.a, "acme", SiteKindInput{Kind: "app"}); KindOf(err) != c.want {
			t.Errorf("%+v: %v, want %v", c.a, err, c.want)
		}
	}
	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "php"}); KindOf(err) != Invalid {
		t.Errorf("unknown kind: %v", err)
	}
	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "static"}); KindOf(err) != Conflict {
		t.Errorf("same kind: %v", err)
	}

	// A build of the site runs.
	ticket := svc.build.line.enter("acme")
	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "app"}); KindOf(err) != Conflict || !strings.Contains(err.Error(), "build") {
		t.Errorf("during a build: %v", err)
	}
	svc.build.line.leave("acme", ticket)

	// No source linked.
	if _, err := svc.SaveSite(ctx, admin, "plain", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ChangeSiteKind(ctx, admin, "plain", SiteKindInput{Kind: "app"}); KindOf(err) != Conflict || !strings.Contains(err.Error(), "link") {
		t.Errorf("without a source: %v", err)
	}

	// The server can't run apps.
	runner := svc.apps
	svc.apps = nil
	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "app"}); KindOf(err) != Unavailable {
		t.Errorf("without apps: %v", err)
	}
	svc.apps = runner

	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "app"}); err != nil {
		t.Fatal(err)
	}
	// A version is being made live.
	svc.appSites.mu.Lock()
	svc.appSites.switching["acme"] = "v"
	svc.appSites.mu.Unlock()
	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "static", DeleteData: true}); KindOf(err) != Conflict || !strings.Contains(err.Error(), "made live") {
		t.Errorf("during a switch: %v", err)
	}
	svc.appSites.mu.Lock()
	delete(svc.appSites.switching, "acme")
	svc.appSites.mu.Unlock()
	// The app's data is being restored.
	svc.siteJobs.start("restore data acme")
	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "static", DeleteData: true}); KindOf(err) != Conflict || !strings.Contains(err.Error(), "restored") {
		t.Errorf("during a restore: %v", err)
	}
	svc.siteJobs.done("restore data acme")
	if st, _ := svc.store.Site(ctx, "acme"); st.Kind != store.SiteKindApp {
		t.Fatal("changed although refused")
	}
}

// A build that started as an app and ends after the site became a site
// of files adds nothing.
func TestAppBuildEndsAfterKindChange(t *testing.T) {
	svc, _, _ := appSiteService(t)
	ctx := context.Background()
	if _, err := svc.store.MakeFilesSite(ctx, "acme"); err != nil {
		t.Fatal(err)
	}
	err := svc.appVersionAdded(ctx, "acme", "20260101T000000.000Z-abcdef", "", AppImage{ID: "sha256:x"})
	if err != errServesFiles {
		t.Fatalf("%v", err)
	}
	if len(svc.deploys.Releases("acme")) != 0 {
		t.Fatal("a version of an app was added to a site of files")
	}
	// The same for files of a build that ends after the site became an
	// app.
	if _, err := svc.store.RevertFilesSite(ctx, "acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Publish(ctx, admin, "acme", tarGz(t, map[string]string{"index.html": "x"})); err != errRunsAsApp {
		t.Fatalf("%v", err)
	}
}

// restoreFiles adds a version of files as a restore from a backup does
// (pending, with the id it had in the backup).
func restoreFiles(t *testing.T, svc *Service, site, body string) string {
	t.Helper()
	gz, err := gzip.NewReader(tarGz(t, map[string]string{"index.html": body}))
	if err != nil {
		t.Fatal(err)
	}
	id, err := svc.deploys.AddRestored(context.Background(), site, gz, "20260101T000000.000Z-abcdef")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Back to files after the app never went live: the live files stay, and a
// version uploaded without going live stays that way.
func TestBackToFilesKeepsLiveFiles(t *testing.T) {
	svc, runner, _, a := filesSiteService(t)
	ctx := context.Background()
	p, err := svc.PublishVersion(ctx, admin, "acme", tarGz(t, map[string]string{"index.html": "b"}), false)
	if err != nil {
		t.Fatal(err)
	}
	b := p.Release
	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "app"}); err != nil {
		t.Fatal(err)
	}
	bad, err := buildApp(t, svc, false)
	if err != nil {
		t.Fatal(err)
	}
	runner.behave[bad] = "crash"
	if _, err := svc.MakeLive(ctx, admin, "acme", bad); CodeOf(err) != CodeAppUnhealthy {
		t.Fatalf("crashing version: %v", err)
	}
	out, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "static", DeleteData: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Site.Current != a || !svc.deploys.Pending("acme", b) {
		t.Fatalf("live %q (want %q), %s pending: %v", out.Site.Current, a, b, svc.deploys.Pending("acme", b))
	}
}

// Back to files from a live app: the files that were live before, not a
// newer version restored from a backup; with only that one, it goes live.
func TestBackToFilesPrefersFilesThatWereLive(t *testing.T) {
	svc, _, _, a := filesSiteService(t)
	ctx := context.Background()
	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "app"}); err != nil {
		t.Fatal(err)
	}
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	r := restoreFiles(t, svc, "acme", "restored")
	out, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "static", DeleteData: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Site.Current != a || !svc.deploys.Pending("acme", r) || svc.deploys.RestoredFrom("acme", r) == "" {
		t.Fatalf("live %q (want %q), restored version touched", out.Site.Current, a)
	}

	svc2, _, _ := appSiteService(t)
	if _, err := buildApp(t, svc2, true); err != nil {
		t.Fatal(err)
	}
	only := restoreFiles(t, svc2, "acme", "restored")
	out, err = svc2.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "static", DeleteData: true})
	if err != nil || out.Site.Current != only {
		t.Fatalf("only a restored version: live %q, %v", out.Site.Current, err)
	}
}

// The web server refuses the change: the version of files that was to go
// live gets its state back too.
func TestBackToFilesRefusedKeepsVersionState(t *testing.T) {
	svc, _, web := appSiteService(t)
	ctx := context.Background()
	v1, err := buildApp(t, svc, true)
	if err != nil {
		t.Fatal(err)
	}
	r := restoreFiles(t, svc, "acme", "restored")
	web.mu.Lock()
	web.fail = errors.New("caddy said no")
	web.mu.Unlock()
	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "static", DeleteData: true}); KindOf(err) != Unavailable {
		t.Fatalf("web server refused: %v", err)
	}
	if svc.deploys.Current("acme") != v1 || !svc.deploys.Pending("acme", r) {
		t.Fatalf("live %q, restored version pending: %v", svc.deploys.Current("acme"), svc.deploys.Pending("acme", r))
	}
}

// Versions of files keep their previews on both kinds; versions of an app
// have one only while the site runs as an app.
func TestPreviewsAcrossKinds(t *testing.T) {
	svc, _, web, files := filesSiteService(t)
	ctx := context.Background()
	svc.opts.PanelUpstream = "127.0.0.1:8600"
	svc.settingsMu.Lock()
	svc.settings.previewDomain = "preview.example.net"
	svc.settingsMu.Unlock()
	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "app"}); err != nil {
		t.Fatal(err)
	}
	v1, err := buildApp(t, svc, true)
	if err != nil {
		t.Fatal(err)
	}
	site, _ := svc.Site(ctx, admin, "acme")
	fv, _ := versionOf(site, files)
	av, _ := versionOf(site, v1)
	if fv.PreviewURL == "" || av.PreviewURL == "" {
		t.Fatalf("previews on the app: %+v %+v", fv, av)
	}
	cfg := appConfig(web)
	if !strings.Contains(cfg, svc.previewLabel("acme", files)) || !strings.Contains(cfg, svc.deploys.ReleaseDir("acme", files)) {
		t.Error("the files' preview is not served as files")
	}
	if _, _, ok := svc.findAppPreview(ctx, svc.previewLabel("acme", files)); ok {
		t.Error("the files' preview passes for an app's")
	}

	if _, err := svc.ChangeSiteKind(ctx, admin, "acme", SiteKindInput{Kind: "static", DeleteData: true}); err != nil {
		t.Fatal(err)
	}
	site, _ = svc.Site(ctx, admin, "acme")
	fv, _ = versionOf(site, files)
	av, _ = versionOf(site, v1)
	if fv.PreviewURL == "" || av.PreviewURL != "" {
		t.Fatalf("previews on files: %+v %+v", fv, av)
	}
	if strings.Contains(appConfig(web), svc.previewLabel("acme", v1)) {
		t.Error("the app version's preview is still in the config")
	}
	svc.appSites.mu.Lock()
	svc.appSites.labelsAt = time.Time{}
	svc.appSites.mu.Unlock()
	if _, err := svc.AppPreview(ctx, svc.previewLabel("acme", v1), svc.previewKey("acme", v1), ""); KindOf(err) != NotFound {
		t.Errorf("app preview on files: %v", err)
	}
}
