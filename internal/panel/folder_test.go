package panel

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/build/buildtest"
)

// monorepo is a small pnpm + Turborepo workspace shaped like the real
// target of #146.
func monorepo() map[string]string {
	return map[string]string{
		"package.json": `{"private":true,"scripts":{"build":"turbo run build"},"devDependencies":{"turbo":"^2"},
			"packageManager":"pnpm@11.10.0","engines":{"node":">=22.12.0"}}`,
		"pnpm-workspace.yaml":            "packages:\n  - \"apps/*\"\n  - \"packages/*\"\n",
		"pnpm-lock.yaml":                 "lockfileVersion: '9.0'\n",
		"turbo.json":                     `{"tasks":{"build":{"dependsOn":["^build"],"outputs":["dist/**"]}}}`,
		"apps/web/package.json":          `{"name":"fixture-web","scripts":{"build":"vite build"},"devDependencies":{"vite":"^6"},"dependencies":{"@fixture/greeting":"workspace:*"}}`,
		"apps/web/vite.config.js":        "export default { build: { outDir: 'public' } }",
		"apps/web/src/main.js":           "x",
		"apps/docs/index.html":           "<h1>docs</h1>",
		"packages/greeting/package.json": `{"name":"@fixture/greeting"}`,
	}
}

func TestSiteSourceFolderGitHub(t *testing.T) {
	g, _, inst := linkedWorld(t)
	ctx := context.Background()
	g.gh.SetFiles(g.site, "main", monorepo())
	link := func(folder string) (SiteSourceState, error) {
		return g.svc.SetSiteSource(ctx, rootSess, "rootsite", SiteSourceInput{InstallationID: inst, RepositoryID: g.site, Branch: "main", Folder: folder})
	}
	st, err := link("./apps/web/")
	if err != nil {
		t.Fatal(err)
	}
	if st.Source.Folder != "apps/web" || g.source("rootsite").Folder != "apps/web" {
		t.Fatalf("linked: %+v", st.Source)
	}
	acts, _ := g.svc.store.Activities(ctx, 10)
	if !strings.Contains(asJSON(t, acts), "acme/site, branch main, folder apps/web, publish on push off") {
		t.Fatalf("activity: %s", asJSON(t, acts))
	}

	// A folder that is not there, or is a file, is refused when linking.
	for _, f := range []string{"apps/missing", "apps/web/package.json"} {
		_, err = link(f)
		wantKind(t, err, Invalid)
		if !strings.Contains(err.Error(), "acme/site has no folder") {
			t.Fatalf("%s: %v", f, err)
		}
	}
	// Hostile folders never reach GitHub.
	before := len(g.gh.Requests())
	for _, f := range []string{"../x", "/etc", "apps/../../x", "-rf", "apps/$(id)", "apps web", "a\x00b", ".git/hooks", strings.Repeat("a/", 20) + "a"} {
		_, err = link(f)
		wantKind(t, err, Invalid)
	}
	if after := len(g.gh.Requests()); after != before {
		t.Fatalf("hostile folders were sent to GitHub: %v", g.gh.Requests()[before:])
	}
	if got := g.source("rootsite"); got.Folder != "apps/web" {
		t.Fatalf("a refused change was stored: %+v", got)
	}
	// Back to the root of the repository.
	if st, err = link("."); err != nil || st.Source.Folder != "" {
		t.Fatalf("root: %+v %v", st.Source, err)
	}
}

