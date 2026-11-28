package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/deploy"
	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// Without an app service the status says so; only administrators see it.
func TestAppStatusRoute(t *testing.T) {
	e := newEnv(t)
	rec := e.as("GET", "/api/apps/status", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"reason":"not_configured"`) || !strings.Contains(rec.Body.String(), `"available":false`) {
		t.Fatalf("status: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do(req{method: "GET", path: "/api/apps/status"}); rec.Code != 401 {
		t.Errorf("without a session: %d", rec.Code)
	}
}

// fakeAppSocket speaks the app service's socket protocol for one app.
type fakeAppSocket struct {
	mu    sync.Mutex
	in    apps.Instance
	lines chan string
	calls []string
}

func (f *fakeAppSocket) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(apps.Status{Available: true})
	})
	mux.HandleFunc("GET /apps", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		json.NewEncoder(w).Encode([]apps.Instance{f.in})
	})
	one := "/apps/{app}/{version}"
	known := func(w http.ResponseWriter, r *http.Request) bool {
		if r.PathValue("app") != f.in.App || r.PathValue("version") != f.in.Version {
			http.Error(w, "there is no such version", 404)
			return false
		}
		return true
	}
	state := func(s, desired string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !known(w, r) {
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.calls = append(f.calls, r.URL.Path)
			f.in.State, f.in.Desired = s, desired
			json.NewEncoder(w).Encode(f.in)
		}
	}
	mux.HandleFunc("POST "+one+"/stop", state(apps.StateStopped, apps.DesiredStopped))
	mux.HandleFunc("POST "+one+"/start", state(apps.StateRunning, apps.DesiredRunning))
	mux.HandleFunc("GET "+one+"/log", func(w http.ResponseWriter, r *http.Request) {
		if known(w, r) {
			w.Write([]byte("2026-11-28T12:00:00Z hello\n2026-11-28T12:00:01Z \x1b[31mred\n"))
		}
	})
	mux.HandleFunc("GET "+one+"/log/follow", func(w http.ResponseWriter, r *http.Request) {
		if !known(w, r) {
			return
		}
		w.Write([]byte("2026-11-28T12:00:00Z hello\n"))
		w.(http.Flusher).Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case l, ok := <-f.lines:
				if !ok {
					return
				}
				w.Write([]byte(l + "\n"))
				w.(http.Flusher).Flush()
			}
		}
	})
	return mux
}

// newAppEnv is newEnv with an app service on a socket that runs the app of
// the site "shop", owned by the member "bob".
func newAppEnv(t *testing.T) (*env, *fakeAppSocket, string) {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "apps")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeAppSocket{in: apps.Instance{App: "shop", Version: "v1", State: apps.StateRunning, Desired: apps.DesiredRunning,
		Limits: apps.DefaultLimits, Usage: &apps.Usage{MemoryBytes: 64 << 20, CPUMillis: 120, Processes: 9, At: "2026-11-28T12:00:05Z"}},
		lines: make(chan string, 10)}
	srv := httptest.NewUnstartedServer(fake.handler())
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "ownpanel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc, err := panel.New(panel.Config{
		Store:         st,
		Deploys:       &deploy.Manager{Base: filepath.Join(dir, "sites")},
		Web:           nopWeb{},
		Caddy:         caddy.Options{AdminListen: "127.0.0.1:2019", TLSMode: caddy.TLSOff, HTTPPort: 8080, HTTPSPort: 8443},
		SetupCodeFile: filepath.Join(dir, "setup-code"),
		Apps:          apps.NewClient(sock),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureSetupCode(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, h: (&Server{Panel: svc}).Handler(), svc: svc, st: st, code: filepath.Join(dir, "setup-code")}
	e.cookie = e.setup("root", "root-password-1")
	if rec := e.as("POST", "/api/users", `{"name": "bob", "password": "bob-password-12", "role": "member"}`); rec.Code != 201 {
		t.Fatalf("user: %d %s", rec.Code, rec.Body)
	}
	bob := e.login("bob", "bob-password-12")
	for _, s := range []struct{ cookie, name string }{{bob, "shop"}, {bob, "blog"}, {e.cookie, "admin-site"}} {
		if rec := e.do(req{method: "PUT", path: "/api/sites/" + s.name, body: `{"domains": []}`, cookie: s.cookie, csrf: true}); rec.Code >= 300 {
			t.Fatalf("site %s: %d %s", s.name, rec.Code, rec.Body)
		}
	}
	return e, fake, bob
}

func TestSiteAppRoutes(t *testing.T) {
	e, fake, bob := newAppEnv(t)
	as := func(cookie, method, path, body string) *httptest.ResponseRecorder {
		return e.do(req{method: method, path: path, body: body, cookie: cookie, csrf: true})
	}

	rec := as(bob, "GET", "/api/sites/shop/app", "")
	if rec.Code != 200 {
		t.Fatalf("status: %d %s", rec.Code, rec.Body)
	}
	var app panel.SiteApp
	json.Unmarshal(rec.Body.Bytes(), &app)
	if len(app.Versions) != 1 || app.Versions[0].State != "running" || app.Versions[0].Usage == nil || app.Versions[0].Usage.CPUMillis != 120 {
		t.Errorf("status: %s", rec.Body)
	}
	// A static site, someone else's site and nobody: 404 and 401.
	for _, c := range []struct {
		cookie, path string
		code         int
	}{{bob, "/api/sites/blog/app", 404}, {bob, "/api/sites/admin-site/app", 404}, {bob, "/api/sites/missing/app/log", 404},
		{"", "/api/sites/shop/app", 401}, {bob, "/api/apps", 403}} {
		if rec := as(c.cookie, "GET", c.path, ""); rec.Code != c.code {
			t.Errorf("%s: %d %s", c.path, rec.Code, rec.Body)
		}
	}

	rec = as(bob, "GET", "/api/sites/shop/app/log?bytes=1000", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `{"time":"2026-11-28T12:00:01Z","text":"red"}`) {
		t.Errorf("log: %d %s", rec.Code, rec.Body)
	}
	if rec := as(bob, "GET", "/api/sites/shop/app/log?bytes=x", ""); rec.Code != 400 {
		t.Errorf("bad bytes: %d", rec.Code)
	}
	if rec := as(bob, "GET", "/api/sites/shop/app/log?version=v9", ""); rec.Code != 404 {
		t.Errorf("unknown version: %d", rec.Code)
	}

	if rec := as(bob, "POST", "/api/sites/shop/app/stop", "not json"); rec.Code != 400 {
		t.Errorf("bad body: %d", rec.Code)
	}
	if rec := as(bob, "POST", "/api/sites/shop/app/stop", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"stopped"`) {
		t.Errorf("stop: %d %s", rec.Code, rec.Body)
	}
	if rec := as(bob, "POST", "/api/sites/shop/app/restart", `{"version": "v1"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"running"`) {
		t.Errorf("restart: %d %s", rec.Code, rec.Body)
	}
	if rec := as(bob, "POST", "/api/sites/admin-site/app/restart", ""); rec.Code != 404 {
		t.Errorf("restart of someone else's site: %d", rec.Code)
	}
	if strings.Join(fake.calls, ",") != "/apps/shop/v1/stop,/apps/shop/v1/start" {
		t.Errorf("calls: %v", fake.calls)
	}

	rec = as(e.cookie, "GET", "/api/apps", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"site":"shop","owner":"bob","known":true`) {
		t.Errorf("overview: %d %s", rec.Code, rec.Body)
	}
}

// The live log arrives as server-sent events through a real HTTP server.
func TestSiteAppLiveLog(t *testing.T) {
	e, fake, bob := newAppEnv(t)
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	get := func(path string) *http.Response {
		r, _ := http.NewRequest("GET", srv.URL+path, nil)
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: bob})
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if resp := get("/api/sites/blog/app/log/live"); resp.StatusCode != 404 {
		t.Errorf("static site: %d", resp.StatusCode)
	}
	resp := get("/api/sites/shop/app/log/live")
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("live: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	events := make(chan string, 10)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		var ev string
		for sc.Scan() {
			l := sc.Text()
			switch {
			case strings.HasPrefix(l, "event: "):
				ev = strings.TrimPrefix(l, "event: ")
			case strings.HasPrefix(l, "data: "):
				events <- ev + " " + strings.TrimPrefix(l, "data: ")
			}
		}
		close(events)
	}()
	next := func() string {
		select {
		case ev := <-events:
			return ev
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
		}
		return ""
	}
	if ev := next(); ev != `version "v1"` {
		t.Errorf("first: %q", ev)
	}
	if ev := next(); ev != `line {"time":"2026-11-28T12:00:00Z","text":"hello"}` {
		t.Errorf("tail: %q", ev)
	}
	fake.lines <- "2026-11-28T12:00:02Z new \x1b]0;title\x07line"
	if ev := next(); ev != `line {"time":"2026-11-28T12:00:02Z","text":"new line"}` {
		t.Errorf("live: %q", ev)
	}
	close(fake.lines)
	if ev := next(); ev != `end ""` {
		t.Errorf("end: %q", ev)
	}
}

// A live log whose reader went away frees its place (review nit): after
// more readers than one person may have at once came and went, a new one
// still gets in.
func TestSiteAppLiveLogFreesItsPlace(t *testing.T) {
	e, _, bob := newAppEnv(t)
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	open := func() (int, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		r, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/sites/shop/app/log/live", nil)
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: bob})
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if resp.StatusCode == 200 {
			// Wait for the first event: the place is taken.
			bufio.NewReader(resp.Body).ReadString('\n')
		}
		return resp.StatusCode, func() { cancel(); resp.Body.Close() }
	}
	for i := range panel.MaxAppLogStreamsPerUser + 4 {
		deadline := time.Now().Add(5 * time.Second)
		for {
			code, closeIt := open()
			closeIt()
			if code == 200 {
				break
			}
			if code != 429 || time.Now().After(deadline) {
				t.Fatalf("reader %d: %d", i, code)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	// And all places are free again: as many as allowed at once.
	var closers []context.CancelFunc
	defer func() {
		for _, c := range closers {
			c()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(closers) < panel.MaxAppLogStreamsPerUser {
		code, c := open()
		if code == 200 {
			closers = append(closers, c)
			continue
		}
		c()
		if time.Now().After(deadline) {
			t.Fatalf("only %d live logs at once after the others closed (%d)", len(closers), code)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
