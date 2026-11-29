package oauth

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
	"github.com/danielgtmn/ownpanel/internal/mail/web"
)

// pending is an authorization request waiting on the consent page. It
// lives in memory only: a restart makes the person start again.
type pending struct {
	client       storage.MCPClient
	name         string
	selfReported bool
	host         string
	redirectURI  string
	// redirectGiven: the request named redirectURI (else it was the one
	// registered address).
	redirectGiven bool
	state         string
	challenge     string
	resource      string
	network       string // config.Network of the browser that started it
	created       time.Time
	expires       time.Time
}

// Errors of the consent page (package account maps them to answers).
var (
	ErrRequestGone = errors.New("This connection request has expired. Start connecting again from the program.")
	ErrNotAllowed  = errors.New("This mailbox may not be used from AI programs; the people who manage it turned this off.")
	ErrTooMany     = errors.New("This mailbox has as many connected programs as it may have. Remove one on your mailbox's page first.")
)

// authorize starts the flow in the person's browser. Problems with the
// program or its return address are shown here; everything else goes back
// to the program (RFC 6749 4.1.2.1).
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ip, _ := web.ClientIP(r)
	if !s.allow("authorize", ip, AuthorizeLimit) {
		page(w, http.StatusTooManyRequests, string(errBusy))
		return
	}
	for _, k := range []string{"client_id", "redirect_uri", "state", "code_challenge", "code_challenge_method", "response_type"} {
		if len(q[k]) > 1 {
			page(w, http.StatusBadRequest, "The program sent a request this server cannot use. Start connecting again from the program.")
			return
		}
	}
	c, err := s.client(r.Context(), q.Get("client_id"), ip)
	var ce errClient
	if errors.As(err, &ce) {
		page(w, http.StatusBadRequest, string(ce))
		return
	}
	if err != nil {
		s.log.Error("mail: authorization request", "err", err)
		page(w, http.StatusInternalServerError, "Something went wrong on the server. Try again later.")
		return
	}
	redirect := q.Get("redirect_uri")
	if redirect == "" && len(c.RedirectURIs) == 1 {
		redirect = c.RedirectURIs[0]
	}
	if redirect == "" || !validRedirect(redirect) || !matchRedirect(c.RedirectURIs, redirect) {
		page(w, http.StatusBadRequest, "The program asked to return to an address it did not register. Nothing was connected.")
		return
	}
	dir := s.o.Backend.Directory()
	back := func(code, desc string) {
		http.Redirect(w, r, withQuery(redirect, url.Values{"error": {code}, "error_description": {desc}, "state": {q.Get("state")},
			"iss": {Issuer(dir)}}), http.StatusFound)
	}
	switch {
	case q.Get("response_type") != "code":
		back("unsupported_response_type", "only the authorization code flow is offered")
		return
	case q.Get("code_challenge_method") != "S256" || !challengeOK(q.Get("code_challenge")):
		back("invalid_request", "PKCE with S256 is required")
		return
	case len(q.Get("state")) > 1024:
		back("invalid_request", "state is too long")
		return
	}
	resource, ok := checkResource(dir, q["resource"])
	if !ok {
		back("invalid_target", "tokens are issued for "+Resource(dir)+" only")
		return
	}
	now := s.o.Now()
	p := &pending{client: c, redirectURI: redirect, redirectGiven: q.Get("redirect_uri") != "", state: q.Get("state"),
		challenge: q.Get("code_challenge"), resource: resource, network: config.Network(ip), created: now, expires: now.Add(RequestTTL)}
	p.name, p.selfReported, p.host = describeClient(c, redirect)
	id := newSecret("")
	s.addPending(hash(id), p)
	http.Redirect(w, r, ConsentPagePath+"?"+url.Values{ConsentPageQueryParam: {id}}.Encode(), http.StatusSeeOther)
}

// describeClient: the program's own name (self-reported) or, without one,
// its host; the host is that of the metadata document's address, or for
// registered programs the one they return to.
func describeClient(c storage.MCPClient, redirect string) (name string, selfReported bool, host string) {
	host = redirectHost(redirect)
	if c.Kind == storage.MCPClientMetadata {
		if u, err := url.Parse(c.ID); err == nil {
			host = strings.ToLower(u.Hostname())
		}
	}
	if c.Name != "" {
		return c.Name, true, host
	}
	return host, false, host
}

// challengeOK: an S256 challenge is 43 characters of base64url.
func challengeOK(c string) bool {
	if len(c) != 43 {
		return false
	}
	for i := 0; i < len(c); i++ {
		if !b64url(c[i]) {
			return false
		}
	}
	return true
}

func b64url(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-' || b == '_'
}

// checkResource: the resource (RFC 8707) must be the MCP endpoint. A
// request that names none gets it too, since there is no other.
func checkResource(dir interface{ Hostname() string }, vs []string) (string, bool) {
	want := "https://" + strings.ToLower(dir.Hostname()) + ResourcePath
	switch len(vs) {
	case 0:
		return want, true
	case 1:
		u, err := url.Parse(vs[0])
		if err != nil || u.Fragment != "" || u.RawQuery != "" || u.User != nil {
			return "", false
		}
		u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
		u.Path = strings.TrimSuffix(u.Path, "/")
		if u.Host == strings.ToLower(dir.Hostname())+":443" {
			u.Host = strings.ToLower(dir.Hostname())
		}
		return want, u.String() == want
	}
	return "", false
}

