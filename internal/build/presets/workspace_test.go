package presets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// detectIn writes files (name → content; "->target" makes a link) into a
// temporary folder and detects the site in folder, opened as the panel
// does: os.Root for the whole tree, OpenRoot for the folder.
func detectIn(t *testing.T, files map[string]string, folder string) Result {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if target, ok := strings.CutPrefix(body, "->"); ok {
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	site := root
	if folder != "" {
		if site, err = root.OpenRoot(folder); err != nil {
			t.Fatal(err)
		}
		defer site.Close()
	}
	res, err := DetectIn(root.FS(), site.FS(), folder, testImages)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// myWebsites is shaped like the real target of #146: pnpm 11 with
// Turborepo, Astro apps in apps/*, shared packages in packages/*.
func myWebsites() map[string]string {
	return map[string]string{
		"package.json": `{"name":"my_websites","private":true,"scripts":{"build":"turbo run build"},
			"devDependencies":{"prettier":"^3","turbo":"^2.11.5","typescript":"7.0.2"},
			"packageManager":"pnpm@11.10.0","engines":{"node":">=22.12.0"}}`,
		"pnpm-workspace.yaml": "packages:\n  - \"apps/*\"\n  - \"packages/*\"\n\nallowBuilds:\n  esbuild: true\n  sharp: true\n",
		"pnpm-lock.yaml":      "lockfileVersion: '9.0'\n",
		"turbo.json":          `{"tasks":{"build":{"dependsOn":["^build"],"outputs":["dist/**"]}}}`,
		".npmrc":              "auto-install-peers=true\n",
		"apps/web/package.json": `{"name":"gietmanic","private":true,"type":"module","engines":{"node":">=22.12.0"},
			"scripts":{"dev":"astro dev","build":"astro build"},
			"dependencies":{"@astrojs/node":"^11","@repo/forms":"workspace:*","astro":"^7.1.3"}}`,
		"apps/web/astro.config.mjs": "import node from \"@astrojs/node\";\nexport default defineConfig({\n  output: \"server\",\n  adapter: node({ mode: \"standalone\" }),\n});\n",
		"apps/portfolio/package.json": `{"name":"danielgtmn-portfolio","private":true,"scripts":{"build":"astro build"},
			"dependencies":{"astro":"^7"}}`,
		"apps/portfolio/astro.config.mjs": "export default defineConfig({ outDir: 'build' })\n",
		"apps/richtform/package.json":     `{"name":"richtform","private":true,"scripts":{"start":"node server.mjs"}}`,
		"packages/forms/package.json":     `{"name":"@repo/forms","private":true}`,
	}
}

func TestDetectInPnpmTurboMonorepo(t *testing.T) {
	files := myWebsites()
	res := detectIn(t, files, "apps/web")
	want := "export COREPACK_ENABLE_DOWNLOAD_PROMPT=0\ncorepack pnpm install --frozen-lockfile\ncorepack pnpm exec turbo run build --filter=gietmanic"
	if res.Preset != Astro || res.Settings.Command != want || res.Settings.Output != "dist" || res.Settings.Image != "node-24" ||
		res.PackageManager != PNPM || res.Workspace != WorkspacePNPM || res.Package != "gietmanic" || !res.Turbo || res.Folder != "apps/web" ||
		!res.Buildable {
		t.Fatalf("apps/web: %+v", res)
	}
	if !notesContain(res, "Turborepo builds the site") || !notesContain(res, "render pages on a server") {
		t.Fatalf("notes: %q", res.Notes)
	}

	// The output folder is the app's own, relative to its folder.
	res = detectIn(t, files, "apps/portfolio")
	if res.Settings.Output != "build" || !strings.HasSuffix(res.Settings.Command, "--filter=danielgtmn-portfolio") {
		t.Fatalf("apps/portfolio: %+v", res)
	}

	// Without Turborepo: pnpm builds the package and what it depends on.
	delete(files, "turbo.json")
	res = detectIn(t, files, "apps/web")
	if !strings.HasSuffix(res.Settings.Command, "\ncorepack pnpm --filter gietmanic... run build") || res.Turbo {
		t.Fatalf("pnpm without turbo: %q", res.Settings.Command)
	}

	// turbo.json without Turborepo among the root's packages.
	files["turbo.json"] = "{}"
	files["package.json"] = `{"private":true,"packageManager":"pnpm@11.10.0"}`
	res = detectIn(t, files, "apps/web")
	if res.Turbo || !notesContain(res, "Turborepo is not among") {
		t.Fatalf("turbo.json only: %+v", res)
	}

	// The root of a workspace without a folder: a hint to enter one.
	res = detectIn(t, myWebsites(), "")
	if res.Folder != "" || res.Workspace != "" || !notesContain(res, "enter its folder") {
		t.Fatalf("root: %+v", res)
	}
}

func TestDetectInNodeVersionFromRoot(t *testing.T) {
	files := myWebsites()
	files["apps/web/package.json"] = `{"name":"gietmanic","scripts":{"build":"astro build"},"dependencies":{"astro":"^7"}}`
	files["package.json"] = `{"private":true,"devDependencies":{"turbo":"^2"},"packageManager":"pnpm@11.10.0"}`
	files[".nvmrc"] = "22\n"
	if res := detectIn(t, files, "apps/web"); res.Settings.Image != "node-22" {
		t.Fatalf("root .nvmrc: %+v", res)
	}
	// The folder's own wish comes first.
	files["apps/web/.node-version"] = "24.1.0"
	if res := detectIn(t, files, "apps/web"); res.Settings.Image != "node-24" {
		t.Fatalf("folder .node-version: %+v", res)
	}
}

func TestDetectInNpmAndYarnWorkspaces(t *testing.T) {
	vite := `{"name":"@acme/site","scripts":{"build":"vite build"},"devDependencies":{"vite":"^6"}}`
	cases := []struct {
		name    string
		files   map[string]string
		command string
		kind    string
		pm      string
	}{
		{
			name: "npm",
			files: map[string]string{
				"package.json": `{"private":true,"workspaces":["packages/*","sites/**"]}`, "package-lock.json": "{}",
				"sites/marketing/site/package.json": vite,
			},
			command: "npm ci\nnpm run build --workspace=@acme/site", kind: WorkspaceNPM, pm: NPM,
		},
		{
			name: "npm with turbo",
			files: map[string]string{
				"package.json": `{"private":true,"workspaces":["sites/**"],"devDependencies":{"turbo":"^2"}}`, "package-lock.json": "{}",
				"turbo.json": "{}", "sites/marketing/site/package.json": vite,
			},
			command: "npm ci\nnpx --no-install turbo run build --filter=@acme/site", kind: WorkspaceNPM, pm: NPM,
		},
		{
			name: "yarn 1 with packages object",
			files: map[string]string{
				"package.json": `{"private":true,"workspaces":{"packages":["sites/marketing/*"]}}`, "yarn.lock": "",
				"sites/marketing/site/package.json": vite,
			},
			command: "yarn install --frozen-lockfile\nyarn workspace @acme/site run build", kind: WorkspaceYarn, pm: Yarn,
		},
		{
			name: "yarn berry",
			files: map[string]string{
				"package.json": `{"private":true,"packageManager":"yarn@4.5.0","workspaces":["sites/marketing/site"]}`, "yarn.lock": "",
				".yarnrc.yml": "nodeLinker: node-modules\n", "sites/marketing/site/package.json": vite,
			},
			command: "export COREPACK_ENABLE_DOWNLOAD_PROMPT=0\ncorepack yarn install --immutable\ncorepack yarn workspace @acme/site run build",
			kind:    WorkspaceYarn, pm: Yarn,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := detectIn(t, c.files, "sites/marketing/site")
			if res.Preset != Vite || res.Settings.Command != c.command || res.Settings.Output != "dist" || res.Workspace != c.kind ||
				res.PackageManager != c.pm || res.Package != "@acme/site" {
				t.Fatalf("%+v", res)
			}
		})
	}
}

func TestDetectInFolderOfItsOwn(t *testing.T) {
	// No workspace at the root: the folder is a project of its own.
	files := map[string]string{
		"README.md":              "docs live in docs/",
		"go.mod":                 "module x",
		"docs/package.json":      `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"^6"}}`,
		"docs/package-lock.json": "{}",
	}
	res := detectIn(t, files, "docs")
	if res.Settings.Command != "cd docs\nnpm ci\nnpm run build" || res.Settings.Output != "dist" || res.Workspace != "" {
		t.Fatalf("own project: %+v", res)
	}

	// A workspace the folder is not part of (or excluded from).
	files["package.json"] = `{"private":true,"workspaces":["packages/*","!docs"]}`
	files["package-lock.json"] = "{}"
	res = detectIn(t, files, "docs")
	if res.Settings.Command != "cd docs\nnpm ci\nnpm run build" || res.Workspace != "" || !notesContain(res, "not one of its packages") {
		t.Fatalf("outside the workspace: %+v", res)
	}

	// Plain pages in a folder: published as they are.
	res = detectIn(t, map[string]string{"site/index.html": "<h1>hi</h1>", "README.md": "x"}, "site")
	if res.Preset != HTML || res.Settings.Command != "" || res.Settings.Output != "." {
		t.Fatalf("html: %+v", res)
	}

	// Hugo in a folder changes into it.
	res = detectIn(t, map[string]string{"blog/hugo.toml": "baseURL = 'https://x'\n"}, "blog")
	if res.Preset != Hugo || res.Settings.Command != "cd blog\nhugo --minify" {
		t.Fatalf("hugo: %+v", res)
	}
}

func TestDetectInUntrusted(t *testing.T) {
	files := myWebsites()
	// A package name that cannot stand in a command: chosen by folder.
	files["apps/web/package.json"] = `{"name":"x; rm -rf /","scripts":{"build":"astro build"},"dependencies":{"astro":"^7"}}`
	res := detectIn(t, files, "apps/web")
	if !strings.HasSuffix(res.Settings.Command, "turbo run build --filter=./apps/web") || res.Package != "" ||
		!notesContain(res, "cannot be used in a command") {
		t.Fatalf("bad name: %+v", res)
	}
	delete(files, "turbo.json")
	res = detectIn(t, files, "apps/web")
	if !strings.HasSuffix(res.Settings.Command, "corepack pnpm --filter ./apps/web run build") {
		t.Fatalf("bad name without turbo: %q", res.Settings.Command)
	}

	// Links are not followed, at the root or in the folder.
	files = myWebsites()
	files["apps/web/package.json"] = "->../portfolio/package.json"
	res = detectIn(t, files, "apps/web")
	if res.Package != "" || res.Preset != Astro || strings.Contains(res.Settings.Command, "portfolio") {
		t.Fatalf("linked package.json: %+v", res)
	}
	files = myWebsites()
	files["pnpm-workspace.yaml"] = "->/etc/passwd"
	res = detectIn(t, files, "apps/web")
	if res.Workspace != "" {
		t.Fatalf("linked pnpm-workspace.yaml: %+v", res)
	}

	// A huge or broken workspace file does not count.
	files = myWebsites()
	files["pnpm-workspace.yaml"] = "packages:\n" + strings.Repeat("  - \"x/*\"\n", 10000)
	res = detectIn(t, files, "apps/web")
	if res.Workspace != "" || !notesContain(res, "too large") {
		t.Fatalf("huge pnpm-workspace.yaml: %+v", res)
	}
	files["pnpm-workspace.yaml"] = "packages: [\"apps/*\", 'packages/*']\n"
	if res = detectIn(t, files, "apps/web"); res.Workspace != WorkspacePNPM {
		t.Fatalf("flow list: %+v", res)
	}
	files["package.json"] = `{"workspaces": 42}`
	delete(files, "pnpm-workspace.yaml")
	if res = detectIn(t, files, "apps/web"); res.Workspace != "" {
		t.Fatalf("workspaces not a list: %+v", res)
	}
}

func TestDetectInRefusesBadFolders(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, f := range []string{"../x", "/etc", "apps//web", "apps/web/", "-x", "a b", "apps/$(id)"} {
		if _, err := DetectIn(root.FS(), root.FS(), f, testImages); err == nil {
			t.Errorf("DetectIn(%q): no error", f)
		}
	}
}

func TestPnpmPackages(t *testing.T) {
	src := "# comment\npackages:\n  - \"apps/*\"\n  - 'packages/*'\n  - docs # the docs\n\n  # more\n  - '!**/test/**'\ncatalog:\n  react: ^19\n  - nope\n"
	got := pnpmPackages(src)
	want := []string{"apps/*", "packages/*", "docs", "!**/test/**"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %q", got)
	}
}

func TestInWorkspace(t *testing.T) {
	cases := []struct {
		patterns []string
		folder   string
		want     bool
	}{
		{[]string{"apps/*"}, "apps/web", true},
		{[]string{"apps/*"}, "apps/web/sub", false},
		{[]string{"apps/**"}, "apps/web/sub", true},
		{[]string{"**"}, "anything/at/all", true},
		{[]string{"./apps/*/"}, "apps/web", true},
		{[]string{"apps/*", "!apps/web"}, "apps/web", false},
		{[]string{"!apps/web", "apps/*"}, "apps/web", true},
		{[]string{"apps/[a-"}, "apps/web", false},
		{[]string{"/apps/*"}, "apps/web", false},
		{[]string{"packages/**/site"}, "packages/a/b/site", true},
		{[]string{"packages/**/site"}, "packages/site", true},
		{nil, "apps/web", false},
	}
	for _, c := range cases {
		if got := inWorkspace(c.patterns, c.folder); got != c.want {
			t.Errorf("inWorkspace(%q, %q) = %v", c.patterns, c.folder, got)
		}
	}
}
