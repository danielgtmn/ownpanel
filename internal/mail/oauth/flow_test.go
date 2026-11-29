package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/danielgtmn/ownpanel/internal/mail/account"
	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
	"github.com/danielgtmn/ownpanel/internal/mail/mcpd"
	"github.com/danielgtmn/ownpanel/internal/mail/oauth"
	"github.com/danielgtmn/ownpanel/internal/mail/server"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
	"github.com/danielgtmn/ownpanel/internal/mail/web"
)

const (
	host     = "mail.example.net"
	address  = "alice@example.org"
	password = "alice-password-1"
	resource = "https://" + host + "/mcp"
	redirect = "https://app.example.com/callback"
)

var idAlice = mailtest.ID('a')

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type env struct {
	t      *testing.T
	srv    *server.Server
	oa     *oauth.Server
	cfg    *config.Config
	clk    *clock
	http   *httptest.Server
	client *http.Client
	cookie string
}

// hostTransport sends every request to the test server as the mail host,
// from a fixed client address (as Caddy reports it).
type hostTransport struct{ ip string }

func (h hostTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = host
	r.Header.Set("X-Forwarded-For", h.ip)
	return http.DefaultTransport.RoundTrip(r)
}

func newEnv(t *testing.T, opts ...func(*oauth.Options)) *env {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := server.New(server.Options{DataDir: t.TempDir(), Logger: log, FreeBytes: func() (int64, error) { return 10 << 30, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Store().Close() })
	cfg := &config.Config{
		Hostname:     host,
		Certificates: []config.Certificate{mailtest.Cert(t, host, false)},
		Domains:      []config.Domain{{Name: "example.org"}},
		Mailboxes: []config.Mailbox{
			{StorageID: idAlice, Address: address, PasswordHash: mailtest.CheapHash(password), Revision: 1},
			{StorageID: mailtest.ID('c'), Address: "team@example.org", Kind: config.KindShared},
		},
	}
	if err := srv.Load(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Now()}
	o := oauth.Options{Backend: srv, Logger: log, Now: clk.now}
	for _, f := range opts {
		f(&o)
	}
	oa := oauth.New(o)
	acct := account.New(account.Options{Backend: srv, Logger: log, Now: clk.now, OAuth: oa})
	mcp := mcpd.Handler(mcpd.Options{Backend: srv, Logger: log, Version: "test", OAuth: oa, Now: clk.now})
	hs := httptest.NewServer(web.Handler(web.Options{Account: acct, MCP: mcp, OAuth: oa}))
	t.Cleanup(hs.Close)
	e := &env{t: t, srv: srv, oa: oa, cfg: cfg, clk: clk, http: hs,
		client: &http.Client{Transport: hostTransport{"192.0.2.10"}, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}}
	return e
}

func (e *env) do(method, path, contentType, body string, header map[string]string) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.http.URL+path, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// account calls the self-service API with the session.
func (e *env) account(method, path, body string) (int, string) {
	e.t.Helper()
	h := map[string]string{"Cookie": account.CookieName + "=" + e.cookie}
	if method != "GET" {
		h[account.CSRFHeader] = "1"
		h["Origin"] = "https://" + host
		h["Sec-Fetch-Site"] = "same-origin"
	}
	ct := ""
	if body != "" {
		ct = "application/json"
	}
	resp, b := e.do(method, path, ct, body, h)
	return resp.StatusCode, b
}

func (e *env) signIn() {
	e.t.Helper()
	b, _ := json.Marshal(map[string]string{"address": address, "password": password})
	resp, body := e.do("POST", "/account/api/session", "application/json", string(b),
		map[string]string{account.CSRFHeader: "1", "Origin": "https://" + host, "Sec-Fetch-Site": "same-origin"})
	if resp.StatusCode != 200 {
		e.t.Fatalf("sign in: %d %s", resp.StatusCode, body)
	}
	for _, c := range resp.Cookies() {
		if c.Name == account.CookieName {
			e.cookie = c.Value
		}
	}
}

// registerClient registers a program (RFC 7591) and returns its id.
func (e *env) registerClient(name string) string {
	e.t.Helper()
	b, _ := json.Marshal(map[string]any{"redirect_uris": []string{redirect, "http://127.0.0.1/cb"}, "client_name": name,
		"token_endpoint_auth_method": "none"})
	resp, body := e.do("POST", oauth.RegisterPath, "application/json", string(b), nil)
	if resp.StatusCode != 201 {
		e.t.Fatalf("register: %d %s", resp.StatusCode, body)
	}
	var out struct {
		ClientID string `json:"client_id"`
	}
	json.Unmarshal([]byte(body), &out)
	return out.ClientID
}

type pkce struct{ verifier, challenge string }

func newPKCE(seed string) pkce {
	v := strings.Repeat(seed, 64)[:64]
	sum := sha256.Sum256([]byte(v))
	return pkce{v, base64.RawURLEncoding.EncodeToString(sum[:])}
}

func authorizeURL(clientID string, p pkce, extra url.Values) string {
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect}, "state": {"st8"},
		"code_challenge": {p.challenge}, "code_challenge_method": {"S256"}, "resource": {resource}, "scope": {"anything"}}
	for k, v := range extra {
		if v == nil {
			q.Del(k)
		} else {
			q[k] = v
		}
	}
	return oauth.AuthorizePath + "?" + q.Encode()
}

