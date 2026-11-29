package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/danielgtmn/ownpanel/internal/mail/storage"
	"github.com/danielgtmn/ownpanel/internal/mail/web"
)

// Programs: a client id that is an https address names a Client ID
// Metadata Document (fetched, cached in mcp_clients); any other is one a
// program registered itself (RFC 7591).

// errClient is a client that cannot be used; its text goes to the person
// in the browser or to the program.
type errClient string

func (e errClient) Error() string { return string(e) }

const (
	errUnknownClient = errClient("This program is not known here. Start connecting again from the program.")
	errBadDocument   = errClient("The program's description could not be loaded or is not valid.")
	errBusy          = errClient("Too many programs are connecting from your network right now. Try again later.")
	errClientsFull   = errClient("Too many programs are known to this server right now. Try again later.")
)

// client returns the program with the id, fetching its metadata document
// when the id is an address and the cached one is older than MetadataTTL.
func (s *Server) client(ctx context.Context, id string, ip netip.Addr) (storage.MCPClient, error) {
	if len(id) > 2048 || id == "" {
		return storage.MCPClient{}, errUnknownClient
	}
	st := s.o.Backend.Store()
	c, ok, err := st.MCPClient(ctx, id)
	if err != nil {
		return storage.MCPClient{}, err
	}
	if !strings.HasPrefix(id, "https:") {
		if !ok || c.Kind != storage.MCPClientRegistered {
			return storage.MCPClient{}, errUnknownClient
		}
		return c, nil
	}
	if ok && c.Kind == storage.MCPClientMetadata && s.o.Now().Sub(c.Fetched) < MetadataTTL {
		return c, nil
	}
	if !metadataURL(id) {
		return storage.MCPClient{}, errUnknownClient
	}
	if !s.allow("fetch", ip, FetchLimit) {
		return storage.MCPClient{}, errBusy
	}
	doc, err := s.fetchDocument(ctx, id)
	if err != nil {
		s.log.Info("mail: program description refused", "err", err)
		return storage.MCPClient{}, errBadDocument
	}
	now := s.o.Now()
	c = storage.MCPClient{ID: id, Kind: storage.MCPClientMetadata, Name: cleanName(doc.ClientName), RedirectURIs: doc.RedirectURIs,
		Created: now, Fetched: now}
	if err := st.PutMCPClient(ctx, c, MaxClients, s.pendingClients()...); errors.Is(err, storage.ErrMCPClientsFull) {
		return storage.MCPClient{}, errClientsFull
	} else if err != nil {
		return storage.MCPClient{}, err
	}
	return c, nil
}

// metadataURL: https, a host, a path other than "/", no credentials,
// query, fragment or dot segments (draft-ietf-oauth-client-id-metadata-document, 3).
func metadataURL(id string) bool {
	u, err := url.Parse(id)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.Path == "" || u.Path == "/" || u.Opaque != "" || u.String() != id {
		return false
	}
	return !slices.ContainsFunc(strings.Split(u.Path, "/"), func(seg string) bool { return seg == "." || seg == ".." })
}

