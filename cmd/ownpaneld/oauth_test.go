package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/danielgtmn/ownpanel/internal/api"
	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/deploy"
	"github.com/danielgtmn/ownpanel/internal/mcp"
	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/ownpanel/internal/webui"
)

// oauthPanel is the panel behind its domain (Host panel.test, https) with
// the first admin signed in.
type oauthPanel struct {
	t       *testing.T
	h       http.Handler
	svc     *panel.Service
	session string
}

func newOAuthPanel(t *testing.T, domain string) *oauthPanel {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "ownpanel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc, err := panel.New(panel.Config{Store: st, Deploys: &deploy.Manager{Base: dir}, Web: noWebServer{}, ClientIP: api.ClientIP,
		Caddy:         caddy.Options{TLSMode: caddy.TLSInternal, HTTPPort: 80, HTTPSPort: 443, PanelDomain: domain, PanelUpstream: "127.0.0.1:8600"},
		SetupCodeFile: filepath.Join(dir, "setup-code")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureSetupCode(context.Background()); err != nil {
		t.Fatal(err)
	}
	code, _ := os.ReadFile(filepath.Join(dir, "setup-code"))
	_, session, err := svc.Setup(context.Background(), string(code), panel.Credentials{Name: "root", Password: "root-password-1"})
	if err != nil {
		t.Fatal(err)
	}
	a := &api.Server{Panel: svc}
	app := fstest.MapFS{"index.html": {Data: []byte("<title>app</title>")}}
	h := compose(a.Handler(), webui.Handler(app), mcp.Handler(svc, "test", mcp.WithPanelDomain(domain)), a.WellKnownHandler())
	return &oauthPanel{t: t, h: h, svc: svc, session: session}
}

type oreq struct {
	method, path, body, contentType string
	session                         bool
	csrf                            bool
	bearer                          string
	from                            string // the client's address, as the local web server forwards it
}

func (p *oauthPanel) do(r oreq) *httptest.ResponseRecorder {
	p.t.Helper()
	if r.method == "" {
		r.method = "GET"
	}
	req := httptest.NewRequest(r.method, "https://panel.test"+r.path, strings.NewReader(r.body))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("X-Forwarded-Proto", "https")
	if r.from != "" {
		req.Header.Set("X-Forwarded-For", r.from)
	}
	if r.contentType != "" {
		req.Header.Set("Content-Type", r.contentType)
	}
	if r.session {
		req.AddCookie(&http.Cookie{Name: api.SecureSessionCookie, Value: p.session})
	}
	if r.csrf {
		req.Header.Set(api.CSRFHeader, "1")
	}
	if r.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+r.bearer)
	}
	if r.path == "/mcp" {
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	}
	rec := httptest.NewRecorder()
	p.h.ServeHTTP(rec, req)
	return rec
}

func jsonOf(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %d %q: %v", rec.Code, rec.Body, err)
	}
	return m
}

func queryOf(t *testing.T, location, key string) string {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get(key)
}

const listSites = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_sites","arguments":{}}}`