// authorize starts a flow and returns the request id of the consent page.
func (e *env) authorize(clientID string, p pkce) string {
	e.t.Helper()
	resp, body := e.do("GET", authorizeURL(clientID, p, nil), "", "", nil)
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/?connect=") {
		e.t.Fatalf("authorize: %d %s %s", resp.StatusCode, loc, body)
	}
	return strings.TrimPrefix(loc, "/?connect=")
}

// consent accepts with rights and returns the code from the redirect.
func (e *env) consent(request string, rights ...string) string {
	e.t.Helper()
	b, _ := json.Marshal(map[string]any{"accept": true, "rights": rights})
	code, body := e.account("POST", "/account/api/connect/"+request, string(b))
	if code != 200 {
		e.t.Fatalf("consent: %d %s", code, body)
	}
	var out struct {
		RedirectTo string `json:"redirect_to"`
	}
	json.Unmarshal([]byte(body), &out)
	u, _ := url.Parse(out.RedirectTo)
	if !strings.HasPrefix(out.RedirectTo, redirect+"?") || u.Query().Get("state") != "st8" || u.Query().Get("iss") != "https://"+host {
		e.t.Fatalf("redirect %s", out.RedirectTo)
	}
	return u.Query().Get("code")
}

type tokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Expires int    `json:"expires_in"`
	Type    string `json:"token_type"`
	Error   string `json:"error"`
}

func (e *env) token(form url.Values) (int, tokens) {
	e.t.Helper()
	resp, body := e.do("POST", oauth.TokenPath, "application/x-www-form-urlencoded", form.Encode(), nil)
	var t tokens
	json.Unmarshal([]byte(body), &t)
	return resp.StatusCode, t
}

func (e *env) exchange(clientID, code string, p pkce) (int, tokens) {
	return e.token(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
		"redirect_uri": {redirect}, "code_verifier": {p.verifier}, "resource": {resource}})
}

func (e *env) refresh(clientID, rt string) (int, tokens) {
	return e.token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {clientID}})
}

// connect runs the whole flow and returns the tokens.
func (e *env) connect(name string, rights ...string) (string, tokens) {
	e.t.Helper()
	if e.cookie == "" {
		e.signIn()
	}
	id := e.registerClient(name)
	p := newPKCE("abc")
	code := e.consent(e.authorize(id, p), rights...)
	status, tk := e.exchange(id, code, p)
	if status != 200 || tk.Access == "" || tk.Refresh == "" || tk.Type != "Bearer" || tk.Expires != 3600 {
		e.t.Fatalf("exchange: %d %+v", status, tk)
	}
	return id, tk
}

