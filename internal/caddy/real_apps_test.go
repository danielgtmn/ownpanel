//go:build caddy

// Apps (#143) against a real Caddy: go test -tags caddy ./internal/caddy
package caddy

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// testApp records what reached it and echoes upgraded connections.
type testApp struct {
	mu   sync.Mutex
	last *http.Request
	body int
	hits int
}

func (a *testApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		rw.Flush()
		io.Copy(conn, rw) // echo
		return
	}
	n, _ := io.Copy(io.Discard, r.Body)
	a.mu.Lock()
	a.last, a.body = r.Clone(r.Context()), int(n)
	a.hits++
	a.mu.Unlock()
	fmt.Fprintf(w, "app %s %d", r.Method, n)
}

func (a *testApp) seen() (*http.Request, int, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.last, a.body, a.hits
}

func appServer(t *testing.T, h http.Handler) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, strings.TrimPrefix(srv.URL, "http://")
}

func send(t *testing.T, port int, method, host, path string, body io.Reader, headers map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), body)
	req.Host = host
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, host, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestRealCaddyApp(t *testing.T) {
	dir := t.TempDir()
	admin := startCaddy(t, dir)
	app := &testApp{}
	_, upstream := appServer(t, app)
	port := freePort(t)
	opts := Options{AdminListen: admin.Listen(), StorageDir: dir, TLSMode: TLSOff, HTTPPort: port, HTTPSPort: freePort(t)}
	sites := []Site{
		{Name: "acme", Domains: []string{"acme.test"}, Live: true, App: &App{Upstream: upstream}},
		{Name: "down", Domains: []string{"down.test"}, Live: true, App: &App{}},
		{Name: "empty", Domains: []string{"empty.test"}, App: &App{}},
	}
	loadConfig(t, admin, opts, sites)

	// Headers about the client come from the proxy only.
	code, body := send(t, port, "GET", "acme.test", "/x?y=1", nil, map[string]string{
		"X-Forwarded-For": "203.0.113.9", "X-Real-Ip": "203.0.113.9", "Forwarded": "for=203.0.113.9",
		"X-Forwarded-Host": "evil.test", "X-Forwarded-Proto": "https", "True-Client-Ip": "203.0.113.9",
		AppPreviewKeyHeader: "guess",
	})
	if code != 200 || body != "app GET 0" {
		t.Fatalf("GET: %d %q", code, body)
	}
	r, _, _ := app.seen()
	for h, want := range map[string]string{
		"X-Forwarded-For": "127.0.0.1", "X-Real-Ip": "127.0.0.1", "X-Forwarded-Host": "acme.test",
		"X-Forwarded-Proto": "http", "Forwarded": "", "True-Client-Ip": "", AppPreviewKeyHeader: "",
	} {
		if got := strings.Join(r.Header.Values(h), ","); got != want {
			t.Errorf("%s = %q, want %q", h, got, want)
		}
	}
	if r.Host != "acme.test" || r.URL.RequestURI() != "/x?y=1" {
		t.Errorf("host %q uri %q", r.Host, r.URL.RequestURI())
	}

	// A large body passes; one over the limit does not.
	code, body = send(t, port, "POST", "acme.test", "/up", bytes.NewReader(make([]byte, 20<<20)), nil)
	if code != 200 || body != fmt.Sprintf("app POST %d", 20<<20) {
		t.Fatalf("20 MB POST: %d %q", code, body)
	}
	code, _ = send(t, port, "POST", "acme.test", "/up", bytes.NewReader(make([]byte, AppMaxBody+1)), nil)
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over the limit: %d", code)
	}

	// A WebSocket, also across a config reload.
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: acme.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
	br := bufio.NewReader(conn)
	status, _ := br.ReadString('\n')
	if !strings.Contains(status, "101") {
		t.Fatalf("upgrade: %q", status)
	}
	for {
		l, err := br.ReadString('\n')
		if err != nil || l == "\r\n" {
			break
		}
	}
	echo := func(msg string) {
		t.Helper()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(conn, msg)
		buf := make([]byte, len(msg))
		if _, err := io.ReadFull(br, buf); err != nil || string(buf) != msg {
			t.Fatalf("echo %q: %q %v", msg, buf, err)
		}
	}
	echo("hello")
	sites[1].Domains = []string{"down.test", "down2.test"} // any change loads a new config
	loadConfig(t, admin, opts, sites)
	echo("after reload")

	code, body = send(t, port, "GET", "down.test", "/", nil, nil)
	if code != 502 || !strings.Contains(body, "not running") {
		t.Errorf("not running: %d %q", code, body)
	}
	code, _ = send(t, port, "GET", "empty.test", "/", nil, nil)
	if code != 503 {
		t.Errorf("no live version: %d", code)
	}
}

