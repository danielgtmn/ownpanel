package oauth

// The authorization server follows the MCP authorization spec of
// 2025-11-25 (wiki/Groupware-Architecture.md, G7 "Sign-in"):
//
//	GET  /.well-known/oauth-protected-resource/mcp  RFC 9728, names this server
//	GET  /.well-known/oauth-authorization-server    RFC 8414
//	GET  /oauth/authorize                           start (browser) -> /?connect=<request>
//	POST /oauth/token                               codes and refresh tokens -> tokens
//	POST /oauth/register                            RFC 7591 (fallback to metadata documents)
//	POST /oauth/revoke                              RFC 7009
//
// The consent page is the self-service web app; it calls Request and
// Decide through the account API (package account) with the mailbox's own
// session. /mcp checks tokens with Verify.
//
// Security rules:
//
//   - Only the authorization code flow with PKCE S256. Codes are single
//     use, live 60 s and are stored as SHA-256 only, like tokens.
//   - A client id that is an https address is a Client ID Metadata
//     Document, fetched as untrusted input (fetch.go): https only, public
//     addresses after resolving, 5 KB, 5 s, no redirects, cached an hour,
//     client_id must equal the address.
//   - Redirect addresses match exactly (http on the own computer: any
//     port); a wrong one is never redirected to.
//   - Tokens are bound to the mailbox's storage id and a fingerprint of
//     its password hash: a changed password, a conversion to a shared
//     mailbox or a deleted mailbox ends every grant.
//   - Rights come from the consent page and are stored with the grant;
//     scopes programs ask for are ignored.
//   - Program names are what programs say about themselves: cleaned of
//     control and format characters, cut to 64 characters, and marked as
//     self-reported wherever they are shown.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Lifetimes and limits.
const (
	AccessTTL    = time.Hour
	RefreshTTL   = 30 * 24 * time.Hour
	CodeTTL      = 60 * time.Second
	RequestTTL   = 10 * time.Minute
	RefreshGrace = 30 * time.Second

	// MaxClients bounds the programs known (registered or fetched); when
	// full, programs never authorised make room first.
	MaxClients = 1000
	// ClientUnused: programs neither used nor new for this long are
	// removed.
	ClientUnused = 30 * 24 * time.Hour
	// MaxGrants per mailbox.
	MaxGrants = 20
	// MaxNameRunes: longer program names are cut.
	MaxNameRunes = 64
	// MetadataTTL: a fetched metadata document is used this long.
	MetadataTTL = time.Hour

	// Per network (config.Network) and RateWindow: registrations,
	// metadata fetches and authorization requests.
	RegisterLimit  = 10
	FetchLimit     = 30
	AuthorizeLimit = 60
	RateWindow     = time.Hour

	// MaxPendingPerNetwork bounds the authorization requests waiting for
	// consent per network (config.Network); maxPending all of them, and
	// the rate buckets. Beyond either, the oldest make room.
	MaxPendingPerNetwork = 20
	maxPending           = 10_000
	// pruneEvery: how often expired state is removed.
	pruneEvery = 10 * time.Minute
	// touchEvery: the last use of a grant is written at most this often.
	touchEvery = time.Minute
)

// Paths on the mail host.
const (
	ResourcePath          = "/mcp"
	ResourceMetadataPath  = "/.well-known/oauth-protected-resource/mcp"
	ResourceMetadataRoot  = "/.well-known/oauth-protected-resource"
	ServerMetadataPath    = "/.well-known/oauth-authorization-server"
	AuthorizePath         = "/oauth/authorize"
	TokenPath             = "/oauth/token"
	RegisterPath          = "/oauth/register"
	RevokePath            = "/oauth/revoke"
	ConsentPagePath       = "/"
	ConsentPageQueryParam = "connect"
)

// Scope is the one scope the metadata lists. What a program may do is
// decided on the consent page, so whatever it asks for is accepted and
// this is what the answer names.
const Scope = "mail"

// Event kinds (config.Event) of grants: the program's name, host and
// rights, never a token.
const (
	EventGranted = "mailbox.mcp-granted"
	EventRevoked = "mailbox.mcp-revoked"
)

