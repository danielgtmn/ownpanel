package templates

import (
	"strings"
	"testing"
	"testing/fstest"
)

// Every folder of the catalog loads and validates: a template that does
// not never ships.
func TestBuiltinCatalog(t *testing.T) {
	all, err := Load(builtin())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) == 0 {
		t.Fatal("the catalog is empty")
	}
	for _, tpl := range all {
		if _, err := tpl.Render(defaults(tpl), Site{Domain: "example.com"}); err != nil {
			t.Errorf("%s: %v", tpl.ID, err)
		}
	}
	if got, ok := Get("umami"); !ok || got.Name != "Umami" {
		t.Errorf("Get(umami) = %v, %v", got.Name, ok)
	}
}

func defaults(t Template) map[string]string {
	m := map[string]string{}
	for _, in := range t.Inputs {
		switch in.Kind {
		case InputEmail:
			m[in.Name] = "admin@example.com"
		default:
			m[in.Name] = "a-value-1234"
		}
	}
	return m
}

const icon = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><rect width="1" height="1"/></svg>`

func valid() Template {
	return Template{
		ID: "demo", Name: "Demo", Summary: "A demo", Category: "other",
		Website: "https://example.com", License: "MIT",
		Image: "docker.io/library/nginx:1.27", Port: 8080,
		Health:    Health{Path: "/"},
		Databases: []Database{{Name: "db", Engine: "postgres", Major: "17"}},
		Env: map[string]Var{
			"SECRET": {Generate: 32, Secret: true},
			"URL":    {Value: "{{site.url}}/x"},
			"ADMIN":  {Value: "{{input.ADMIN_EMAIL}}"},
			"PASS":   {Value: "{{input.ADMIN_PASSWORD}}"},
		},
		Links: map[string]map[string]string{"db": {"DB_HOST": "host", "DB_PASSWORD": "password"}},
		Inputs: []Input{
			{Name: "ADMIN_EMAIL", Label: "Admin e-mail", Kind: InputEmail, Required: true},
			{Name: "ADMIN_PASSWORD", Label: "Admin password", Kind: InputPassword, Required: true},
		},
		Icon:   []byte(icon),
		Readme: "Hello",
	}
}

func TestValidate(t *testing.T) {
	if err := (&Template{}).Validate(); err == nil {
		t.Error("an empty template validated")
	}
	v := valid()
	if err := v.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*Template){
		"id":               func(t *Template) { t.ID = "Demo" },
		"latest":           func(t *Template) { t.Image = "nginx:latest" },
		"no tag":           func(t *Template) { t.Image = "nginx" },
		"local transport":  func(t *Template) { t.Image = "oci-archive:/x:1" },
		"localhost":        func(t *Template) { t.Image = "localhost:5000/x:1" },
		"newline in image": func(t *Template) { t.Image = "nginx:1\nRUN id" },
		"category":         func(t *Template) { t.Category = "games" },
		"http website":     func(t *Template) { t.Website = "http://example.com" },
		"port":             func(t *Template) { t.Port = 0 },
		"health":           func(t *Template) { t.Health.Path = "health" },
		"engine":           func(t *Template) { t.Databases[0].Engine = "oracle" },
		"major":            func(t *Template) { t.Databases[0].Major = "9" },
		"unlinked db":      func(t *Template) { t.Links = nil },
		"link unknown db":  func(t *Template) { t.Links["other"] = map[string]string{"X": "url"} },
		"field":            func(t *Template) { t.Links["db"]["DB_HOST"] = "socket" },
		"twice":            func(t *Template) { t.Links["db"]["URL"] = "url" },
		"reserved":         func(t *Template) { t.Env["PORT"] = Var{Value: "1"} },
		"reserved prefix":  func(t *Template) { t.Env["LD_PRELOAD"] = Var{Value: "x"} },
		"placeholder":      func(t *Template) { t.Env["X"] = Var{Value: "{{env.HOME}}"} },
		"unknown input":    func(t *Template) { t.Env["X"] = Var{Value: "{{input.NOPE}}"} },
		"unfinished":       func(t *Template) { t.Env["X"] = Var{Value: "{{site.url"} },
		"newline value":    func(t *Template) { t.Env["X"] = Var{Value: "a\nb"} },
		"generate short":   func(t *Template) { t.Env["X"] = Var{Generate: 4, Secret: true} },
		"generate plain":   func(t *Template) { t.Env["X"] = Var{Generate: 32} },
		"value and gen":    func(t *Template) { t.Env["X"] = Var{Generate: 32, Value: "x", Secret: true} },
		"password default": func(t *Template) { t.Inputs[1].Default = "x" },
		"input name":       func(t *Template) { t.Inputs[0].Name = "admin" },
		"script icon":      func(t *Template) { t.Icon = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>x</script></svg>`) },
		"handler icon":     func(t *Template) { t.Icon = []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="x"></svg>`) },
		"link icon": func(t *Template) {
			t.Icon = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><a href="https://x">x</a></svg>`)
		},
		"not svg":         func(t *Template) { t.Icon = []byte(`<html></html>`) },
		"empty readme":    func(t *Template) { t.Readme = "" },
		"memory":          func(t *Template) { t.MemoryMB = 10 },
		"control in name": func(t *Template) { t.Name = "a\x01" },
		"lower-case env":  func(t *Template) { t.Env["db_path"] = Var{Value: "/data"} },
		"lower-case link": func(t *Template) { t.Links["db"]["db_url"] = "url" },
		"health quote":    func(t *Template) { t.Health.Path = "/a\"b" },
		"health double":   func(t *Template) { t.Health.Path = "//evil" },
		"short secret":    func(t *Template) { t.Env["X"] = Var{Value: "abc", Secret: true} },
		"unused input":    func(t *Template) { t.Inputs = append(t.Inputs, Input{Name: "UNUSED", Label: "Unused"}) },
		"email default":   func(t *Template) { t.Inputs[0].Default = "nope" },
		"slash handler":   func(t *Template) { t.Icon = []byte(`<svg xmlns="http://www.w3.org/2000/svg"/onload="x"></svg>`) },
		"entity js": func(t *Template) {
			t.Icon = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><a href="&#106;avascript:x"/></svg>`)
		},
		"set animate": func(t *Template) {
			t.Icon = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><set attributeName="href" to="x"/></svg>`)
		},
		"style url": func(t *Template) {
			t.Icon = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect style="fill:url(//e/x)"/></svg>`)
		},
		"fill url": func(t *Template) {
			t.Icon = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect fill="url(//e/x)"/></svg>`)
		},
		"feImage": func(t *Template) {
			t.Icon = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><feImage href="//e/x"/></svg>`)
		},
		"doctype": func(t *Template) {
			t.Icon = []byte(`<!DOCTYPE svg [<!ENTITY a "b">]><svg xmlns="http://www.w3.org/2000/svg"/>`)
		},
		"two roots": func(t *Template) { t.Icon = []byte(icon + icon) },
		"license":   func(t *Template) { t.License = "see LICENSE file" },
	}
	for name, f := range bad {
		v := valid()
		v.Links = map[string]map[string]string{"db": {"DB_HOST": "host", "DB_PASSWORD": "password"}}
		f(&v)
		if err := v.Validate(); err == nil {
			t.Errorf("%s: validated", name)
		}
	}
}

func TestUser(t *testing.T) {
	for _, s := range []string{"1:1", "10001:10001", "65535:65535", "999:1000"} {
		if !ValidUser(s) {
			t.Errorf("%q refused", s)
		}
		v := valid()
		v.User = s
		if err := v.Validate(); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"0:0", "0:1", "1:0", "65536:1", "1:65536", "99999:1", "100000:1", "01:1", "+1:1", "-1:1",
		"1", "1:", ":1", "1:1:1", "1 :1", " 1:1", "1:1\n", "root:root", "app", "1000:root", "0x10:1", "１:1"} {
		if ValidUser(s) {
			t.Errorf("%q accepted", s)
		}
		v := valid()
		v.User = s
		if err := v.Validate(); err == nil {
			t.Errorf("%q: validated", s)
		}
	}
	v := valid()
	v.User = ""
	if err := v.Validate(); err != nil {
		t.Errorf("no user: %v", err)
	}
}

// Source-available licenses have no SPDX id of their own: LicenseRef-….
func TestLicenseRef(t *testing.T) {
	for _, l := range []string{"LicenseRef-Sustainable-Use", "LicenseRef-MSCL-1.0-GPL", "AGPL-3.0", "MIT OR Apache-2.0"} {
		v := valid()
		v.License = l
		if err := v.Validate(); err != nil {
			t.Errorf("%q: %v", l, err)
		}
	}
}

func TestLoadUser(t *testing.T) {
	tpl := `{"id":"demo","name":"Demo","summary":"A demo","category":"other","website":"https://example.com",
		"license":"MIT","image":"docker.io/library/nginx:1.27","port":8080,"user":"%s","health":{"path":"/"}}`
	for user, ok := range map[string]bool{"10001:10001": true, "0:0": false, "root": false} {
		fsys := fstest.MapFS{
			"demo/template.json": {Data: []byte(strings.Replace(tpl, "%s", user, 1))},
			"demo/icon.svg":      {Data: []byte(icon)},
			"demo/README.md":     {Data: []byte("Hello")},
		}
		all, err := Load(fsys)
		if ok && (err != nil || all[0].User != user) {
			t.Errorf("%s: %v %v", user, all, err)
		}
		if !ok && err == nil {
			t.Errorf("%s: loaded", user)
		}
	}
	if got, _ := Get("memos"); got.User != "10001:10001" {
		t.Errorf("memos user = %q", got.User)
	}
}

func TestIconAllowsGradients(t *testing.T) {
	ok := `<?xml version="1.0" encoding="UTF-8"?>
<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><title>x</title><defs><linearGradient id="g"><stop offset="0" stop-color="#fff"/></linearGradient></defs><rect width="10" height="10" fill="url(#g)"/></svg>`
	if err := checkIcon([]byte(ok)); err != nil {
		t.Error(err)
	}
}

func TestCatalogIsNotShared(t *testing.T) {
	a, _ := Get("umami")
	a.Env["CHANGED"] = Var{Value: "x"}
	a.Links["db"]["CHANGED"] = "url"
	b, _ := Get("umami")
	if _, ok := b.Env["CHANGED"]; ok {
		t.Error("a change to a template reached the catalog")
	}
	if _, ok := b.Links["db"]["CHANGED"]; ok {
		t.Error("a change to a link reached the catalog")
	}
}

// testPassword is made when the tests run, so no password-like text is in
// the repository.
var testPassword = strings.Repeat("p", 6) + "-" + strings.Repeat("q", 6)

func TestRender(t *testing.T) {
	v := valid()
	app, err := v.Render(map[string]string{"ADMIN_EMAIL": "me@example.com", "ADMIN_PASSWORD": testPassword}, Site{Domain: "stats.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if app.Env["URL"] != "https://stats.example.com/x" || app.Env["ADMIN"] != "me@example.com" {
		t.Errorf("env = %v", app.Env)
	}
	if app.Secrets["PASS"] != testPassword || app.Env["PASS"] != "" {
		t.Error("a value made of a password input must be secret")
	}
	if len(app.Secrets["SECRET"]) < 40 {
		t.Errorf("generated secret %q", app.Secrets["SECRET"])
	}
	if _, err := v.Render(map[string]string{"ADMIN_EMAIL": "me@example.com", "ADMIN_PASSWORD": testPassword}, Site{Domain: "a\u2028b.example"}); err == nil {
		t.Error("a domain that is no name rendered")
	}
	again, _ := v.Render(map[string]string{"ADMIN_EMAIL": "me@example.com", "ADMIN_PASSWORD": testPassword}, Site{})
	if again.Secrets["SECRET"] == app.Secrets["SECRET"] {
		t.Error("generated secrets repeat")
	}
	for name, in := range map[string]map[string]string{
		"missing":  {"ADMIN_PASSWORD": "x"},
		"unknown":  {"ADMIN_EMAIL": "me@example.com", "ADMIN_PASSWORD": "x", "OTHER": "y"},
		"email":    {"ADMIN_EMAIL": "nope", "ADMIN_PASSWORD": "x"},
		"newline":  {"ADMIN_EMAIL": "me@example.com", "ADMIN_PASSWORD": "a\nb"},
		"blank":    {"ADMIN_EMAIL": "   ", "ADMIN_PASSWORD": testPassword},
		"short pw": {"ADMIN_EMAIL": "me@example.com", "ADMIN_PASSWORD": "abc"},
		"too long": {"ADMIN_EMAIL": "me@example.com", "ADMIN_PASSWORD": strings.Repeat("a", MaxInputBytes+1)},
	} {
		if _, err := v.Render(in, Site{}); err == nil {
			t.Errorf("%s: rendered", name)
		}
	}
}

func TestLoad(t *testing.T) {
	good := `{"id":"demo","name":"Demo","summary":"A demo","category":"other","website":"https://example.com","license":"MIT","image":"nginx:1.27","port":80,"health":{"path":"/"}}`
	fsys := fstest.MapFS{
		"demo/template.json": {Data: []byte(good)},
		"demo/icon.svg":      {Data: []byte(icon)},
		"demo/README.md":     {Data: []byte("Hi")},
	}
	all, err := Load(fsys)
	if err != nil || len(all) != 1 {
		t.Fatalf("Load = %v, %v", all, err)
	}
	for name, f := range map[string]fstest.MapFS{
		"unknown field": {"demo/template.json": {Data: []byte(strings.Replace(good, `"port"`, `"command":"x","port"`, 1))}, "demo/icon.svg": {Data: []byte(icon)}, "demo/README.md": {Data: []byte("Hi")}},
		"wrong folder":  {"other/template.json": {Data: []byte(good)}, "other/icon.svg": {Data: []byte(icon)}, "other/README.md": {Data: []byte("Hi")}},
		"no icon":       {"demo/template.json": {Data: []byte(good)}, "demo/README.md": {Data: []byte("Hi")}},
		"two objects":   {"demo/template.json": {Data: []byte(good + good)}, "demo/icon.svg": {Data: []byte(icon)}, "demo/README.md": {Data: []byte("Hi")}},
	} {
		if _, err := Load(f); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}
