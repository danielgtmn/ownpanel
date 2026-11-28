package presets

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/danielgtmn/ownpanel/internal/build"
)

func TestDetectApp(t *testing.T) {
	astro := `{"scripts":{"build":"astro build"},"dependencies":{"astro":"^5","@astrojs/node":"^9"}}`
	for name, c := range map[string]struct {
		files              map[string]string
		want               string
		preset, pm, start  string
		copy, prune, inErr string
	}{
		"astro npm": {
			files:  map[string]string{"package.json": astro, "package-lock.json": "{}", "astro.config.mjs": "export default { output: 'server', adapter: node({ mode: 'standalone' }) }\n"},
			preset: build.PresetAstro, pm: NPM, start: "./dist/server/entry.mjs", copy: "package.json,node_modules,dist", prune: "npm prune --omit=dev --ignore-scripts",
		},
		"astro pnpm outDir": {
			files:  map[string]string{"package.json": astro, "pnpm-lock.yaml": "", "astro.config.mjs": "export default { outDir: 'build', adapter: node({ mode: 'standalone' }) }\n"},
			preset: build.PresetAstro, pm: PNPM, start: "./build/server/entry.mjs", copy: "package.json,node_modules,build", prune: "corepack pnpm prune --prod --ignore-scripts",
		},
		"astro middleware": {
			files: map[string]string{"package.json": astro, "astro.config.mjs": "export default { adapter: node({ mode: 'middleware' }) }\n"},
			inErr: "middleware",
		},
		"astro without adapter": {
			files: map[string]string{"package.json": `{"scripts":{"build":"astro build"},"dependencies":{"astro":"^5"}}`},
			inErr: "Node adapter",
		},
		"next standalone": {
			files:  map[string]string{"package.json": `{"scripts":{"build":"next build"},"dependencies":{"next":"15"}}`, "yarn.lock": "", "next.config.mjs": "export default { output: 'standalone' }\n", "public/x.txt": ""},
			preset: build.PresetNextJS, pm: Yarn, start: "server.js",
		},
		"next start": {
			files:  map[string]string{"package.json": `{"scripts":{"build":"next build"},"dependencies":{"next":"15"}}`, "next.config.js": "module.exports = {}\n"},
			preset: build.PresetNextJS, pm: NPM, start: "next", copy: "package.json,node_modules,.next,next.config.js",
		},
		"next export": {
			files: map[string]string{"package.json": `{"scripts":{"build":"next build"},"dependencies":{"next":"15"}}`, "next.config.js": "module.exports = { output: 'export' }\n"},
			inErr: "static site",
		},
		"insist on astro": {
			files: map[string]string{"package.json": `{"scripts":{"build":"next build"},"dependencies":{"next":"15"}}`},
			want:  build.PresetAstro, inErr: "Node adapter",
		},
		"nothing": {files: map[string]string{"index.html": ""}, inErr: "package.json"},
		"vite":    {files: map[string]string{"package.json": `{"scripts":{"build":"vite build"},"dependencies":{"vite":"6"}}`}, inErr: "not recognised"},
		"no build script": {
			files: map[string]string{"package.json": `{"dependencies":{"astro":"^5","@astrojs/node":"^9"}}`},
			inErr: "build script",
		},
	} {
		fsys := fstest.MapFS{}
		for n, content := range c.files {
			fsys[n] = file(content)
		}
		app, err := DetectApp(fsys, testImages, c.want)
		if c.inErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.inErr) {
				t.Errorf("%s: %v, want an error with %q", name, err, c.inErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if app.Preset != c.preset || app.PackageManager != c.pm || !strings.Contains(strings.Join(app.Start, " "), c.start) {
			t.Errorf("%s: %+v", name, app)
		}
		if c.copy != "" && strings.Join(app.Copy, ",") != c.copy {
			t.Errorf("%s: copy %v", name, app.Copy)
		}
		if c.prune != "" && app.Prune != c.prune {
			t.Errorf("%s: prune %q", name, app.Prune)
		}
	}
}

func TestAppDockerfile(t *testing.T) {
	base := "docker.io/library/node@sha256:" + strings.Repeat("a", 64)
	app := App{
		Name: "Astro", Image: "node-24", PackageManager: NPM,
		Install: "npm ci", Build: "npm run build", Prune: "npm prune --omit=dev",
		Copy: []string{"package.json", "node_modules", "dist"}, Env: [][2]string{{"PORT", "8080"}},
		Start: []string{"node", "./dist/server/entry.mjs"},
	}
	df, err := AppDockerfile(app, base, nil, []string{"TOKEN"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"FROM " + base + " AS build\n",
		"RUN --mount=type=secret,id=TOKEN TOKEN=\"$(cat /run/secrets/TOKEN)\" && export TOKEN && npm ci\n",
		"\nFROM " + base + "\n",
		"COPY --from=build /app/dist ./dist\n",
		"USER node\n",
		"EXPOSE 8080\n",
		`CMD ["node", "./dist/server/entry.mjs"]`,
	} {
		if !strings.Contains(df, want) {
			t.Errorf("missing %q in\n%s", want, df)
		}
	}
	if err := build.CheckDockerfile([]byte(df)); err != nil {
		t.Errorf("the preset's own Dockerfile is refused: %v", err)
	}
	// Only the second stage is the image: nothing of the first stage's
	// tree, no secret.
	final := df[strings.LastIndex(df, "\nFROM "):]
	if strings.Contains(final, "COPY . .") || strings.Contains(final, "secret") {
		t.Errorf("the final stage takes more than the output:\n%s", final)
	}
	for _, bad := range []App{
		{Image: "node-24", Copy: []string{"../etc"}},
		{Image: "node-24", Copy: []string{"a b"}},
		{Image: "node-24", CopyTo: [][2]string{{"x", "/abs"}}},
	} {
		if _, err := AppDockerfile(bad, base, nil, nil); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if _, err := AppDockerfile(app, "docker.io/library/node:24", nil, nil); err == nil {
		t.Error("accepted a base that is not pinned")
	}
	if _, err := AppDockerfile(app, base, nil, []string{"A;rm"}); err == nil {
		t.Error("accepted a bad variable name")
	}
}