// testGate is the panel's preview check.
type testGate struct {
	mu     sync.Mutex
	open   bool
	method string
	body   int
	path   string
	key    string
	up     string
	cookie string
	hits   int
}

func (g *testGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n, _ := io.Copy(io.Discard, r.Body)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.method, g.body, g.path, g.key, g.cookie = r.Method, int(n), r.URL.Path, r.Header.Get(AppPreviewKeyHeader), r.Header.Get("Cookie")
	g.up = r.Header.Get(AppPreviewUpstreamHeader)
	g.hits++
	if !g.open {
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(503)
		io.WriteString(w, "starting")
		return
	}
	w.WriteHeader(204)
}

func TestRealCaddyAppPreview(t *testing.T) {
	dir := t.TempDir()
	admin := startCaddy(t, dir)
	app := &testApp{}
	_, upstream := appServer(t, app)
	gate := &testGate{}
	_, panel := appServer(t, gate)
	port := freePort(t)
	opts := Options{AdminListen: admin.Listen(), StorageDir: dir, TLSMode: TLSOff, HTTPPort: port, HTTPSPort: freePort(t),
		PanelUpstream: panel, PreviewDomain: testPreviewDomain}
	sites := []Site{{Name: "acme", Domains: []string{"acme.test"}, App: &App{},
		Previews: []Preview{{Label: testLabel, Key: testKey, App: &PreviewApp{Upstream: upstream}}}}}
	loadConfig(t, admin, opts, sites)
	host := testLabel + "." + testPreviewDomain
	cookie := map[string]string{"Cookie": previewCookie + "=" + testKey}

	// Without the key nothing reaches the panel or the app.
	if code, _ := send(t, port, "GET", host, "/", nil, nil); code != 403 {
		t.Fatalf("without key: %d", code)
	}
	// Closed: the panel's answer is what the client gets.
	code, body := send(t, port, "POST", host, "/form", bytes.NewReader(make([]byte, 1<<20)), cookie)
	if code != 503 || body != "starting" {
		t.Fatalf("closed: %d %q", code, body)
	}
	if _, _, hits := app.seen(); hits != 0 {
		t.Fatal("the app was reached while the panel said no")
	}
	gate.mu.Lock()
	if gate.up != upstream {
		t.Errorf("gate was told the address %q, the config has %q", gate.up, upstream)
	}
	if gate.method != "GET" || gate.body != 0 || gate.path != AppPreviewPath+testLabel || gate.key != testKey || gate.cookie != "" {
		t.Errorf("gate saw %s %s body %d key %q cookie %q", gate.method, gate.path, gate.body, gate.key, gate.cookie)
	}
	gate.open = true
	gate.mu.Unlock()
	// Open: the request goes on, with its method and body.
	code, body = send(t, port, "POST", host, "/form", bytes.NewReader(make([]byte, 5<<20)), cookie)
	if code != 200 || body != fmt.Sprintf("app POST %d", 5<<20) {
		t.Fatalf("open: %d %q", code, body)
	}
	r, _, _ := app.seen()
	if r.Header.Get(AppPreviewKeyHeader) != "" || r.Header.Get(AppPreviewUpstreamHeader) != "" {
		t.Error("the preview's headers reached the app")
	}
	// Only the preview's cookie is taken out of the app's cookies.
	for sent, want := range map[string]string{
		"a=1; " + previewCookie + "=" + testKey + "; b=2": "a=1; b=2",
		previewCookie + "=" + testKey + "; b=2":           "b=2",
		"a=1; " + previewCookie + "=" + testKey:           "a=1",
	} {
		send(t, port, "GET", host, "/", nil, map[string]string{"Cookie": sent})
		r, _, _ := app.seen()
		if got := r.Header.Get("Cookie"); got != want {
			t.Errorf("cookie %q reached the app as %q, want %q", sent, got, want)
		}
	}
	gate.mu.Lock()
	if gate.body != 0 {
		t.Errorf("the gate got %d bytes of body", gate.body)
	}
	gate.mu.Unlock()
}
