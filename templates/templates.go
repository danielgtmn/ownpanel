// Package templates is the catalog of app templates (#243): ready-made
// apps such as web analytics or a feed reader that the panel installs in
// one step, as an app site that runs a ready-made image (#238), the
// databases it needs (#241) and the links between them.
//
// Every template is a folder of this directory:
//
//	templates/<id>/template.json   what to install (Template)
//	templates/<id>/icon.svg        a square icon (checked: no scripts, no links)
//	templates/<id>/README.md       what it is and the first steps after installing
//
// Adding a template means adding a folder; nothing else changes. The
// folders are embedded into the binary and checked when the catalog is
// loaded, and the tests load every folder, so a template that does not
// validate never ships. Installing a template creates ordinary resources:
// afterwards they are changed like any other site or database.
package templates

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

// Template is one template.json.
type Template struct {
	// ID is the folder's name: lower-case letters, digits, hyphens.
	ID string `json:"id"`
	// Name is the product's name, Summary one line about it for the
	// catalog.
	Name    string `json:"name"`
	Summary string `json:"summary"`
	// Category is one of Categories.
	Category string `json:"category"`
	// Website is the product's home page (https), License its license
	// (SPDX identifier).
	Website string `json:"website"`
	License string `json:"license"`
	// Image is the ready-made image: a version tag, never "latest" (each
	// "fetch again" in the panel then stays on that version line).
	Image string `json:"image"`
	// Port is the port the app listens on in its container.
	Port int `json:"port"`
	// User is "UID:GID" (1 to 65535 each) for an image that would
	// otherwise start as root and switch users, which an app cannot do
	// (no privileges): the app then starts as that user right away. ""
	// keeps the image's own user.
	User string `json:"user,omitempty"`
	// Health is the app's HTTP check.
	Health Health `json:"health"`
	// MemoryMB is the memory limit the app needs (0: the default).
	MemoryMB int `json:"memory_mb,omitempty"`
	// Databases the template creates, by their local name.
	Databases []Database `json:"databases,omitempty"`
	// Env are the app's variables.
	Env map[string]Var `json:"env,omitempty"`
	// Links: database (local name) → variable of the app → field of the
	// database's connection (Fields).
	Links map[string]map[string]string `json:"links,omitempty"`
	// Inputs are asked for when installing.
	Inputs []Input `json:"inputs,omitempty"`

	// Icon and Readme are the folder's other files.
	Icon   []byte `json:"-"`
	Readme string `json:"-"`
}

// Health is the HTTP check of a template's app.
type Health struct {
	// Path is asked for with GET, e.g. "/api/heartbeat".
	Path string `json:"path"`
	// StartSeconds is how long the first start may take (0: the panel's
	// default). Apps that set up their database on the first start need
	// more.
	StartSeconds int `json:"start_seconds,omitempty"`
}

// Database is a database a template creates.
type Database struct {
	// Name is local to the template; installing names the database
	// "<site>-<name>".
	Name   string `json:"name"`
	Engine string `json:"engine"`
	Major  string `json:"major"`
}

// Var is a variable of the app: a fixed Value (which may refer to inputs
// and the site, see Placeholders) or a generated secret of Generate
// random bytes.
type Var struct {
	Value    string `json:"value,omitempty"`
	Generate int    `json:"generate,omitempty"`
	Secret   bool   `json:"secret,omitempty"`
}

// Input is a value the person gives when installing.
type Input struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Help     string `json:"help,omitempty"`
	Kind     string `json:"kind,omitempty"` // InputText (""), InputEmail, InputPassword
	Required bool   `json:"required,omitempty"`
	Default  string `json:"default,omitempty"`
}

// Kinds of inputs.
const (
	InputText     = "text"
	InputEmail    = "email"
	InputPassword = "password"
)

// Categories of templates.
var Categories = []string{"analytics", "automation", "content", "dev", "monitoring", "productivity", "security", "other"}