// mcpStatus sends an initialize request to /mcp with the token.
func (e *env) mcpStatus(token string) (int, http.Header) {
	e.t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`
	h := map[string]string{"Accept": "application/json, text/event-stream"}
	if token != "" {
		h["Authorization"] = "Bearer " + token
	}
	resp, _ := e.do("POST", "/mcp", "application/json", body, h)
	return resp.StatusCode, resp.Header
}

func (e *env) tools(token string) []string {
	e.t.Helper()
	c := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := c.Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: e.http.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearerTransport{token}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		e.t.Fatalf("connect: %v", err)
	}
	defer cs.Close()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		e.t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	return names
}

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = host
	r.Header.Set("Authorization", "Bearer "+b.token)
	r.Header.Set("X-Forwarded-For", "192.0.2.10")
	return http.DefaultTransport.RoundTrip(r)
}

func (e *env) events(kind string) []config.Event {
	evs, err := e.srv.Store().Events(context.Background(), 0)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []config.Event
	for _, ev := range evs {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

func (e *env) reload() {
	e.t.Helper()
	if err := e.srv.Load(context.Background(), e.cfg); err != nil {
		e.t.Fatal(err)
	}
}

func TestMetadata(t *testing.T) {
	e := newEnv(t)
	// A program without a token learns where to connect.
	status, h := e.mcpStatus("")
	if status != 401 || !strings.Contains(h.Get("WWW-Authenticate"), `resource_metadata="https://`+host+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("%d %q", status, h.Get("WWW-Authenticate"))
	}
	resp, body := e.do("GET", oauth.ResourceMetadataPath, "", "", nil)
	var prm map[string]any
	json.Unmarshal([]byte(body), &prm)
	if resp.StatusCode != 200 || prm["resource"] != resource || resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	resp, body = e.do("GET", oauth.ServerMetadataPath, "", "", nil)
	var asm map[string]any
	json.Unmarshal([]byte(body), &asm)
	if resp.StatusCode != 200 || asm["issuer"] != "https://"+host || asm["client_id_metadata_document_supported"] != true ||
		asm["token_endpoint"] != "https://"+host+"/oauth/token" || asm["registration_endpoint"] != "https://"+host+"/oauth/register" {
		t.Fatalf("%s", body)
	}
	// Preflight for programs in a browser.
	resp, _ = e.do("OPTIONS", oauth.TokenPath, "", "", map[string]string{"Origin": "https://claude.ai", "Access-Control-Request-Method": "POST"})
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("preflight %d", resp.StatusCode)
	}
	// Other host names get nothing.
	req, _ := http.NewRequest("GET", e.http.URL+oauth.ServerMetadataPath, nil)
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != 404 {
		t.Fatalf("other host: %d", r2.StatusCode)
	}
}

