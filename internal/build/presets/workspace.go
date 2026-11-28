package presets

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/build"
)

// Sites in a folder of a repository (#146). The build runs from the root
// of the repository, so a monorepo installs as a whole; for a folder that
// is a package of a workspace at the root (pnpm-workspace.yaml, or
// "workspaces" in the root package.json for npm, Yarn and Bun), the
// proposal installs the workspace at the root and builds only that package
// and the workspace packages it depends on, with Turborepo when the root
// uses it. A folder that is no package of a workspace is a project of its
// own: the proposal changes into it first. Either way the output folder is
// relative to the site's folder.
//
// The files of the root are as untrusted as any other: only a few small
// ones are read, package.json as strict JSON, pnpm-workspace.yaml line by
// line (only its list of packages), turbo.json only looked up.

// Workspace kinds (Result.Workspace).
const (
	WorkspacePNPM = "pnpm"
	WorkspaceNPM  = "npm"
	WorkspaceYarn = "yarn"
	WorkspaceBun  = "bun"
)

const (
	// maxPatterns bounds the package patterns of a workspace that are
	// looked at, maxPattern each one.
	maxPatterns = 200
	maxPattern  = 255
)

// workspace is the root of the repository around a site in a folder.
type workspace struct {
	t       tree
	pkg     *packageJSON
	folder  string
	kind    string // Workspace*; "" when the folder is no package of a workspace
	turbo   bool
	name    string // the package name of the folder, "" when unusable
	pkgFile string // the file that lists the packages
}

// DetectIn is Detect for a site in a folder of its repository: root is
// the whole tree, site the folder's (both must tell links apart, as
// os.Root.FS does; open the folder with os.Root.OpenRoot so it cannot lead
// outside). folder is where site is in root, as build.CleanFolder returns
// it; "" makes DetectIn the same as Detect on root.
func DetectIn(root, site fs.FS, folder string, images []build.Image) (Result, error) {
	if _, ok := root.(fs.ReadLinkFS); !ok {
		return Result{}, ErrNoLinks
	}
	clean, err := build.CleanFolder(folder)
	if err != nil || clean != folder {
		return Result{}, fmt.Errorf("presets: %q is not a clean folder", folder)
	}
	if folder == "" {
		return Detect(root, images)
	}
	if _, ok := site.(fs.ReadLinkFS); !ok {
		return Result{}, ErrNoLinks
	}
	var notes []string
	t := tree{fsys: site, notes: &notes}
	rt := tree{fsys: root, notes: &notes}
	d := detector{t: t, images: images, folder: folder}
	d.ws = readWorkspace(rt, t, folder)
	res := d.detect()
	res.Notes = append(notes, res.Notes...)
	if res.Preset != "" {
		res.Name = displayName(res.Preset)
	}
	res.Folder = folder
	if d.ws.kind != "" {
		res.Workspace, res.Package, res.Turbo = d.ws.kind, d.ws.name, d.ws.turbo
	}
	return res, nil
}

// readWorkspace looks at the root of the repository for a workspace the
// folder belongs to.
func readWorkspace(root, site tree, folder string) *workspace {
	w := &workspace{t: root, folder: folder}
	pkg, _ := root.readPackageJSON()
	w.pkg = pkg
	var patterns []string
	switch {
	case root.isFile("pnpm-workspace.yaml"):
		w.kind, w.pkgFile = WorkspacePNPM, "pnpm-workspace.yaml"
		patterns = pnpmPackages(root.text("pnpm-workspace.yaml"))
	case pkg != nil && len(pkg.Workspaces) > 0:
		w.pkgFile = "package.json"
		patterns = pkg.workspaces()
		switch {
		case root.isFile("bun.lock") || root.isFile("bun.lockb"):
			w.kind = WorkspaceBun
		case root.isFile("yarn.lock") || strings.HasPrefix(pkg.PackageManager, "yarn@"):
			w.kind = WorkspaceYarn
		default:
			w.kind = WorkspaceNPM
		}
	default:
		return w
	}
	if !inWorkspace(patterns, folder) {
		root.note("The repository is a workspace, but %s is not one of its packages (%s); the folder is built as a project of its own.", folder, w.pkgFile)
		w.kind = ""
		return w
	}
	if sp, _ := site.readPackageJSON(); sp != nil {
		if validPackageName(sp.Name) {
			w.name = sp.Name
		} else if sp.Name != "" {
			root.note("The package name in %s/package.json cannot be used in a command; the package is chosen by its folder instead.", folder)
		}
	}
	turboFile := root.firstFile("turbo.json", "turbo.jsonc")
	switch {
	case turboFile != "" && pkg.has("turbo"):
		w.turbo = true
	case turboFile != "":
		root.note("The repository has %s but Turborepo is not among the root's packages; the package manager builds the site instead.", turboFile)
	}
	return w
}