// Backend is what the server needs of the mail service (*server.Server).
type Backend interface {
	Directory() *directory.Directory
	Store() *storage.Store
	RecordEvent(config.Event)
}

// Resolver looks up the addresses of a host (net.DefaultResolver; tests
// pass their own).
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Options configure a Server.
type Options struct {
	Backend Backend
	Logger  *slog.Logger
	// Now is the clock (tests); nil means time.Now.
	Now func() time.Time
	// Resolver for metadata documents; nil means net.DefaultResolver.
	Resolver Resolver
	// AllowAddress decides which addresses metadata documents may be
	// fetched from; nil means public addresses only (tests allow their
	// own server).
	AllowAddress func(netip.Addr) bool
	// TLSConfig for fetching metadata documents (tests: their CA); nil
	// means the system's.
	TLSConfig *tls.Config
}

// Server is the authorization server of the mail host.
type Server struct {
	o     Options
	log   *slog.Logger
	fetch *http.Client
	mux   *http.ServeMux

	mu      sync.Mutex
	pending map[string]*pending // by hash of the request id
	rates   map[string]*rate    // "<kind>/<network>"
	swept   time.Time
}

type rate struct {
	start time.Time
	n     int
}

// New returns the server.
func New(o Options) *Server {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.AllowAddress == nil {
		o.AllowAddress = PublicAddress
	}
	s := &Server{o: o, log: o.Logger, pending: map[string]*pending{}, rates: map[string]*rate{}}
	s.fetch = NewFetchClient(o.Resolver, o.AllowAddress, o.TLSConfig)
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+ResourceMetadataPath, s.resourceMetadata)
	mux.HandleFunc("GET "+ResourceMetadataRoot, s.resourceMetadata)
	mux.HandleFunc("GET "+ServerMetadataPath, s.serverMetadata)
	mux.HandleFunc("GET "+AuthorizePath, s.authorize)
	mux.HandleFunc("POST "+TokenPath, s.token)
	mux.HandleFunc("POST "+RegisterPath, s.register)
	mux.HandleFunc("POST "+RevokePath, s.revoke)
	s.mux = mux
	return s
}

// Paths lists what Handler serves, for the web socket and Caddy.
var Paths = []string{ResourceMetadataPath, ResourceMetadataRoot, ServerMetadataPath, AuthorizePath, TokenPath, RegisterPath, RevokePath}

// ServeHTTP answers the endpoints above. Only the mail host is served;
// metadata, token, registration and revocation answer CORS (programs in
// a browser call them from their own site; they take no cookie).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	if r.URL.Path != AuthorizePath {
		h.Set("Access-Control-Allow-Origin", "*")
		if r.Method == http.MethodOptions {
			h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, MCP-Protocol-Version")
			h.Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	host := s.o.Backend.Directory().Hostname()
	if host == "" || !strings.EqualFold(hostOnly(r.Host), host) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	s.mux.ServeHTTP(w, r)
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		hostport = h
	}
	return strings.TrimSuffix(hostport, ".")
}

// Issuer is the identifier of the server: the mail host.
func Issuer(dir *directory.Directory) string { return "https://" + strings.ToLower(dir.Hostname()) }

// Resource is the address of the MCP endpoint tokens are issued for.
func Resource(dir *directory.Directory) string { return Issuer(dir) + ResourcePath }

// ResourceMetadataURL is what a 401 of /mcp names (RFC 9728, 5.1).
func ResourceMetadataURL(dir *directory.Directory) string { return Issuer(dir) + ResourceMetadataPath }

// Fingerprint ties a grant to the password hash of its mailbox.
func Fingerprint(passwordHash string) string {
	sum := sha256.Sum256([]byte("ownpanel mcp grant\x00" + passwordHash))
	return hex.EncodeToString(sum[:])
}

