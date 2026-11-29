package caddy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidAppUpstream(t *testing.T) {
	for s, want := range map[string]bool{
		"127.0.0.1:20000": true, "127.0.0.1:1024": true, "127.0.0.1:65535": true,
		"127.0.0.1:1023": false, "127.0.0.1:22": false, "10.0.0.1:20000": false, "localhost:20000": false,
		"[::1]:20000": false, "127.0.0.2:20000": false, "127.0.0.1:020000": false, "127.0.0.1:20000/x": false,
		"unix//run/x.sock": false, "": false, "127.0.0.1": false,
	} {
		if got := ValidAppUpstream(s); got != want {
			t.Errorf("%q: %v", s, got)
		}
	}
}

func TestBuildApp(t *testing.T) {
	opts := Options{AdminListen: "unix//x", StorageDir: "/x", TLSMode: TLSACME, HTTPPort: 80, HTTPSPort: 443}
	cfg, err := Build(opts, []Site{{Name: "acme", Domains: []string{"acme.example.com"}, Live: true, Root: "/srv/acme/current", App: &App{Upstream: "127.0.0.1:20001"}}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(cfg)
	got := string(b)
	for _, want := range []string{
		`"dial":"127.0.0.1:20001"`, `"handler":"request_body","max_size":104857600`,
		`"X-Real-Ip":["{http.request.remote.host}"]`, `"Forwarded"`, `"stream_close_delay":"1h"`,
		`"response_header_timeout":"5m"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, "file_server") || strings.Contains(got, "/srv/acme") {
		t.Error("an app site serves files")
	}
	if strings.Contains(got, "trusted_proxies") {
		t.Error("a client's forwarding headers would be trusted")
	}

	for _, up := range []string{"10.0.0.1:80", "127.0.0.1:22", "localhost:3000"} {
		if _, err := Build(opts, []Site{{Name: "acme", Domains: []string{"acme.example.com"}, Live: true, App: &App{Upstream: up}}}); err == nil {
			t.Errorf("%s accepted", up)
		}
	}
	// Not running: a page, no proxy.
	cfg, _ = Build(opts, []Site{{Name: "acme", Domains: []string{"acme.example.com"}, Live: true, App: &App{}}})
	b, _ = json.Marshal(cfg)
	if !strings.Contains(string(b), "not running") || strings.Contains(string(b), "reverse_proxy") {
		t.Errorf("not running: %s", b)
	}

	// Previews of apps need the panel to ask, and never pass the key on.
	p := []Preview{{Label: "abcdefghijklmnopqrstuvwxyz", Key: "s3cr3tk3ys3cr3tk3ys3cr3tk3y", App: &PreviewApp{Upstream: "127.0.0.1:20002"}}}
	opts.PreviewDomain, opts.PreviewPermission = "preview.example.net", "http://127.0.0.1:8600/x"
	if _, err := Build(opts, []Site{{Name: "acme", App: &App{}, Previews: p}}); err == nil {
		t.Error("an app preview without the panel's address")
	}
	opts.PanelUpstream = "127.0.0.1:8600"
	cfg, err = Build(opts, []Site{{Name: "acme", App: &App{}, Previews: p}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(cfg)
	for _, want := range []string{`"uri":"/api/previews/app/abcdefghijklmnopqrstuvwxyz"`, `"method":"GET"`, `"dial":"127.0.0.1:20002"`, `"X-Ownpanel-Preview-Key":["s3cr3tk3ys3cr3tk3ys3cr3tk3y"]`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("preview: missing %s", want)
		}
	}
}