// packageNameRe is what npm accepts as a package name, without uppercase
// letters, so a name can stand unquoted in a command.
var packageNameRe = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$`)

func validPackageName(n string) bool { return len(n) <= 214 && packageNameRe.MatchString(n) }

// workspaces returns the package patterns of package.json's "workspaces":
// a list, or an object with a list "packages" (Yarn 1).
func (p *packageJSON) workspaces() []string {
	if p == nil || len(p.Workspaces) == 0 {
		return nil
	}
	var list []string
	if json.Unmarshal(p.Workspaces, &list) == nil {
		return list
	}
	var obj struct {
		Packages []string `json:"packages"`
	}
	if json.Unmarshal(p.Workspaces, &obj) == nil {
		return obj.Packages
	}
	return nil
}

var (
	yamlPackagesKey  = regexp.MustCompile(`^packages\s*:\s*(?:#.*)?$`)
	yamlPackagesFlow = regexp.MustCompile(`^packages\s*:\s*\[([^\]]*)\]\s*(?:#.*)?$`)
	yamlListItem     = regexp.MustCompile(`^\s+-\s*(?:"([^"\n]*)"|'([^'\n]*)'|([^\s"'#][^#]*?))\s*(?:#.*)?$`)
)

// pnpmPackages returns the list "packages" of a pnpm-workspace.yaml, read
// line by line: a block list under the top-level key, or a flow list on
// its line. Anything else in the file is not looked at.
func pnpmPackages(src string) []string {
	var out []string
	in := false
	for line := range strings.SplitSeq(src, "\n") {
		line = strings.TrimRight(line, "\r")
		if m := yamlPackagesFlow.FindStringSubmatch(line); m != nil {
			for item := range strings.SplitSeq(m[1], ",") {
				if item = strings.Trim(strings.TrimSpace(item), `"'`); item != "" {
					out = append(out, item)
				}
			}
			return out
		}
		if yamlPackagesKey.MatchString(line) {
			in = true
			continue
		}
		if !in {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		m := yamlListItem.FindStringSubmatch(line)
		if m == nil {
			break // the next key
		}
		out = append(out, m[1]+m[2]+m[3])
		if len(out) >= maxPatterns {
			break
		}
	}
	return out
}

// inWorkspace tells whether folder is matched by the package patterns of
// a workspace ("apps/*", "packages/**", "docs", "!apps/old"); later
// patterns win over earlier ones, as with pnpm and npm.
func inWorkspace(patterns []string, folder string) bool {
	in := false
	for i, p := range patterns {
		if i >= maxPatterns {
			break
		}
		if len(p) > maxPattern {
			continue
		}
		neg := strings.HasPrefix(p, "!")
		p = strings.TrimPrefix(p, "!")
		p = strings.TrimPrefix(strings.TrimSpace(p), "./")
		p = strings.TrimSuffix(p, "/")
		if p == "" || strings.HasPrefix(p, "/") {
			continue
		}
		if matchGlob(strings.Split(p, "/"), strings.Split(folder, "/")) {
			in = !neg
		}
	}
	return in
}

// matchGlob matches path names against pattern names, "**" standing for
// any number of names (also none).
func matchGlob(pat, names []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for len(pat) > 0 && pat[0] == "**" {
				pat = pat[1:]
			}
			if len(pat) == 0 {
				return true
			}
			for i := range names {
				if matchGlob(pat, names[i:]) {
					return true
				}
			}
			return false
		}
		if len(names) == 0 {
			return false
		}
		if ok, err := path.Match(pat[0], names[0]); err != nil || !ok {
			return false
		}
		pat, names = pat[1:], names[1:]
	}
	return len(names) == 0
}

// buildLines are the commands that build the package of the workspace
// after the install at the root: the package and the workspace packages
// it depends on, with Turborepo when the root uses it. run and exec are
// the package manager's commands (packageManager). bin is the framework's
// own command, for a package without a build script.
func (w *workspace) buildLines(pkg *packageJSON, run, exec string, bin []string) []string {
	filter := w.name
	if !pkg.script("build") {
		if len(bin) == 0 {
			return nil
		}
		return []string{"cd " + w.folder, exec + " " + strings.Join(bin, " ")}
	}
	if w.turbo {
		if filter == "" {
			filter = "./" + w.folder
		}
		return []string{exec + " turbo run build --filter=" + filter}
	}
	switch w.kind {
	case WorkspacePNPM:
		pm, _, _ := strings.Cut(run, " run")
		if filter == "" {
			return []string{pm + " --filter ./" + w.folder + " run build"}
		}
		// "name..." is the package and every workspace package it
		// depends on, built in order.
		return []string{pm + " --filter " + filter + "... run build"}
	case WorkspaceYarn:
		if filter == "" {
			return []string{"cd " + w.folder, run + " build"}
		}
		pm, _, _ := strings.Cut(run, " run")
		return []string{pm + " workspace " + filter + " run build"}
	default:
		if filter == "" {
			filter = w.folder
		}
		return []string{run + " build --workspace=" + filter}
	}
}

// buildNote explains a workspace proposal.
func (w *workspace) buildNote() string {
	who := "the package in " + w.folder
	if w.name != "" {
		who = "the package " + w.name
	}
	switch {
	case w.turbo:
		return fmt.Sprintf("The site is %s of a %s workspace: the whole workspace is installed at the root of the repository, then Turborepo builds the site and the workspace packages it depends on.", who, w.kind)
	case w.kind == WorkspacePNPM:
		return fmt.Sprintf("The site is %s of a pnpm workspace: the whole workspace is installed at the root of the repository, then the site and the workspace packages it depends on are built.", who)
	}
	return fmt.Sprintf("The site is %s of a %s workspace: the whole workspace is installed at the root of the repository, then the site is built. Workspace packages it depends on are not built first; add their builds to the command if they need one.", who, w.kind)
}