func withQuery(base string, v url.Values) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	q := u.Query()
	for k, vs := range v {
		if len(vs) == 1 && vs[0] == "" && k == "state" {
			continue
		}
		q[k] = vs
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// page shows a problem in the browser.
func page(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(msg + "\n"))
}

// RequestView is what the consent page shows of a request.
type RequestView struct {
	Name         string
	SelfReported bool
	// Host is where the program is from; RedirectHost where it returns.
	Host         string
	RedirectHost string
	Expires      time.Time
}

// addPending keeps a request. A network has at most MaxPendingPerNetwork
// waiting and all together at most maxPending: beyond that the oldest
// (of the network, else of all) makes room, so a flood cannot lock others
// out for the request's lifetime.
func (s *Server) addPending(key string, p *pending) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked(p.created)
	var mine []string
	for k, q := range s.pending {
		if q.network == p.network {
			mine = append(mine, k)
		}
	}
	if len(mine) >= MaxPendingPerNetwork {
		s.dropOldestLocked(mine)
	}
	if len(s.pending) >= maxPending {
		s.dropOldestLocked(nil)
	}
	s.pending[key] = p
}

// dropOldestLocked removes the oldest pending request among keys (nil:
// all).
func (s *Server) dropOldestLocked(keys []string) {
	if keys == nil {
		for k := range s.pending {
			keys = append(keys, k)
		}
	}
	oldest := ""
	for _, k := range keys {
		if oldest == "" || s.pending[k].created.Before(s.pending[oldest].created) {
			oldest = k
		}
	}
	delete(s.pending, oldest)
}

// pendingClients are the programs with an authorization request waiting
// (not to be evicted from the program table meanwhile).
func (s *Server) pendingClients() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, p := range s.pending {
		out = append(out, p.client.ID)
	}
	return out
}

func (s *Server) lookup(id string) (*pending, bool) {
	if id == "" || len(id) > 64 {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pending[hash(id)]
	if !ok || !s.o.Now().Before(p.expires) {
		return nil, false
	}
	return p, true
}

// Request returns the request the consent page was opened for.
func (s *Server) Request(id string) (RequestView, bool) {
	p, ok := s.lookup(id)
	if !ok {
		return RequestView{}, false
	}
	return RequestView{Name: p.name, SelfReported: p.selfReported, Host: p.host, RedirectHost: redirectHost(p.redirectURI), Expires: p.expires}, true
}

// Decide answers a request for the signed-in mailbox m (from a valid
// self-service session) and returns where to send the browser: back to
// the program with a code, or with access_denied. The request is used up
// either way, except when a refusal of the server leaves it for another
// try (ErrNotAllowed, ErrTooMany).
func (s *Server) Decide(ctx context.Context, id string, m *config.Mailbox, accept bool, rights Rights) (string, error) {
	// Taken out at once, so two answers at the same time cannot both
	// create a grant; put back when the server refuses.
	p, ok := s.take(id)
	if !ok {
		return "", ErrRequestGone
	}
	putBack := func() {
		s.mu.Lock()
		s.pending[hash(id)] = p
		s.mu.Unlock()
	}
	dir := s.o.Backend.Directory()
	iss := Issuer(dir)
	if !accept {
		return withQuery(p.redirectURI, url.Values{"error": {"access_denied"}, "error_description": {"the person did not allow it"},
			"state": {p.state}, "iss": {iss}}), nil
	}
	if m.NoSignIn() || m.PasswordHash == "" || !dir.MayUseAI(m) {
		putBack()
		return "", ErrNotAllowed
	}
	code := newSecret(codePrefix)
	now := s.o.Now()
	g := storage.MCPGrant{ClientID: p.client.ID, StorageID: m.StorageID, Credential: Fingerprint(m.PasswordHash),
		Rights: int(rights.Normalize()), Name: p.name, SelfReported: p.selfReported, Host: p.host, RedirectURI: p.redirectURI,
		RedirectGiven: p.redirectGiven, Challenge: p.challenge, Resource: p.resource, Created: now}
	err := s.o.Backend.Store().CreateMCPGrant(ctx, &g, hash(code), now.Add(CodeTTL), MaxGrants)
	if errors.Is(err, storage.ErrMCPGrantsFull) {
		putBack()
		return "", ErrTooMany
	}
	if err != nil {
		putBack()
		return "", err
	}
	return withQuery(p.redirectURI, url.Values{"code": {code}, "state": {p.state}, "iss": {iss}}), nil
}

// take removes and returns a request that has not expired.
func (s *Server) take(id string) (*pending, bool) {
	if id == "" || len(id) > 64 {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pending[hash(id)]
	delete(s.pending, hash(id))
	if !ok || !s.o.Now().Before(p.expires) {
		return nil, false
	}
	return p, true
}