// A program connects the way MCP clients do: from the 401 of the MCP
// endpoint to a token, with the person signing in and agreeing.
func TestOAuthForMCP(t *testing.T) {
	p := newOAuthPanel(t, "panel.test")
	const resource = "https://panel.test/mcp"

	// 1. Without a token: the challenge points to the resource's metadata.
	rec := p.do(oreq{method: "POST", path: "/mcp", body: listSites, contentType: "application/json"})
	if rec.Code != 401 || !strings.Contains(rec.Header().Get("WWW-Authenticate"),
		`resource_metadata="https://panel.test/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("challenge: %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
	// 2. The documents.
	for _, path := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"} {
		rec = p.do(oreq{path: path})
		m := jsonOf(t, rec)
		if rec.Code != 200 || m["resource"] != resource || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("%s: %d %v", path, rec.Code, m)
		}
	}
	rec = p.do(oreq{path: "/.well-known/oauth-authorization-server"})
	if m := jsonOf(t, rec); m["issuer"] != "https://panel.test" || m["registration_endpoint"] != "https://panel.test/api/auth/oauth2/register" {
		t.Fatalf("metadata: %v", m)
	}
	// 3. The program registers itself.
	rec = p.do(oreq{method: "POST", path: "/api/auth/oauth2/register", contentType: "application/json",
		body: `{"client_name":"Tool","redirect_uris":["http://127.0.0.1:9999/cb"],"token_endpoint_auth_method":"none"}`})
	clientID, _ := jsonOf(t, rec)["client_id"].(string)
	if rec.Code != 201 || clientID == "" {
		t.Fatalf("register: %d %s", rec.Code, rec.Body)
	}
	// 4. Authorize: not signed in, then signed in.
	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:9999/cb"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"scope": {panel.OAuthScope}, "resource": {resource}, "state": {"s1"}}
	authorize := "/api/auth/oauth2/authorize?" + q.Encode()
	rec = p.do(oreq{path: authorize})
	returnTo := queryOf(t, rec.Header().Get("Location"), "return_to")
	if rec.Code != 302 || returnTo != authorize {
		t.Fatalf("not signed in: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = p.do(oreq{path: returnTo, session: true})
	loc := rec.Header().Get("Location")
	if rec.Code != 302 || !strings.HasPrefix(loc, "/oauth/consent?") {
		t.Fatalf("signed in: %d %q", rec.Code, loc)
	}
	id := queryOf(t, loc, "request")
	// 5. The consent page: only for the person, with the request header.
	if rec := p.do(oreq{path: "/api/auth/oauth2/request?id=" + id}); rec.Code != 401 {
		t.Fatalf("request without session: %d", rec.Code)
	}
	rec = p.do(oreq{path: "/api/auth/oauth2/request?id=" + id, session: true})
	if m := jsonOf(t, rec); rec.Code != 200 || m["redirect_uri"] != "http://127.0.0.1:9999/cb" {
		t.Fatalf("request: %d %v", rec.Code, m)
	}
	consent := `{"request":"` + id + `","accept":true}`
	if rec := p.do(oreq{method: "POST", path: "/api/auth/oauth2/consent", body: consent, session: true}); rec.Code != 403 {
		t.Fatalf("consent without request header: %d", rec.Code)
	}
	rec = p.do(oreq{method: "POST", path: "/api/auth/oauth2/consent", body: consent, session: true, csrf: true})
	to, _ := jsonOf(t, rec)["redirect_to"].(string)
	code := queryOf(t, to, "code")
	if rec.Code != 200 || code == "" || queryOf(t, to, "state") != "s1" {
		t.Fatalf("consent: %d %s", rec.Code, rec.Body)
	}
	// 6. The token, for the MCP endpoint.
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
		"redirect_uri": {"http://127.0.0.1:9999/cb"}, "code_verifier": {verifier}, "resource": {resource}}
	rec = p.do(oreq{method: "POST", path: "/api/auth/oauth2/token", body: form.Encode(), contentType: "application/x-www-form-urlencoded"})
	access, _ := jsonOf(t, rec)["access_token"].(string)
	if rec.Code != 200 || access == "" {
		t.Fatalf("token: %d %s", rec.Code, rec.Body)
	}
	// 7. MCP with it, acting as the person.
	rec = p.do(oreq{method: "POST", path: "/mcp", body: listSites, contentType: "application/json", bearer: access})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"sites"`) {
		t.Fatalf("mcp with the token: %d %s", rec.Code, rec.Body)
	}
	rec = p.do(oreq{method: "POST", path: "/mcp", contentType: "application/json", bearer: access,
		body: `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"create_site","arguments":{"name":"blog","domains":["blog.test"]}}}`})
	if rec.Code != 200 || strings.Contains(rec.Body.String(), `"isError":true`) {
		t.Fatalf("change through the program: %d %s", rec.Code, rec.Body)
	}
	actor, _ := p.svc.SessionActor(context.Background(), p.session)
	log, err := p.svc.Activities(context.Background(), actor, 5)
	if err != nil || log[0].Action != "site.create" || log[0].Actor != "root via program Tool" {
		t.Fatalf("activity: %+v %v", log, err)
	}
	// The panel's own tokens keep working.
	tok, err := p.svc.CreateToken(context.Background(), actor, "ci", "read", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rec := p.do(oreq{method: "POST", path: "/mcp", body: listSites, contentType: "application/json", bearer: tok.Secret}); rec.Code != 200 {
		t.Fatalf("panel token: %d %s", rec.Code, rec.Body)
	}
	if rec := p.do(oreq{method: "POST", path: "/mcp", body: listSites, contentType: "application/json", bearer: "op_wrong"}); rec.Code != 401 {
		t.Fatalf("wrong panel token: %d", rec.Code)
	}
	// An upload link the program made works only while it is connected.
	rec = p.do(oreq{method: "POST", path: "/mcp", contentType: "application/json", bearer: access,
		body: `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"create_upload_link","arguments":{"site":"blog"}}}`})
	var linkOut struct {
		Result struct {
			StructuredContent struct {
				URL string `json:"url"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &linkOut); err != nil || linkOut.Result.StructuredContent.URL == "" {
		t.Fatalf("upload link: %d %s", rec.Code, rec.Body)
	}
	link, _ := url.Parse(linkOut.Result.StructuredContent.URL)

	// 8. The person sees the program and takes its access back.
	rec = p.do(oreq{path: "/api/auth/oauth2/consents", session: true})
	if !strings.Contains(rec.Body.String(), `"client_name":"Tool"`) {
		t.Fatalf("consents: %d %s", rec.Code, rec.Body)
	}
	rec = p.do(oreq{method: "POST", path: "/api/auth/oauth2/consents/revoke", body: `{"client_id":"` + clientID + `"}`, session: true, csrf: true})
	if rec.Code != 204 {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body)
	}
	rec = p.do(oreq{method: "POST", path: "/mcp", body: listSites, contentType: "application/json", bearer: access})
	if rec.Code != 401 || !strings.Contains(rec.Header().Get("WWW-Authenticate"), `error="invalid_token"`) {
		t.Fatalf("after revoke: %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
	if rec := p.do(oreq{method: "POST", path: link.Path, body: "not an archive", contentType: "application/octet-stream"}); rec.Code != 404 {
		t.Fatalf("upload link after revoke: %d %s", rec.Code, rec.Body)
	}
	// Access tokens of the program are not panel tokens anywhere else.
	if rec := p.do(oreq{path: "/api/sites", bearer: access}); rec.Code != 401 {
		t.Fatalf("program token on the API: %d", rec.Code)
	}
}

// Without a panel domain there is no OAuth: nothing to find, and MCP
// answers as before.
func TestOAuthOffWithoutPanelDomain(t *testing.T) {
	p := newOAuthPanel(t, "")
	for _, path := range []string{"/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource/mcp"} {
		if rec := p.do(oreq{path: path}); rec.Code != 404 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	if rec := p.do(oreq{method: "POST", path: "/api/auth/oauth2/token", body: "grant_type=x", contentType: "application/x-www-form-urlencoded"}); rec.Code != 404 {
		t.Fatalf("token endpoint: %d", rec.Code)
	}
	if rec := p.do(oreq{path: "/api/auth/oauth2/consents", session: true}); rec.Code != 404 {
		t.Fatalf("consents: %d %s", rec.Code, rec.Body)
	}
	rec := p.do(oreq{method: "POST", path: "/mcp", body: listSites, contentType: "application/json"})
	if rec.Code != 401 || rec.Header().Get("WWW-Authenticate") != `Bearer realm="ownpanel"` {
		t.Fatalf("mcp without a token: %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
}

// Another person can neither see nor answer someone's request; programs
// registering themselves are limited per client, not for everyone behind
// the local web server; a removed person's program stops.
func TestOAuthBoundaries(t *testing.T) {
	p := newOAuthPanel(t, "panel.test")
	ctx := context.Background()
	admin, _ := p.svc.SessionActor(ctx, p.session)
	if _, err := p.svc.CreateUser(ctx, admin, panel.NewUser{Name: "bob", Password: "bob-password-1", Role: "member"}); err != nil {
		t.Fatal(err)
	}
	_, bobSession, err := p.svc.Login(ctx, panel.Credentials{Name: "bob", Password: "bob-password-1"})
	if err != nil {
		t.Fatal(err)
	}

	// Registering: 20 an hour per client address.
	register := func(from string) int {
		return p.do(oreq{method: "POST", path: "/api/auth/oauth2/register", contentType: "application/json", from: from,
			body: `{"client_name":"Tool","redirect_uris":["http://127.0.0.1:9999/cb"],"token_endpoint_auth_method":"none"}`}).Code
	}
	codes := map[int]int{}
	for range 25 {
		codes[register("203.0.113.7")]++
	}
	if codes[201] == 0 || codes[429] == 0 {
		t.Fatalf("one address: %v", codes)
	}
	if c := register("198.51.100.9"); c != 201 {
		t.Fatalf("another address is not limited by the first: %d", c)
	}

	// root's request for a program.
	rec := p.do(oreq{method: "POST", path: "/api/auth/oauth2/register", contentType: "application/json", from: "198.51.100.10",
		body: `{"client_name":"Tool","redirect_uris":["http://127.0.0.1:9999/cb"],"token_endpoint_auth_method":"none"}`})
	clientID, _ := jsonOf(t, rec)["client_id"].(string)
	verifier := strings.Repeat("w", 50)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:9999/cb"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"resource": {"https://panel.test/mcp"}}
	rec = p.do(oreq{path: "/api/auth/oauth2/authorize?" + q.Encode(), session: true})
	id := queryOf(t, rec.Header().Get("Location"), "request")
	if id == "" {
		t.Fatalf("authorize: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	bob := &oauthPanel{t: t, h: p.h, svc: p.svc, session: bobSession}
	if rec := bob.do(oreq{path: "/api/auth/oauth2/request?id=" + id, session: true}); rec.Code != 404 {
		t.Fatalf("bob reads root's request: %d %s", rec.Code, rec.Body)
	}
	if rec := bob.do(oreq{method: "POST", path: "/api/auth/oauth2/consent", body: `{"request":"` + id + `","accept":true}`, session: true, csrf: true}); rec.Code != 404 {
		t.Fatalf("bob answers root's request: %d %s", rec.Code, rec.Body)
	}
	// A cookie under sesam's own name does not count as a sign-in.
	req := httptest.NewRequest("GET", "https://panel.test/api/auth/oauth2/authorize?"+q.Encode(), nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.AddCookie(&http.Cookie{Name: "__Host-sesam_session", Value: p.session})
	req.AddCookie(&http.Cookie{Name: "sesam_session", Value: p.session})
	rr := httptest.NewRecorder()
	p.h.ServeHTTP(rr, req)
	if !strings.HasPrefix(rr.Header().Get("Location"), "/?return_to=") {
		t.Fatalf("sesam's cookie counted: %d %q", rr.Code, rr.Header().Get("Location"))
	}

	// bob connects a program, then is removed: the program stops.
	rec = bob.do(oreq{path: "/api/auth/oauth2/authorize?" + q.Encode(), session: true})
	id = queryOf(t, rec.Header().Get("Location"), "request")
	rec = bob.do(oreq{method: "POST", path: "/api/auth/oauth2/consent", body: `{"request":"` + id + `","accept":true}`, session: true, csrf: true})
	to, _ := jsonOf(t, rec)["redirect_to"].(string)
	form := url.Values{"grant_type": {"authorization_code"}, "code": {queryOf(t, to, "code")}, "client_id": {clientID},
		"redirect_uri": {"http://127.0.0.1:9999/cb"}, "code_verifier": {verifier}, "resource": {"https://panel.test/mcp"}}
	rec = p.do(oreq{method: "POST", path: "/api/auth/oauth2/token", body: form.Encode(), contentType: "application/x-www-form-urlencoded"})
	access, _ := jsonOf(t, rec)["access_token"].(string)
	if rec := p.do(oreq{method: "POST", path: "/mcp", body: listSites, contentType: "application/json", bearer: access}); rec.Code != 200 {
		t.Fatalf("bob's program: %d %s", rec.Code, rec.Body)
	}
	users, _ := p.svc.Users(ctx, admin)
	for _, u := range users {
		if u.Name == "bob" {
			if err := p.svc.DeleteUser(ctx, admin, u.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if rec := p.do(oreq{method: "POST", path: "/mcp", body: listSites, contentType: "application/json", bearer: access}); rec.Code != 401 {
		t.Fatalf("program of a removed person: %d %s", rec.Code, rec.Body)
	}
}