func TestFlow(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	id := e.registerClient("Claude‮\n evil")
	p := newPKCE("abc")
	req := e.authorize(id, p)
	// The consent page sees the program without a session.
	resp, body := e.do("GET", "/account/api/connect/"+req, "", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"name":"Claude evil"`) || !strings.Contains(body, `"self_reported":true`) ||
		!strings.Contains(body, `"redirect_host":"app.example.com"`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	code := e.consent(req, "read")
	// The request is used up.
	if resp, _ := e.do("GET", "/account/api/connect/"+req, "", "", nil); resp.StatusCode != 404 {
		t.Fatalf("request after consent: %d", resp.StatusCode)
	}
	status, tk := e.exchange(id, code, p)
	if status != 200 || !strings.HasPrefix(tk.Access, "opa_") {
		t.Fatalf("%d %+v", status, tk)
	}
	// The code is single use.
	if status, tk2 := e.exchange(id, code, p); status != 400 || tk2.Error != "invalid_grant" {
		t.Fatalf("code reused: %d %+v", status, tk2)
	}
	// ...and using it again ended the grant.
	if status, _ := e.mcpStatus(tk.Access); status != 401 {
		t.Fatalf("after code reuse: %d", status)
	}

	// Again, properly: read only lists the reading tools.
	id, tk = e.connect("Reader", "read")
	if status, _ := e.mcpStatus(tk.Access); status != 200 {
		t.Fatalf("mcp: %d", status)
	}
	got := e.tools(tk.Access)
	if slices.Contains(got, "set_flags") || slices.Contains(got, "send_message") || !slices.Contains(got, "search_messages") {
		t.Fatalf("read-only tools: %v", got)
	}
	_, all := e.connect("Everything", "organise", "send-outside")
	if got := e.tools(all.Access); !slices.Contains(got, "send_message") || !slices.Contains(got, "set_flags") {
		t.Fatalf("all tools: %v", got)
	}

	// The inbox has a notice for each connection (three: the first one ended
	// when its code was used again), and events were recorded
	// (never with a token).
	ctx := context.Background()
	u, err := e.srv.Store().Usage(ctx, idAlice)
	if err != nil || u.Messages != 3 {
		t.Fatalf("notices: %d %v", u.Messages, err)
	}
	evs := e.events(oauth.EventGranted)
	if len(evs) != 3 || !strings.Contains(evs[2].Detail, `"Everything" (name given by the program) from app.example.com may now read and organise mail and send mail to anyone`) {
		t.Fatalf("events: %+v", evs)
	}
	for _, ev := range e.events(oauth.EventGranted) {
		if strings.Contains(ev.Detail, "opa_") || strings.Contains(ev.Detail, "opr_") {
			t.Fatal("token in event")
		}
	}

	// The account page lists both and removes one.
	code2, list := e.account("GET", "/account/api/connected-programs", "")
	var progs struct {
		Programs []struct {
			ID     string   `json:"id"`
			Name   string   `json:"name"`
			Rights []string `json:"rights"`
			Used   *string  `json:"last_used_at"`
		} `json:"programs"`
	}
	json.Unmarshal([]byte(list), &progs)
	if code2 != 200 || len(progs.Programs) != 2 || progs.Programs[0].Name != "Reader" || progs.Programs[0].Used == nil ||
		!slices.Equal(progs.Programs[1].Rights, []string{"read", "organise", "send-inside", "send-outside"}) {
		t.Fatalf("%d %s", code2, list)
	}
	if c, b := e.account("DELETE", "/account/api/connected-programs/"+progs.Programs[1].ID, ""); c != 204 {
		t.Fatalf("disconnect: %d %s", c, b)
	}
	if status, _ := e.mcpStatus(all.Access); status != 401 {
		t.Fatalf("after disconnect: %d", status)
	}
	if evs := e.events(oauth.EventRevoked); len(evs) != 2 || !strings.Contains(evs[1].Detail, "removed on the mailbox's page") {
		t.Fatalf("revoked events: %+v", evs)
	}
	_ = id
}

func TestRefresh(t *testing.T) {
	e := newEnv(t)
	id, tk := e.connect("Claude", "read")
	// Access tokens expire after an hour.
	e.clk.add(oauth.AccessTTL + time.Second)
	if status, _ := e.mcpStatus(tk.Access); status != 401 {
		t.Fatalf("expired access: %d", status)
	}
	status, t2 := e.refresh(id, tk.Refresh)
	if status != 200 || t2.Refresh == tk.Refresh || t2.Access == "" {
		t.Fatalf("refresh: %d %+v", status, t2)
	}
	if status, _ := e.mcpStatus(t2.Access); status != 200 {
		t.Fatalf("new access: %d", status)
	}
	// Another program's id cannot use the refresh token.
	other := e.registerClient("Other")
	if status, _ := e.refresh(other, t2.Refresh); status != 400 {
		t.Fatalf("other program: %d", status)
	}
	// A concurrent refresh with the old token within 30 s works once, and
	// the tokens of the first refresh lose: only one chain lives on.
	e.clk.add(10 * time.Second)
	status, t3 := e.refresh(id, tk.Refresh)
	if status != 200 {
		t.Fatalf("reuse within grace: %d %+v", status, t3)
	}
	if status, _ := e.mcpStatus(t3.Access); status != 200 {
		t.Fatalf("access of the surviving chain: %d", status)
	}
	// Using a token of the losing chain ends the whole grant.
	if status, _ := e.mcpStatus(t2.Access); status != 401 {
		t.Fatalf("access of the losing chain: %d", status)
	}
	if status, _ := e.mcpStatus(t3.Access); status != 401 {
		t.Fatalf("grant still alive after the losing chain was used: %d", status)
	}
	if evs := e.events(oauth.EventRevoked); len(evs) != 1 || !strings.Contains(evs[0].Detail, "concurrent refresh") {
		t.Fatalf("%+v", evs)
	}

	e.cookie = ""
	// The losing chain's refresh token ends the grant too.
	id, tk = e.connect("Claude", "read")
	_, a2 := e.refresh(id, tk.Refresh)
	_, a3 := e.refresh(id, tk.Refresh)
	if status, _ := e.refresh(id, a2.Refresh); status != 400 {
		t.Fatalf("refresh of the losing chain: %d", status)
	}
	if status, _ := e.mcpStatus(a3.Access); status != 401 {
		t.Fatalf("grant alive after the losing refresh token: %d", status)
	}

	// Only one reuse within the grace: a third use ends the grant.
	id, tk = e.connect("Claude", "read")
	e.refresh(id, tk.Refresh)
	_, b3 := e.refresh(id, tk.Refresh)
	if status, _ := e.refresh(id, tk.Refresh); status != 400 {
		t.Fatalf("third use: %d", status)
	}
	if status, _ := e.mcpStatus(b3.Access); status != 401 {
		t.Fatalf("grant alive after a third use: %d", status)
	}

	// A reuse within the grace after the first chain went on ends it.
	id, tk = e.connect("Claude", "read")
	_, c2 := e.refresh(id, tk.Refresh)
	_, c3 := e.refresh(id, c2.Refresh)
	if status, _ := e.refresh(id, tk.Refresh); status != 400 {
		t.Fatalf("reuse after the chain went on: %d", status)
	}
	if status, _ := e.mcpStatus(c3.Access); status != 401 {
		t.Fatalf("grant alive: %d", status)
	}

	// After the grace the reuse ends the whole grant.
	id, tk = e.connect("Claude", "read")
	_, d2 := e.refresh(id, tk.Refresh)
	e.clk.add(oauth.RefreshGrace + time.Second)
	if status, d4 := e.refresh(id, tk.Refresh); status != 400 || d4.Error != "invalid_grant" {
		t.Fatalf("reuse after grace: %d %+v", status, d4)
	}
	if status, _ := e.mcpStatus(d2.Access); status != 401 {
		t.Fatalf("access after the grant ended: %d", status)
	}
	if status, _ := e.refresh(id, d2.Refresh); status != 400 {
		t.Fatalf("refresh after the grant ended: %d", status)
	}
	e.cookie = "" // the session ended meanwhile
	// Revoking a refresh token (RFC 7009) ends its grant.
	id, tk = e.connect("Claude", "read")
	resp, _ := e.do("POST", oauth.RevokePath, "application/x-www-form-urlencoded",
		url.Values{"token": {tk.Refresh}, "client_id": {id}}.Encode(), nil)
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	if status, _ := e.mcpStatus(tk.Access); status != 401 {
		t.Fatalf("after revoke: %d", status)
	}
}

func TestCodeChecks(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	id := e.registerClient("Claude")
	p := newPKCE("abc")
	cases := []struct {
		name string
		form url.Values
	}{
		{"wrong verifier", url.Values{"code_verifier": {newPKCE("xyz").verifier}}},
		{"no verifier", url.Values{"code_verifier": {""}}},
		{"other redirect", url.Values{"redirect_uri": {"https://app.example.com/other"}}},
		{"other client", url.Values{"client_id": {e.registerClient("Other")}}},
	}
	for _, c := range cases {
		code := e.consent(e.authorize(id, p), "read")
		form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {id},
			"redirect_uri": {redirect}, "code_verifier": {p.verifier}}
		for k, v := range c.form {
			form[k] = v
		}
		if status, tk := e.token(form); status != 400 || tk.Error != "invalid_grant" {
			t.Fatalf("%s: %d %+v", c.name, status, tk)
		}
		// The code is gone after a failed try.
		if status, _ := e.exchange(id, code, p); status != 400 {
			t.Fatalf("%s: code usable after a failed try: %d", c.name, status)
		}
	}
	// Codes live 60 seconds.
	code := e.consent(e.authorize(id, p), "read")
	e.clk.add(oauth.CodeTTL + time.Second)
	if status, _ := e.exchange(id, code, p); status != 400 {
		t.Fatalf("expired code: %d", status)
	}
	// A wrong resource at the token endpoint.
	code = e.consent(e.authorize(id, p), "read")
	if status, tk := e.token(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {id},
		"redirect_uri": {redirect}, "code_verifier": {p.verifier}, "resource": {"https://evil.example/mcp"}}); status != 400 || tk.Error != "invalid_target" {
		t.Fatalf("resource: %d %+v", status, tk)
	}
	// Other grant types are refused.
	if status, tk := e.token(url.Values{"grant_type": {"password"}, "client_id": {id}}); status != 400 || tk.Error != "unsupported_grant_type" {
		t.Fatalf("%d %+v", status, tk)
	}
}

func TestAuthorizeChecks(t *testing.T) {
	e := newEnv(t)
	id := e.registerClient("Claude")
	p := newPKCE("abc")
	// Problems with the program or its return address stay in the browser.
	for name, q := range map[string]url.Values{
		"unknown program":     {"client_id": {"nope"}},
		"unregistered return": {"redirect_uri": {"https://evil.example/cb"}},
		"return path differs": {"redirect_uri": {redirect + "x"}},
		"http return":         {"redirect_uri": {"http://app.example.com/callback"}},
	} {
		resp, body := e.do("GET", authorizeURL(id, p, q), "", "", nil)
		if resp.StatusCode != 400 || resp.Header.Get("Location") != "" {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
	// Everything else goes back to the program.
	for name, c := range map[string]struct {
		q    url.Values
		want string
	}{
		"wrong resource":   {url.Values{"resource": {"https://other.example/mcp"}}, "invalid_target"},
		"resource of host": {url.Values{"resource": {"https://" + host + "/"}}, "invalid_target"},
		"plain challenge":  {url.Values{"code_challenge_method": {"plain"}}, "invalid_request"},
		"no challenge":     {url.Values{"code_challenge": nil}, "invalid_request"},
		"token flow":       {url.Values{"response_type": {"token"}}, "unsupported_response_type"},
	} {
		resp, _ := e.do("GET", authorizeURL(id, p, c.q), "", "", nil)
		loc, _ := url.Parse(resp.Header.Get("Location"))
		if resp.StatusCode != 302 || !strings.HasPrefix(loc.String(), redirect) || loc.Query().Get("error") != c.want || loc.Query().Get("state") != "st8" {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, loc)
		}
	}
	// A loopback return address may use any port.
	resp, _ := e.do("GET", authorizeURL(id, p, url.Values{"redirect_uri": {"http://127.0.0.1:53111/cb"}}), "", "", nil)
	if resp.StatusCode != 303 {
		t.Fatalf("loopback port: %d", resp.StatusCode)
	}
	// Declining sends access_denied back.
	e.signIn()
	req := e.authorize(id, p)
	c, body := e.account("POST", "/account/api/connect/"+req, `{"accept":false,"rights":["read"]}`)
	if c != 200 || !strings.Contains(body, "error=access_denied") {
		t.Fatalf("decline: %d %s", c, body)
	}
	// Registration refuses return addresses that are neither https nor
	// on this computer.
	r, _ := e.do("POST", oauth.RegisterPath, "application/json", `{"redirect_uris":["http://evil.example/cb"]}`, nil)
	if r.StatusCode != 400 {
		t.Fatalf("register http: %d", r.StatusCode)
	}
	r, _ = e.do("POST", oauth.RegisterPath, "application/json", `{"redirect_uris":["com.example.app:/cb"]}`, nil)
	if r.StatusCode != 400 {
		t.Fatalf("register custom scheme: %d", r.StatusCode)
	}
}

func TestRegisterRateLimit(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < oauth.RegisterLimit-1; i++ { // newEnv registered none; registerClient counts too
		e.registerClient("p")
	}
	e.registerClient("p")
	r, _ := e.do("POST", oauth.RegisterPath, "application/json", `{"redirect_uris":["https://a.example/cb"]}`, nil)
	if r.StatusCode != 429 {
		t.Fatalf("over the limit: %d", r.StatusCode)
	}
	e.clk.add(oauth.RateWindow)
	e.registerClient("p")
}

func TestPasswordChangeEndsGrants(t *testing.T) {
	e := newEnv(t)
	id, tk := e.connect("Claude", "read")
	e.cfg.Mailboxes[0].PasswordHash = mailtest.CheapHash("new-password-2")
	e.reload()
	if status, _ := e.mcpStatus(tk.Access); status != 401 {
		t.Fatalf("access after password change: %d", status)
	}
	if status, _ := e.refresh(id, tk.Refresh); status != 400 {
		t.Fatalf("refresh after password change: %d", status)
	}
	grants, _ := e.srv.Store().MCPGrants(context.Background(), idAlice)
	if len(grants) != 0 {
		t.Fatalf("grants left: %d", len(grants))
	}
	if evs := e.events(oauth.EventRevoked); len(evs) != 1 || !strings.Contains(evs[0].Detail, "password changed") {
		t.Fatalf("%+v", evs)
	}
	// Prune ends grants of a mailbox that became shared, too.
	e.cfg.Mailboxes[0].PasswordHash = mailtest.CheapHash(password)
	e.reload()
	e.cookie = ""
	_, tk = e.connect("Claude", "read")
	e.cfg.Mailboxes[0].Kind, e.cfg.Mailboxes[0].PasswordHash = config.KindShared, ""
	e.reload()
	e.oa.Prune(context.Background())
	if grants, _ := e.srv.Store().MCPGrants(context.Background(), idAlice); len(grants) != 0 {
		t.Fatalf("grants of a shared mailbox: %d", len(grants))
	}
}

func TestNoMCP(t *testing.T) {
	e := newEnv(t)
	_, tk := e.connect("Claude", "read")
	e.cfg.Mailboxes[0].NoMCP = true
	e.reload()
	// The grant stays but does not work, and consent is refused.
	if status, _ := e.mcpStatus(tk.Access); status != 403 {
		t.Fatalf("switched off: %d", status)
	}
	id := e.registerClient("Second")
	c, body := e.account("POST", "/account/api/connect/"+e.authorize(id, newPKCE("q")), `{"accept":true,"rights":["read"]}`)
	if c != 403 {
		t.Fatalf("consent while switched off: %d %s", c, body)
	}
	e.cfg.Mailboxes[0].NoMCP = false
	e.reload()
	if status, _ := e.mcpStatus(tk.Access); status != 200 {
		t.Fatalf("switched on again: %d", status)
	}
}

func TestGrantLimit(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	id := e.registerClient("Claude")
	p := newPKCE("abc")
	for i := 0; i < oauth.MaxGrants; i++ {
		e.exchange(id, e.consent(e.authorize(id, p), "read"), p)
	}
	c, body := e.account("POST", "/account/api/connect/"+e.authorize(id, p), `{"accept":true,"rights":["read"]}`)
	if c != 409 {
		t.Fatalf("over the limit: %d %s", c, body)
	}
}

func TestStoreClientsFull(t *testing.T) {
	e := newEnv(t)
	st := e.srv.Store()
	ctx := context.Background()
	now := time.Now()
	put := func(id string, at time.Time) error {
		return st.PutMCPClient(ctx, storage.MCPClient{ID: id, Kind: storage.MCPClientRegistered, RedirectURIs: []string{redirect}, Created: at}, 2)
	}
	if err := put("a", now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := put("b", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Full: the oldest never authorised one makes room.
	if err := put("c", now); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.MCPClient(ctx, "a"); ok {
		t.Fatal("a kept")
	}
	// Authorised ones are kept: with both authorised there is no room.
	for _, id := range []string{"b", "c"} {
		g := storage.MCPGrant{ClientID: id, StorageID: idAlice, Created: now}
		if err := st.CreateMCPGrant(ctx, &g, "code-"+id, now.Add(time.Minute), 20); err != nil {
			t.Fatal(err)
		}
		if _, err := st.RedeemMCPCode(ctx, "code-"+id, now, func(storage.MCPGrant) error { return nil },
			storage.MCPTokens{Access: "a-" + id, Refresh: "r-" + id, AccessExpires: now.Add(time.Hour), RefreshExpires: now.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := put("d", now); err != storage.ErrMCPClientsFull {
		t.Fatalf("full: %v", err)
	}
	// Unused programs are pruned after 30 days.
	if _, err := st.PruneMCP(ctx, now.Add(40*24*time.Hour), now, now.Add(10*24*time.Hour), func(storage.MCPGrant) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.MCPClient(ctx, "b"); ok {
		t.Fatal("unused program kept")
	}
}