// hash is how codes, tokens and request ids are stored.
func hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// newSecret returns a random 256-bit value, prefixed.
func newSecret(prefix string) string {
	b := make([]byte, 32)
	rand.Read(b)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// Token prefixes. Neither starts with "op_" (app passwords).
const (
	accessPrefix  = "opa_"
	refreshPrefix = "opr_"
	codePrefix    = "opc_"
)

// IsToken tells whether a bearer value looks like an access token of this
// server (and not an app password).
func IsToken(s string) bool { return strings.HasPrefix(s, accessPrefix) }

// allow counts one request of kind from ip; false when over limit in
// RateWindow. Unknown clients share one bucket.
func (s *Server) allow(kind string, ip netip.Addr, limit int) bool {
	now := s.o.Now()
	key := kind + "/" + config.Network(ip)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked(now)
	r := s.rates[key]
	if r == nil || now.Sub(r.start) >= RateWindow {
		if r == nil && len(s.rates) >= maxPending {
			oldest := ""
			for k, o := range s.rates {
				if oldest == "" || o.start.Before(s.rates[oldest].start) {
					oldest = k
				}
			}
			delete(s.rates, oldest)
		}
		r = &rate{start: now}
		s.rates[key] = r
	}
	if r.n >= limit {
		return false
	}
	r.n++
	return true
}

// sweepLocked drops expired requests and rate windows, at most once a
// minute.
func (s *Server) sweepLocked(now time.Time) {
	if now.Sub(s.swept) < time.Minute {
		return
	}
	s.swept = now
	for k, p := range s.pending {
		if !now.Before(p.expires) {
			delete(s.pending, k)
		}
	}
	for k, r := range s.rates {
		if now.Sub(r.start) >= RateWindow {
			delete(s.rates, k)
		}
	}
}

// Run removes expired codes, tokens and requests, unused programs and
// grants whose mailbox changed its password, was deleted or made shared,
// until ctx ends.
func (s *Server) Run(ctx context.Context) {
	t := time.NewTicker(pruneEvery)
	defer t.Stop()
	for {
		s.Prune(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Prune runs one round of Run.
func (s *Server) Prune(ctx context.Context) {
	now := s.o.Now()
	dir := s.o.Backend.Directory()
	ended, err := s.o.Backend.Store().PruneMCP(ctx, now, now.Add(-CodeTTL-time.Minute), now.Add(-ClientUnused), func(g storage.MCPGrant) bool {
		_, ok := bound(dir, g)
		return ok
	})
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("mail: prune connected programs", "err", err)
		}
		return
	}
	for _, g := range ended {
		s.revokedEvent(g, "", "the mailbox's password changed, or it was removed or made shared")
	}
	s.mu.Lock()
	s.swept = time.Time{}
	s.sweepLocked(now)
	s.mu.Unlock()
}

// bound returns the mailbox of a grant while the grant still holds: same
// storage, a personal mailbox, the same password as at consent.
func bound(dir *directory.Directory, g storage.MCPGrant) (*config.Mailbox, bool) {
	m, ok := dir.MailboxByStorageID(g.StorageID)
	if !ok || m.NoSignIn() || m.PasswordHash == "" || Fingerprint(m.PasswordHash) != g.Credential {
		return nil, false
	}
	return m, true
}

// describe is how events name a program: never a token or code.
func describe(g storage.MCPGrant) string {
	name := `"` + g.Name + `"`
	if g.SelfReported {
		name += " (name given by the program)"
	}
	return name + " from " + g.Host
}

func (s *Server) grantedEvent(m *config.Mailbox, g storage.MCPGrant) {
	s.o.Backend.RecordEvent(config.Event{Kind: EventGranted, StorageID: g.StorageID, Address: m.Address,
		Detail: describe(g) + " may now " + Rights(g.Rights).Describe()})
}

// revokedEvent: address may be "" (looked up then); why says who or what
// ended it.
func (s *Server) revokedEvent(g storage.MCPGrant, address, why string) {
	if address == "" {
		if m, ok := s.o.Backend.Directory().MailboxByStorageID(g.StorageID); ok {
			address = m.Address
		}
	}
	s.o.Backend.RecordEvent(config.Event{Kind: EventRevoked, StorageID: g.StorageID, Address: address,
		Detail: describe(g) + " was disconnected: " + why})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// oauthError answers an error of the token, registration or revocation
// endpoint (RFC 6749 5.2, RFC 7591 3.2.2).
func oauthError(w http.ResponseWriter, status int, code, desc string) {
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Basic realm="mail"`)
	}
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}