func TestFolderProposalAndBuild(t *testing.T) {
	b := newBuildWorld(t)
	ctx := context.Background()
	b.gh.SetFiles(b.site, "main", monorepo())
	var mu sync.Mutex
	var outputs []string
	b.setResult(func(spec build.Spec) buildtest.Result {
		mu.Lock()
		outputs = append(outputs, spec.Output)
		mu.Unlock()
		return buildtest.Result{Output: buildtest.SiteArchive(map[string]string{"index.html": "built"})}
	})
	if _, err := b.svc.SetSiteSource(ctx, rootSess, "bobsite", SiteSourceInput{InstallationID: b.inst, RepositoryID: b.site, Branch: "main",
		PublishOnPush: true, Folder: "apps/web"}); err != nil {
		t.Fatal(err)
	}
	p, err := b.svc.DetectBuildSettings(ctx, bobSess, "bobsite")
	if err != nil {
		t.Fatal(err)
	}
	if p.Folder != "apps/web" || p.Workspace != "pnpm" || p.Package != "fixture-web" || !p.Turbo || p.Preset != "vite" ||
		p.Settings.Output != "public" || !strings.HasSuffix(p.Settings.Command, "corepack pnpm exec turbo run build --filter=fixture-web") {
		t.Fatalf("proposal: %+v", p)
	}
	// The proposal for the root of the same repository says to pick a
	// folder.
	if r, err := b.svc.DetectBuildSettings(ctx, rootSess, "rootsite"); err != nil || r.Folder != "" ||
		!strings.Contains(strings.Join(r.Notes, " "), "enter its folder") {
		t.Fatalf("root proposal: %+v %v", r, err)
	}

	// The output folder is relative to the site's folder.
	if _, err := b.svc.SetSiteBuildSettings(ctx, bobSess, "bobsite", SiteBuildSettingsInput{Command: p.Settings.Command, Output: p.Settings.Output, Image: p.Settings.Image}); err != nil {
		t.Fatal(err)
	}
	sha := b.pushCommit(monorepo())
	if r := b.waitRun("bobsite", sha); r.Status != RunSucceeded {
		t.Fatalf("run: %+v", r)
	}
	mu.Lock()
	got := strings.Join(outputs, ",")
	mu.Unlock()
	if !strings.Contains(got, "apps/web/public") {
		t.Fatalf("outputs: %q", got)
	}

	// A folder that went away since linking: the proposal says so.
	b.gh.SetFiles(b.site, "main", map[string]string{"index.html": "x"})
	_, err = b.svc.DetectBuildSettings(ctx, bobSess, "bobsite")
	wantKind(t, err, Conflict)
	if !strings.Contains(err.Error(), `no folder "apps/web"`) {
		t.Fatalf("missing folder: %v", err)
	}

	if bs, err := b.svc.GetSiteBuildSettings(ctx, bobSess, "bobsite"); err != nil || bs.Folder != "apps/web" {
		t.Fatalf("settings show the folder: %+v %v", bs, err)
	}
	// The stored folder is checked again when it is used.
	if out, err := b.svc.outputInFolder(ctx, "bobsite", "dist"); err != nil || out != "apps/web/dist" {
		t.Fatalf("outputInFolder: %q %v", out, err)
	}
	if out, err := b.svc.outputInFolder(ctx, "rootsite", "."); err != nil || out != "." {
		t.Fatalf("outputInFolder at the root: %q %v", out, err)
	}
}

func TestSiteSourceFolderGit(t *testing.T) {
	g := newGitWorld(t)
	ctx := context.Background()
	g.svc.gitTempDir = t.TempDir()
	st, err := g.svc.SetGitSiteSource(ctx, bob, "bobsite", GitSourceInput{Repository: g.addr, Branch: "main", HostKey: g.fingerprint(), Folder: "apps/web"})
	if err != nil {
		t.Fatal(err)
	}
	if st.Source.Folder != "apps/web" {
		t.Fatalf("linked: %+v", st.Source)
	}
	g.authorize(st.Source.DeployKey)
	// Not there yet: shown when settings are proposed.
	_, err = g.svc.DetectBuildSettings(ctx, bob, "bobsite")
	wantKind(t, err, Conflict)
	if !strings.Contains(err.Error(), `no folder "apps/web"`) {
		t.Fatalf("missing: %v", err)
	}
	g.repo.Commit("monorepo", monorepo())
	p, err := g.svc.DetectBuildSettings(ctx, bob, "bobsite")
	if err != nil {
		t.Fatal(err)
	}
	if p.Folder != "apps/web" || p.Package != "fixture-web" || p.Settings.Output != "public" {
		t.Fatalf("proposal: %+v", p)
	}
	// Linking anew keeps the deploy key and notification address and
	// changes the folder.
	st2, err := g.svc.SetGitSiteSource(ctx, bob, "bobsite", GitSourceInput{Repository: g.addr, Branch: "main", HostKey: g.fingerprint(), Folder: "apps/docs"})
	if err != nil || st2.Source.Folder != "apps/docs" || st2.Source.DeployKey != st.Source.DeployKey || st2.NotifySecret != "" {
		t.Fatalf("relinked: %+v %v", st2.Source, err)
	}
	p, err = g.svc.DetectBuildSettings(ctx, bob, "bobsite")
	if err != nil || p.Preset != "html" || p.Settings.Output != "." {
		t.Fatalf("docs: %+v %v", p, err)
	}
	for _, bad := range []string{"../x", "/abs", "a;b"} {
		_, err := g.svc.SetGitSiteSource(ctx, bob, "bobsite", GitSourceInput{Repository: g.addr, Branch: "main", HostKey: g.fingerprint(), Folder: bad})
		wantKind(t, err, Invalid)
	}
	cur, _ := g.svc.store.SiteSource(ctx, "bobsite")
	if cur.Folder != "apps/docs" {
		t.Fatalf("stored: %q", cur.Folder)
	}
}