type clientDocument struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	ClientSecret            string   `json:"client_secret"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
}

// fetchDocument fetches and checks a metadata document. Errors are for
// the log only (they hold no secret).
func (s *Server) fetchDocument(ctx context.Context, id string) (clientDocument, error) {
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return clientDocument{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.fetch.Do(req)
	if err != nil {
		return clientDocument{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return clientDocument{}, errors.New("status " + resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxDocumentBytes+1))
	if err != nil {
		return clientDocument{}, err
	}
	if len(body) > MaxDocumentBytes {
		return clientDocument{}, errors.New("document too large")
	}
	var doc clientDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return clientDocument{}, err
	}
	if doc.ClientID != id {
		return clientDocument{}, errors.New("client_id differs from the address")
	}
	// Anyone can publish a document: it cannot hold a secret.
	if doc.ClientSecret != "" || doc.TokenEndpointAuthMethod != "" && doc.TokenEndpointAuthMethod != "none" {
		return clientDocument{}, errors.New("documents describe public programs only")
	}
	if err := checkClientMetadata(doc.RedirectURIs, doc.GrantTypes, doc.ResponseTypes); err != nil {
		return clientDocument{}, err
	}
	return doc, nil
}

func checkClientMetadata(redirects, grants, responses []string) error {
	if len(redirects) == 0 || len(redirects) > 10 {
		return errors.New("a program needs 1 to 10 return addresses")
	}
	for _, r := range redirects {
		if !validRedirect(r) {
			return errors.New("a return address is not https or on this computer")
		}
	}
	for _, g := range grants {
		if g != "authorization_code" && g != "refresh_token" {
			return errors.New("unsupported grant type")
		}
	}
	for _, r := range responses {
		if r != "code" {
			return errors.New("unsupported response type")
		}
	}
	return nil
}

// validRedirect: https with a host, or http to the own computer
// (localhost, 127.0.0.1, [::1]; RFC 8252). No credentials or fragment.
func validRedirect(s string) bool {
	if len(s) > 2048 {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil || u.Fragment != "" || u.Host == "" || u.Opaque != "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		return loopback(u.Hostname())
	}
	return false
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.IsLoopback()
}

// matchRedirect compares exactly; http to the own computer may use any
// port (RFC 8252, 7.3).
func matchRedirect(registered []string, given string) bool {
	if slices.Contains(registered, given) {
		return true
	}
	g, err := url.Parse(given)
	if err != nil || g.Scheme != "http" || !loopback(g.Hostname()) {
		return false
	}
	for _, s := range registered {
		r, err := url.Parse(s)
		if err == nil && r.Scheme == "http" && r.Hostname() == g.Hostname() && r.Path == g.Path && r.RawQuery == g.RawQuery {
			return true
		}
	}
	return false
}

// cleanName drops control and format characters (line breaks, direction
// overrides, zero-width characters), folds white space and cuts the name
// to MaxNameRunes.
func cleanName(s string) string {
	s = strings.ToValidUTF8(s, "")
	out := make([]rune, 0, MaxNameRunes)
	space := false
	for _, r := range s {
		switch {
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			continue
		case unicode.IsSpace(r):
			space = len(out) > 0
			continue
		}
		if space {
			out = append(out, ' ')
			space = false
		}
		out = append(out, r)
		if len(out) >= MaxNameRunes {
			break
		}
	}
	return strings.TrimSpace(string(out[:min(len(out), MaxNameRunes)]))
}

// register is dynamic client registration (RFC 7591), the fallback for
// programs without a metadata document. Every program registered here is
// public (no secret).
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	ip, _ := web.ClientIP(r)
	if !s.allow("register", ip, RegisterLimit) {
		w.Header().Set("Retry-After", "3600")
		oauthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "Too many registrations from this network; try again later.")
		return
	}
	var in struct {
		RedirectURIs            []string `json:"redirect_uris"`
		ClientName              string   `json:"client_name"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&in); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "The registration is not valid JSON.")
		return
	}
	if err := checkClientMetadata(in.RedirectURIs, in.GrantTypes, in.ResponseTypes); err != nil {
		code := "invalid_client_metadata"
		if len(in.RedirectURIs) > 0 {
			code = "invalid_redirect_uri"
		}
		oauthError(w, http.StatusBadRequest, code, "Return addresses must be https, or http on this computer; only codes and refresh tokens are offered.")
		return
	}
	now := s.o.Now()
	c := storage.MCPClient{ID: newSecret("opk_")[:36], Kind: storage.MCPClientRegistered, Name: cleanName(in.ClientName),
		RedirectURIs: in.RedirectURIs, Created: now}
	err := s.o.Backend.Store().PutMCPClient(r.Context(), c, MaxClients, s.pendingClients()...)
	if errors.Is(err, storage.ErrMCPClientsFull) {
		w.Header().Set("Retry-After", "3600")
		oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", string(errClientsFull))
		return
	}
	if err != nil {
		s.log.Error("mail: register a program", "err", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "Something went wrong on the server.")
		return
	}
	out := map[string]any{
		"client_id":                  c.ID,
		"client_id_issued_at":        now.Unix(),
		"redirect_uris":              c.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	}
	if c.Name != "" {
		out["client_name"] = c.Name
	}
	writeJSON(w, http.StatusCreated, out)
}

// redirectHost is how the consent page names where a program returns to.
func redirectHost(redirect string) string {
	u, err := url.Parse(redirect)
	if err != nil {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	if loopback(h) {
		if u.Port() != "" {
			h = net.JoinHostPort(h, u.Port())
		}
		return "this computer (" + h + ")"
	}
	return h
}
