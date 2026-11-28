package presets

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/build"
)

// Apps (#142). A site that runs as an app and has no Dockerfile is built
// from a preset: the build service recognises the framework here and
// writes a Dockerfile for it (AppDockerfile). The Dockerfile has two
// stages on the same pinned Node.js image: the first installs the
// packages and builds the site, the second gets only what the server needs
// (the build output and the production packages), runs as the image's
// unprivileged user node and listens on build.AppPort.

// App is how an app is built from a preset.
type App struct {
	// Preset is build.PresetAstro or build.PresetNextJS, Name the same for
	// people.
	Preset string
	Name   string
	// Image is the Node.js image of both stages (a Name of the list).
	Image string
	// PackageManager is the one the steps use.
	PackageManager string
	// Install, Build and Prune are the shell commands of the first stage:
	// install every package, build, then drop the development packages
	// (Prune is empty when the package manager cannot).
	Install, Build, Prune string
	// Copy are the paths (files or folders, relative to the tree) the
	// second stage takes from the first, each to the same place; Standalone
	// copies of Next.js are in CopyTo.
	Copy   []string
	CopyTo [][2]string
	// Env are fixed variables of the running app.
	Env [][2]string
	// Start is the command of the image (exec form).
	Start []string
	// Notes explain the choice, as sentences for people.
	Notes []string

	extraNotes []string
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ErrNoApp: no preset fits the tree.
var ErrNoApp = errors.New("no preset fits")

// AppError says why a tree cannot be built with a preset, for people.
type AppError struct{ Msg string }

func (e *AppError) Error() string { return e.Msg }

func appErrorf(format string, args ...any) error {
	return &AppError{Msg: fmt.Sprintf(format, args...)}
}

// DetectApp chooses the preset of an app from the root of the source tree
// fsys (want: build.PresetAuto to recognise it, or a preset to insist on)
// and the Node.js image from images. The tree is untrusted, read as in
// Detect.
func DetectApp(fsys fs.FS, images []build.Image, want string) (App, error) {
	if _, ok := fsys.(fs.ReadLinkFS); !ok {
		return App{}, ErrNoLinks
	}
	var notes []string
	t := tree{fsys: fsys, notes: &notes}
	d := detector{t: t, images: images}
	pkg, hasPkg := t.readPackageJSON()
	d.pkg = pkg
	if !hasPkg {
		return App{}, appErrorf("the site has neither a Dockerfile nor a package.json; add a Dockerfile that builds the app")
	}
	preset := want
	if preset == build.PresetAuto {
		switch {
		case pkg.has("next"):
			preset = build.PresetNextJS
		case pkg.has("astro"):
			preset = build.PresetAstro
		default:
			return App{}, appErrorf("the kind of app was not recognised (Astro or Next.js); add a Dockerfile that builds the app")
		}
	}
	var app App
	var err error
	switch preset {
	case build.PresetAstro:
		app, err = d.astroApp()
	case build.PresetNextJS:
		app, err = d.nextApp()
	default:
		return App{}, ErrNoApp
	}
	if err != nil {
		return App{}, err
	}
	app.Preset = preset
	app.Name = displayName(preset)
	var res Result
	app.Image = d.nodeImage(&res)
	if app.Image == "" {
		return App{}, appErrorf("this server has no Node.js image to build the app with")
	}
	pm, install, run, _ := d.packageManager()
	app.PackageManager = pm
	app.Install = install
	app.Build = run + " build"
	if !pkg.script("build") {
		return App{}, appErrorf("package.json has no build script; add one (such as \"build\": \"%s build\") or a Dockerfile", map[string]string{build.PresetAstro: "astro", build.PresetNextJS: "next"}[preset])
	}
	app.Prune = pruneCommand(pm, d.yarnBerry())
	if app.Prune == "" && needsModules(app) {
		notes = append(notes, "The development packages stay in the image: this package manager cannot remove them after the build.")
	}
	if strings.HasPrefix(install, "corepack ") || strings.HasPrefix(app.Prune, "corepack ") {
		app.Env = append([][2]string{{"COREPACK_ENABLE_DOWNLOAD_PROMPT", "0"}}, app.Env...)
	}
	app.Notes = append(notes, res.Notes...)
	app.Notes = append(app.Notes, app.extraNotes...)
	app.extraNotes = nil
	return app, nil
}

func needsModules(a App) bool { return slices.Contains(a.Copy, "node_modules") }

// pruneCommand removes the development packages after the build.
func pruneCommand(pm string, berry bool) string {
	switch pm {
	case PNPM:
		return "corepack pnpm prune --prod --ignore-scripts"
	case Yarn:
		if berry {
			return ""
		}
		return "yarn install --production --frozen-lockfile --ignore-scripts --prefer-offline"
	default:
		return "npm prune --omit=dev --ignore-scripts"
	}
}

func (d *detector) astroApp() (App, error) {
	if !d.pkg.has("@astrojs/node") {
		return App{}, appErrorf("an Astro site runs as an app only with the Node adapter: add @astrojs/node (mode \"standalone\") to the site, or a Dockerfile")
	}
	cfg := d.t.firstFile("astro.config.mjs", "astro.config.js", "astro.config.ts", "astro.config.mts", "astro.config.cjs")
	out := "dist"
	if cfg != "" {
		src := d.t.text(cfg)
		if v, _ := findJSString(src, "mode"); v == "middleware" {
			return App{}, appErrorf("the Node adapter of the site is in middleware mode, which needs a server of its own; use mode \"standalone\", or a Dockerfile")
		}
		out = d.configOutput(cfg, "outDir", "dist")
	}
	if out == "." {
		return App{}, appErrorf("the output folder of the site is the site itself; set outDir to a folder such as dist")
	}
	return App{
		Copy:  []string{"package.json", "node_modules", out},
		Env:   [][2]string{{"NODE_ENV", "production"}, {"HOST", "0.0.0.0"}, {"PORT", strconv.Itoa(build.AppPort)}},
		Start: []string{"node", "./" + out + "/server/entry.mjs"},
	}, nil
}

func (d *detector) nextApp() (App, error) {
	cfg := d.t.firstFile("next.config.js", "next.config.mjs", "next.config.ts", "next.config.cjs", "next.config.mts")
	src := ""
	if cfg != "" {
		src = d.t.text(cfg)
	}
	output, _ := findJSString(src, "output")
	if output == "export" {
		return App{}, appErrorf("the Next.js site is set up as finished pages (output: 'export'); publish it as a static site, or remove that setting to run it as an app")
	}
	dist := ".next"
	if v, _ := findJSString(src, "distDir"); v != "" {
		c, err := (build.Settings{Output: v}).Clean(nil)
		if err != nil || c.Output == "." {
			return App{}, appErrorf("the distDir of the site is not a folder inside it")
		}
		dist = c.Output
	}
	env := [][2]string{{"NODE_ENV", "production"}, {"HOSTNAME", "0.0.0.0"}, {"PORT", strconv.Itoa(build.AppPort)}, {"NEXT_TELEMETRY_DISABLED", "1"}}
	app := App{Env: env}
	if output == "standalone" {
		app.CopyTo = [][2]string{{dist + "/standalone", "."}, {dist + "/static", dist + "/static"}}
		if d.t.isDir("public") {
			app.CopyTo = append(app.CopyTo, [2]string{"public", "public"})
		}
		app.Start = []string{"node", "server.js"}
		app.extraNotes = append(app.extraNotes, "Next.js writes its cache of optimised images to the image, which is read-only while the app runs; images are then optimised on every request.")
		return app, nil
	}
	app.Copy = []string{"package.json", "node_modules", dist}
	if d.t.isDir("public") {
		app.Copy = append(app.Copy, "public")
	}
	if cfg != "" {
		app.Copy = append(app.Copy, cfg)
	}
	app.Start = []string{"node_modules/.bin/next", "start", "-H", "0.0.0.0", "-p", strconv.Itoa(build.AppPort)}
	app.extraNotes = append(app.extraNotes, "Set output: 'standalone' in the Next.js configuration for a smaller image.")
	if dist != ".next" {
		app.extraNotes = append(app.extraNotes, "The site builds to "+dist+".")
	}
	return app, nil
}

// AppDockerfile writes the Dockerfile of a preset: base is the pinned
// reference of app.Image, args the names of the build's variables (build
// arguments of the first stage) and secrets the names of its secrets
// (read from /run/secrets in each step of the first stage, never stored in
// a layer). Every name is a valid variable name (build.Spec.Validate);
// paths come from the detection above, each a clean path inside the tree.
func AppDockerfile(app App, base string, args, secrets []string) (string, error) {
	if !build.ValidImage(build.Image{Name: app.Image, Ref: base}) {
		return "", errors.New("the base image is not a pinned reference")
	}
	for _, p := range append(slices.Clone(app.Copy), flatten(app.CopyTo)...) {
		if !safePath(p) {
			return "", fmt.Errorf("the path %q cannot be used in the Dockerfile", p)
		}
	}
	for _, n := range append(slices.Clone(args), secrets...) {
		if !envNameRe.MatchString(n) {
			return "", errors.New("a variable name is not valid")
		}
	}
	slices.Sort(args)
	slices.Sort(secrets)
	var b strings.Builder
	fmt.Fprintf(&b, "# Written by the ownpanel build service: %s, built with %s.\n", app.Name, app.PackageManager)
	fmt.Fprintf(&b, "FROM %s AS build\n", base)
	b.WriteString("WORKDIR /app\n")
	b.WriteString("ENV CI=1 NEXT_TELEMETRY_DISABLED=1 ASTRO_TELEMETRY_DISABLED=1 COREPACK_ENABLE_DOWNLOAD_PROMPT=0\n")
	for _, a := range args {
		fmt.Fprintf(&b, "ARG %s\n", a)
	}
	b.WriteString("COPY . .\n")
	run := func(cmd string) {
		b.WriteString("RUN")
		for _, s := range secrets {
			fmt.Fprintf(&b, " --mount=type=secret,id=%s", s)
		}
		b.WriteString(" ")
		for _, s := range secrets {
			fmt.Fprintf(&b, "%s=\"$(cat /run/secrets/%s)\" && export %s && ", s, s, s)
		}
		b.WriteString(cmd + "\n")
	}
	run(app.Install)
	run(app.Build)
	if app.Prune != "" && needsModules(app) {
		run(app.Prune)
	}
	fmt.Fprintf(&b, "\nFROM %s\n", base)
	b.WriteString("WORKDIR /app\n")
	if len(app.Env) > 0 {
		b.WriteString("ENV")
		for _, e := range app.Env {
			fmt.Fprintf(&b, " %s=%s", e[0], e[1])
		}
		b.WriteString("\n")
	}
	for _, p := range app.Copy {
		fmt.Fprintf(&b, "COPY --from=build /app/%s ./%s\n", p, p)
	}
	for _, p := range app.CopyTo {
		fmt.Fprintf(&b, "COPY --from=build /app/%s ./%s\n", p[0], p[1])
	}
	b.WriteString("USER node\n")
	fmt.Fprintf(&b, "EXPOSE %d\n", build.AppPort)
	quoted := make([]string, len(app.Start))
	for i, s := range app.Start {
		quoted[i] = strconv.Quote(s)
	}
	fmt.Fprintf(&b, "CMD [%s]\n", strings.Join(quoted, ", "))
	return b.String(), nil
}

func flatten(pairs [][2]string) []string {
	var out []string
	for _, p := range pairs {
		out = append(out, p[0], p[1])
	}
	return out
}

// safePath: a clean relative path of plain characters (no spaces, quotes
// or anything else a Dockerfile would read differently).
func safePath(p string) bool {
	if p == "." {
		return true
	}
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
		return false
	}
	for _, r := range p {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-/", r)) {
			return false
		}
	}
	return true
}