// Fields of a database's connection a link can give an app: the whole URL,
// or its parts for apps that want them one by one. "host" is the folder of
// the database's socket as the app sees it.
var Fields = []string{"url", "host", "port", "user", "password", "database"}

// Limits of a template.
const (
	MaxIconBytes   = 16 << 10
	MaxReadmeBytes = 16 << 10
	MaxJSONBytes   = 32 << 10
	MinGenerate    = 16
	MaxGenerate    = 64
	MaxInputBytes  = 1024
	// MaxLinkVariables is how many variables one link may set (the
	// panel's MaxDatabaseLinkVariables).
	MaxLinkVariables = 8
)

var (
	idRe     = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$`)
	dbNameRe = regexp.MustCompile(`^[a-z0-9]{1,16}$`)
	inputRe  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	placeRe  = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)
	spdxRe   = regexp.MustCompile(`^[A-Za-z0-9.+-]+(?: (?:OR|AND|WITH) [A-Za-z0-9.+-]+)*$`)
)

// envNameOK: a name an app's variable can have, the panel's rule.
func envNameOK(name string) bool { return apps.ValidEnvName(name) && !apps.ReservedEnv(name) }

// Placeholders a Value may use: {{input.NAME}}, {{site.domain}} (the
// site's first domain) and {{site.url}} ("https://" and that domain).
func placeholderOK(t *Template, p string) bool {
	switch p {
	case "site.domain", "site.url":
		return true
	}
	name, ok := strings.CutPrefix(p, "input.")
	return ok && slices.ContainsFunc(t.Inputs, func(in Input) bool { return in.Name == name })
}

// Validate checks a template completely: everything the panel relies on
// when it installs one.
func (t *Template) Validate() error {
	switch {
	case !idRe.MatchString(t.ID):
		return errors.New("id: lower-case letters, digits and hyphens, at most 32")
	case t.Name == "" || len(t.Name) > 40 || !printable(t.Name):
		return errors.New("name: 1 to 40 printable characters")
	case t.Summary == "" || len(t.Summary) > 120 || !printable(t.Summary):
		return errors.New("summary: 1 to 120 printable characters")
	case !slices.Contains(Categories, t.Category):
		return fmt.Errorf("category: one of %s", strings.Join(Categories, ", "))
	case !strings.HasPrefix(t.Website, "https://") || len(t.Website) > 200 || !printable(t.Website):
		return errors.New("website: an https address")
	case !spdxRe.MatchString(t.License):
		return errors.New("license: an SPDX identifier")
	case t.Port < 1 || t.Port > 65535:
		return errors.New("port: 1 to 65535")
	case t.User != "" && !ValidUser(t.User):
		return errors.New("user: UID:GID, numbers from 1 to 65535")
	case t.Health.StartSeconds < 0 || t.Health.StartSeconds > 600:
		return errors.New("health.start_seconds: 0 to 600")
	case t.MemoryMB < 0 || t.MemoryMB > 4096 || (t.MemoryMB != 0 && t.MemoryMB < 64):
		return errors.New("memory_mb: 64 to 4096 (or 0 for the default)")
	}
	if err := (apps.HealthCheck{Path: t.Health.Path, StartSeconds: t.Health.StartSeconds}).Validate(); err != nil {
		return fmt.Errorf("health: %w", err)
	}
	if len(t.Env)+countLinkVars(t) > apps.MaxPanelVariables {
		return fmt.Errorf("env and links: at most %d variables", apps.MaxPanelVariables)
	}
	if err := build.ValidFrom(t.Image); err != nil {
		return fmt.Errorf("image: %w", err)
	}
	if tag := imageTag(t.Image); tag == "" || tag == "latest" {
		return errors.New("image: name a version tag, not latest")
	}
	seenInput := map[string]bool{}
	for _, in := range t.Inputs {
		switch {
		case !inputRe.MatchString(in.Name) || seenInput[in.Name]:
			return fmt.Errorf("inputs: %q must be unique, upper-case letters, digits and _", in.Name)
		case in.Label == "" || len(in.Label) > 60 || !printable(in.Label):
			return fmt.Errorf("inputs.%s.label: 1 to 60 printable characters", in.Name)
		case len(in.Help) > 200 || !printable(in.Help):
			return fmt.Errorf("inputs.%s.help: at most 200 printable characters", in.Name)
		case in.Kind != "" && in.Kind != InputText && in.Kind != InputEmail && in.Kind != InputPassword:
			return fmt.Errorf("inputs.%s.kind: text, email or password", in.Name)
		case len(in.Default) > MaxInputBytes || !printable(in.Default):
			return fmt.Errorf("inputs.%s.default: at most %d printable characters", in.Name, MaxInputBytes)
		case in.Kind == InputPassword && in.Default != "":
			return fmt.Errorf("inputs.%s: a password has no default", in.Name)
		case in.Kind == InputEmail && in.Default != "" && !emailRe.MatchString(in.Default):
			return fmt.Errorf("inputs.%s.default: not an e-mail address", in.Name)
		case !inputUsed(t, in.Name):
			return fmt.Errorf("inputs.%s: no variable uses it", in.Name)
		}
		seenInput[in.Name] = true
	}
	dbs := map[string]bool{}
	for _, d := range t.Databases {
		if !dbNameRe.MatchString(d.Name) || dbs[d.Name] {
			return fmt.Errorf("databases: %q must be unique, lower-case letters and digits, at most 16", d.Name)
		}
		e, ok := dbengine.Get(d.Engine)
		if !ok {
			return fmt.Errorf("databases.%s.engine: one of %s", d.Name, strings.Join(dbengine.Names(), ", "))
		}
		if _, ok := e.Image(d.Major); !ok {
			return fmt.Errorf("databases.%s.major: a version of %s ownpanel offers", d.Name, d.Engine)
		}
		dbs[d.Name] = true
	}
	setBy := map[string]string{}
	for name, v := range t.Env {
		switch {
		case !envNameOK(name):
			return fmt.Errorf("env: %q is not a name a template can set (upper-case letters, digits and _, not one the server sets)", name)
		case v.Generate != 0 && v.Value != "":
			return fmt.Errorf("env.%s: either a value or generate", name)
		case v.Generate != 0 && (v.Generate < MinGenerate || v.Generate > MaxGenerate):
			return fmt.Errorf("env.%s.generate: %d to %d bytes", name, MinGenerate, MaxGenerate)
		case v.Generate != 0 && !v.Secret:
			return fmt.Errorf("env.%s: a generated value must be secret", name)
		case len(v.Value) > 4096 || strings.ContainsAny(v.Value, "\r\n\x00"):
			return fmt.Errorf("env.%s.value: one line, at most 4096 bytes", name)
		case v.Secret && v.Generate == 0 && !placeRe.MatchString(v.Value) && utf8.RuneCountInString(v.Value) < apps.MinSecretMask:
			return fmt.Errorf("env.%s: a secret value needs at least %d characters", name, apps.MinSecretMask)
		}
		for _, m := range placeRe.FindAllStringSubmatch(v.Value, -1) {
			if !placeholderOK(t, m[1]) {
				return fmt.Errorf("env.%s: unknown placeholder {{%s}}", name, m[1])
			}
		}
		if strings.Contains(placeRe.ReplaceAllString(v.Value, ""), "{{") {
			return fmt.Errorf("env.%s: an unfinished placeholder", name)
		}
		setBy[name] = "env"
	}
	for db, vars := range t.Links {
		if !dbs[db] {
			return fmt.Errorf("links: no database %q in databases", db)
		}
		if len(vars) == 0 || len(vars) > MaxLinkVariables {
			return fmt.Errorf("links.%s: 1 to %d variables", db, MaxLinkVariables)
		}
		for name, field := range vars {
			switch {
			case !envNameOK(name):
				return fmt.Errorf("links.%s: %q is not a name a template can set", db, name)
			case !slices.Contains(Fields, field):
				return fmt.Errorf("links.%s.%s: one of %s", db, name, strings.Join(Fields, ", "))
			case setBy[name] != "":
				return fmt.Errorf("links.%s.%s: set twice", db, name)
			}
			setBy[name] = "link"
		}
	}
	for name := range dbs {
		if len(t.Links[name]) == 0 {
			return fmt.Errorf("databases.%s: not linked to the app", name)
		}
	}
	if err := checkIcon(t.Icon); err != nil {
		return fmt.Errorf("icon.svg: %w", err)
	}
	if len(t.Readme) == 0 || len(t.Readme) > MaxReadmeBytes || !utf8Text(t.Readme) {
		return fmt.Errorf("README.md: 1 byte to %d KB of text", MaxReadmeBytes>>10)
	}
	return nil
}

// ValidUser tells whether s is "UID:GID" with both numbers from 1 to
// 65535, written plainly (no sign, no leading zeros): root (0) is not
// something a template asks for.
func ValidUser(s string) bool { return apps.ValidUser(s) }

// imageTag is the tag of an image reference ("" without one).
func imageTag(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	last := ref[strings.LastIndex(ref, "/")+1:]
	_, tag, _ := strings.Cut(last, ":")
	return tag
}

func printable(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return utf8Text(s)
}

func utf8Text(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

func countLinkVars(t *Template) int {
	n := 0
	for _, vars := range t.Links {
		n += len(vars)
	}
	return n
}

// inputUsed: some variable's value refers to the input.
func inputUsed(t *Template, name string) bool {
	for _, v := range t.Env {
		for _, m := range placeRe.FindAllStringSubmatch(v.Value, -1) {
			if m[1] == "input."+name {
				return true
			}
		}
	}
	return false
}

// checkIcon allows a plain SVG only: an allowlist of shape elements and
// presentation attributes, parsed as XML. No scripts, styles, links (no
// href at all), embedded images or documents, event handlers, entities or
// references outside the file. The web interface shows it as an image
// (which runs nothing) and the panel serves it with a policy that allows
// nothing, so this is a further line, and it keeps the catalog clean.
func checkIcon(b []byte) error {
	if len(b) == 0 || len(b) > MaxIconBytes {
		return fmt.Errorf("1 byte to %d KB", MaxIconBytes>>10)
	}
	if !utf8.Valid(b) {
		return errors.New("must be UTF-8")
	}
	dec := xml.NewDecoder(bytes.NewReader(b))
	dec.Strict = true
	roots := 0
	var stack []string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("not well-formed: %w", err)
		}
		switch tk := tok.(type) {
		case xml.StartElement:
			if tk.Name.Space != svgNS || !iconElements[tk.Name.Local] {
				return fmt.Errorf("element <%s> is not allowed", tk.Name.Local)
			}
			if len(stack) == 0 {
				roots++
				if tk.Name.Local != "svg" {
					return errors.New("must be an SVG document")
				}
			}
			for _, at := range tk.Attr {
				if at.Name.Space == "" && at.Name.Local == "xmlns" {
					if at.Value != svgNS {
						return errors.New("only the SVG namespace")
					}
					continue
				}
				if at.Name.Space != "" || !iconAttrs[at.Name.Local] {
					return fmt.Errorf("attribute %s is not allowed", at.Name.Local)
				}
				v := strings.ToLower(at.Value)
				if strings.Contains(v, "url(") && !localURLRe.MatchString(v) || strings.ContainsAny(v, "<>\\:") || strings.Contains(v, "//") {
					return fmt.Errorf("attribute %s has a value that is not allowed", at.Name.Local)
				}
			}
			stack = append(stack, tk.Name.Local)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(bytes.TrimSpace(tk)) > 0 && (len(stack) == 0 || (stack[len(stack)-1] != "title" && stack[len(stack)-1] != "desc")) {
				return errors.New("text is only allowed in <title> and <desc>")
			}
		case xml.Directive:
			return errors.New("declarations (<!...>) are not allowed")
		case xml.ProcInst:
			if tk.Target != "xml" {
				return errors.New("processing instructions are not allowed")
			}
		}
	}
	if roots != 1 {
		return errors.New("must be one SVG document")
	}
	return nil
}

const svgNS = "http://www.w3.org/2000/svg"

var (
	iconElements = setOf("svg", "g", "path", "rect", "circle", "ellipse", "line", "polyline", "polygon",
		"title", "desc", "defs", "linearGradient", "radialGradient", "stop", "clipPath", "mask")
	iconAttrs = setOf("viewBox", "width", "height", "version", "id", "d", "x", "y", "x1", "y1", "x2", "y2",
		"cx", "cy", "r", "rx", "ry", "fx", "fy", "points", "transform", "opacity",
		"fill", "fill-opacity", "fill-rule", "stroke", "stroke-width", "stroke-opacity", "stroke-linecap",
		"stroke-linejoin", "stroke-miterlimit", "stroke-dasharray", "stroke-dashoffset", "clip-rule",
		"clip-path", "mask", "offset", "stop-color", "stop-opacity", "gradientUnits", "gradientTransform",
		"spreadMethod", "clipPathUnits", "maskUnits", "maskContentUnits", "preserveAspectRatio")
	localURLRe = regexp.MustCompile(`^url\(#[a-z0-9_-]+\)$`)
)

func setOf(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

// Load reads every template folder of fsys (one level: <id>/template.json,
// icon.svg, README.md) and checks it. A folder whose name is not its id,
// or a file that is missing, is an error: a catalog is all or nothing.
func Load(fsys fs.FS) ([]Template, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var out []Template
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		t, err := loadOne(fsys, e.Name())
		if err != nil {
			return nil, fmt.Errorf("template %s: %w", e.Name(), err)
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func loadOne(fsys fs.FS, dir string) (Template, error) {
	read := func(name string, max int) ([]byte, error) {
		f, err := fsys.Open(dir + "/" + name)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
		if err != nil {
			return nil, err
		}
		if len(b) > max {
			return nil, fmt.Errorf("%s is larger than %d KB", name, max>>10)
		}
		return b, nil
	}
	data, err := read("template.json", MaxJSONBytes)
	if err != nil {
		return Template{}, err
	}
	var t Template
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return Template{}, fmt.Errorf("template.json: %w", err)
	}
	if dec.More() {
		return Template{}, errors.New("template.json: more than one object")
	}
	if t.ID != dir {
		return Template{}, fmt.Errorf("id %q is not the folder's name", t.ID)
	}
	if t.Icon, err = read("icon.svg", MaxIconBytes); err != nil {
		return Template{}, err
	}
	readme, err := read("README.md", MaxReadmeBytes)
	if err != nil {
		return Template{}, err
	}
	t.Readme = string(readme)
	if err := t.Validate(); err != nil {
		return Template{}, err
	}
	return t, nil
}

var (
	catalogOnce sync.Once
	catalog     []Template
	catalogErr  error
)

// All returns the built-in catalog. It panics if the catalog does not
// validate: the tests make sure that never ships.
func All() []Template {
	catalogOnce.Do(func() { catalog, catalogErr = Load(builtin()) })
	if catalogErr != nil {
		panic(catalogErr)
	}
	out := make([]Template, len(catalog))
	for i, t := range catalog {
		out[i] = t.clone()
	}
	return out
}

// clone is a deep copy: the catalog is shared, a caller may change what
// it gets.
func (t Template) clone() Template {
	t.Databases = slices.Clone(t.Databases)
	t.Inputs = slices.Clone(t.Inputs)
	t.Icon = slices.Clone(t.Icon)
	env := make(map[string]Var, len(t.Env))
	for k, v := range t.Env {
		env[k] = v
	}
	t.Env = env
	links := make(map[string]map[string]string, len(t.Links))
	for db, vars := range t.Links {
		m := make(map[string]string, len(vars))
		for k, v := range vars {
			m[k] = v
		}
		links[db] = m
	}
	t.Links = links
	return t
}

// Get returns the built-in template id.
func Get(id string) (Template, bool) {
	for _, t := range All() {
		if t.ID == id {
			return t, true
		}
	}
	return Template{}, false
}

// NeedsDomain tells whether a variable of the template refers to the
// site's domain or address: such an app does not work without one.
func (t Template) NeedsDomain() bool {
	for _, v := range t.Env {
		for _, m := range placeRe.FindAllStringSubmatch(v.Value, -1) {
			if strings.HasPrefix(m[1], "site.") {
				return true
			}
		}
	}
	return false
}

// Site is what a template's values may refer to of the site it is
// installed as.
type Site struct {
	// Domain is the site's first domain ("" when it has none yet).
	Domain string
}

// App is a template's app as it is to be installed: plain variables and
// secret ones (generated or marked secret). Links are not in it: the
// panel adds the links' variables from the databases it creates.
type App struct {
	Env, Secrets map[string]string
}

// Render checks the inputs and makes the app's variables. Inputs that are
// not in the template are refused; missing ones take their default, and a
// missing required one is an error. Generated secrets are new each time.
func (t Template) Render(inputs map[string]string, site Site) (App, error) {
	vals := map[string]string{}
	for name := range inputs {
		if !slices.ContainsFunc(t.Inputs, func(in Input) bool { return in.Name == name }) {
			return App{}, fmt.Errorf("%s is not an input of %s", name, t.Name)
		}
	}
	for _, in := range t.Inputs {
		v := inputs[in.Name]
		if in.Kind != InputPassword {
			v = strings.TrimSpace(v)
		}
		if strings.TrimSpace(v) == "" {
			v = in.Default
		}
		switch {
		case v == "" && in.Required:
			return App{}, fmt.Errorf("%s is missing", in.Label)
		case len(v) > MaxInputBytes || !printable(v):
			return App{}, fmt.Errorf("%s: at most %d printable characters on one line", in.Label, MaxInputBytes)
		case in.Kind == InputEmail && v != "" && !emailRe.MatchString(v):
			return App{}, fmt.Errorf("%s is not an e-mail address", in.Label)
		case in.Kind == InputPassword && v != "" && utf8.RuneCountInString(v) < MinPassword:
			return App{}, fmt.Errorf("%s needs at least %d characters", in.Label, MinPassword)
		}
		vals["input."+in.Name] = v
	}
	if site.Domain != "" && !domainRe.MatchString(site.Domain) {
		return App{}, errors.New("the site's domain is not a valid name")
	}
	vals["site.domain"] = site.Domain
	vals["site.url"] = ""
	if site.Domain != "" {
		vals["site.url"] = "https://" + site.Domain
	}
	secretInput := func(value string) bool {
		for _, m := range placeRe.FindAllStringSubmatch(value, -1) {
			name, _ := strings.CutPrefix(m[1], "input.")
			if slices.ContainsFunc(t.Inputs, func(in Input) bool { return in.Name == name && in.Kind == InputPassword }) {
				return true
			}
		}
		return false
	}
	app := App{Env: map[string]string{}, Secrets: map[string]string{}}
	for name, v := range t.Env {
		var value string
		if v.Generate > 0 {
			b := make([]byte, v.Generate)
			if _, err := rand.Read(b); err != nil {
				return App{}, err
			}
			value = base64.RawURLEncoding.EncodeToString(b)
		} else {
			value = placeRe.ReplaceAllStringFunc(v.Value, func(m string) string {
				return vals[placeRe.FindStringSubmatch(m)[1]]
			})
		}
		if v.Secret || secretInput(v.Value) {
			if value == "" {
				// An optional password left empty: the app's own default.
				continue
			}
			if utf8.RuneCountInString(value) < apps.MinSecretMask {
				return App{}, fmt.Errorf("%s: a secret value needs at least %d characters", name, apps.MinSecretMask)
			}
			app.Secrets[name] = value
		} else {
			app.Env[name] = value
		}
	}
	return app, nil
}

var (
	emailRe  = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	domainRe = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9-]{2,63}$`)
)

// MinPassword is the shortest password input a template accepts.
const MinPassword = 8
