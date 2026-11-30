// Package api is the HTTP front door of the panel: it authenticates
// requests, decodes them, calls the panel service and encodes the result.
// Permissions are decided by the panel service, not here.
package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// MaxUploadBytes caps the size of an uploaded archive.
const MaxUploadBytes = 512 << 20

// maxJSONBytes caps request bodies that are JSON.
const maxJSONBytes = 1 << 20

// The session secret is kept in SecureSessionCookie when the panel is
// reached over HTTPS: the prefix makes the browser insist on Secure, Path=/
// and no Domain, so no other host or plain-HTTP page can set or overwrite
// it. Over plain HTTP (local development) it is SessionCookie, which is also
// the name older versions used everywhere.
const (
	SessionCookie       = "ownpanel_session"
	SecureSessionCookie = "__Host-ownpanel_session"
)

// A sign-in that waits for a two-factor code keeps its one-time token in
// PendingCookie (SecurePendingCookie over HTTPS, see SecureSessionCookie)
// for a few minutes. It is not a session: it only works for
// POST /api/login/two-factor.
const (
	PendingCookie       = "ownpanel_pending"
	SecurePendingCookie = "__Host-ownpanel_pending"
)

// CSRFHeader must be sent (with value "1") on every changing request that
// is authenticated by the session cookie. Other sites cannot set custom
// headers without a CORS preflight, which this API never allows.
const CSRFHeader = "X-Ownpanel-Request"

// BuildHeader carries Server.Build on every API answer, signed in or not:
// the web app reloads itself when it changes (after an update), so nobody
// keeps working with an outdated page.
const BuildHeader = "X-Ownpanel-Build"

// Server exposes the panel service over HTTP.
type Server struct {
	Panel *panel.Service
	// Build names the embedded web app (webui.Build); "" sends no
	// BuildHeader.
	Build string
}

// routeGroups registers every group of routes. A new group is a new file
// with a method like these, added here.
var routeGroups = []func(*Server, *http.ServeMux){
	(*Server).sessionRoutes,
	(*Server).accountRoutes,
	(*Server).oauthRoutes,
	(*Server).tokenRoutes,
	(*Server).siteRoutes,
	(*Server).userRoutes,
	(*Server).activityRoutes,
	(*Server).uploadRoutes,
	(*Server).dnsRoutes,
	(*Server).domainRoutes,
	(*Server).settingsRoutes,
	(*Server).redirectRoutes,
	(*Server).updateRoutes,
	(*Server).backupRoutes,
	(*Server).githubRoutes,
	(*Server).sourceRoutes,
	(*Server).siteBuildRoutes,
	(*Server).buildRoutes,
	(*Server).appRoutes,
	(*Server).appDataRoutes,
	(*Server).databaseRoutes,
	(*Server).templateRoutes,
}

// Handler returns the API routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, register := range routeGroups {
		register(s, mux)
	}
	// Anything else below /api/ is a JSON 404, like every other API error.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "no such API endpoint")
	})
	// The few routes reached without a session or token (GitHub's
	// deliveries, the OAuth endpoints sesam serves) bypass authenticate, matched by method and exact path;
	// everything else goes through it unchanged.
	outer := http.NewServeMux()
	s.webhookRoutes(outer)
	s.oauthSesamRoutes(outer)
	s.appPreviewRoutes(outer)
	outer.Handle("/", s.authenticate(mux))
	return apiHeaders(s.Build, outer)
}

// apiContentSecurityPolicy is sent with every API answer. They are data,
// never a page, so nothing in them may load or run and no page may frame
// them. A route with a better reason (the site icon) sets its own.
const apiContentSecurityPolicy = "default-src 'none'; frame-ancestors 'none'"

func apiHeaders(build string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", apiContentSecurityPolicy)
		if build != "" {
			h.Set(BuildHeader, build)
		}
		h.Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

type actorKey struct{}

// actorOf returns the authenticated actor, or the zero Actor (which the
// panel refuses with Unauthenticated).
func actorOf(r *http.Request) panel.Actor {
	a, _ := r.Context().Value(actorKey{}).(panel.Actor)
	return a
}

// authenticate resolves the actor: a bearer token first, else the session
// cookie. A wrong token is refused right away; a stale cookie just means
// nobody is signed in. Changing requests by cookie must pass the CSRF
// checks.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var actor panel.Actor
		if h := r.Header.Get("Authorization"); h != "" {
			token, ok := strings.CutPrefix(h, "Bearer ")
			if !ok {
				writeError(w, http.StatusUnauthorized, "the Authorization header must be \"Bearer <access token>\"")
				return
			}
			a, err := s.Panel.TokenActor(r.Context(), strings.TrimSpace(token))
			if err != nil {
				writeFailure(w, err)
				return
			}
			actor = a
		} else if secret := sessionSecret(w, r); secret != "" {
			a, err := s.Panel.SessionActor(r.Context(), secret)
			if err == nil {
				actor = a
			} else if panel.KindOf(err) != panel.Unauthenticated {
				writeFailure(w, err)
				return
			}
		}

		if r.Method != http.MethodGet && r.Method != http.MethodHead && actor.Via != panel.ViaToken {
			if origin := r.Header.Get("Origin"); origin != "" && !sameHost(origin, r.Host) {
				writeError(w, http.StatusForbidden, "requests from other web sites are not allowed")
				return
			}
			if actor.Via == panel.ViaSession && r.Header.Get(CSRFHeader) != "1" {
				writeError(w, http.StatusForbidden, "this request is missing the "+CSRFHeader+" header")
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, actor)))
	})
}

func sameHost(origin, host string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, host)
}

// peerIsLoopback: only a proxy on this machine (Caddy) is trusted to set
// X-Forwarded-* headers.
func peerIsLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ClientIP is clientIP for other packages (panel.Config.ClientIP).
func ClientIP(r *http.Request) string { return clientIP(r) }

// clientIP is the direct peer, or the last X-Forwarded-For entry (the one
// the local proxy added) when the peer is loopback.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if peerIsLoopback(r) {
		if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
			parts := strings.Split(xff[len(xff)-1], ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				return last
			}
		}
	}
	return host
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || (r.Header.Get("X-Forwarded-Proto") == "https" && peerIsLoopback(r))
}

// sessionCookieName is the cookie that holds the session for r.
func sessionCookieName(r *http.Request) string {
	if isHTTPS(r) {
		return SecureSessionCookie
	}
	return SessionCookie
}

// sessionSecret returns the session cookie value of r, or "". Over HTTPS a
// cookie under the old name is ignored and removed: it was set without the
// protection of the prefix.
func sessionSecret(w http.ResponseWriter, r *http.Request) string {
	if isHTTPS(r) {
		if _, err := r.Cookie(SessionCookie); err == nil {
			writeSessionCookie(w, SessionCookie, "", -1, true)
		}
	}
	c, err := r.Cookie(sessionCookieName(r))
	if err != nil {
		return ""
	}
	return c.Value
}

func writeSessionCookie(w http.ResponseWriter, name, value string, maxAge int, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
	})
}

// setSessionCookie stores the session secret. The cookie may live as long
// as a session can; the panel ends idle sessions earlier.
func setSessionCookie(w http.ResponseWriter, r *http.Request, secret string) {
	writeSessionCookie(w, sessionCookieName(r), secret, int(panel.SessionLifetime/time.Second), isHTTPS(r))
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	writeSessionCookie(w, sessionCookieName(r), "", -1, isHTTPS(r))
}

// pendingCookieName is the cookie that holds a waiting sign-in for r.
func pendingCookieName(r *http.Request) string {
	if isHTTPS(r) {
		return SecurePendingCookie
	}
	return PendingCookie
}

func setPendingCookie(w http.ResponseWriter, r *http.Request, token string, ttl time.Duration) {
	writeSessionCookie(w, pendingCookieName(r), token, max(int(ttl/time.Second), 1), isHTTPS(r))
}

func clearPendingCookie(w http.ResponseWriter, r *http.Request) {
	writeSessionCookie(w, pendingCookieName(r), "", -1, isHTTPS(r))
}

// decodeJSON reads a JSON body into v; on failure it answers 400 with
// example as a hint and returns false.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any, example string) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBytes)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "request body must be JSON like "+example)
		return false
	}
	return true
}

// writeFailure maps a service error to an HTTP answer. Internal errors are
// logged, never sent to the client.
func writeFailure(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch panel.KindOf(err) {
	case panel.NotFound:
		status = http.StatusNotFound
	case panel.Invalid:
		status = http.StatusBadRequest
	case panel.Conflict:
		status = http.StatusConflict
	case panel.NotSynced:
		status = http.StatusBadGateway
	case panel.Forbidden:
		status = http.StatusForbidden
	case panel.Unauthenticated:
		status = http.StatusUnauthorized
	case panel.Throttled:
		status = http.StatusTooManyRequests
	case panel.Unavailable:
		status = http.StatusBadGateway
	case panel.TooLarge:
		status = http.StatusRequestEntityTooLarge
	case panel.NoSpace:
		status = http.StatusInsufficientStorage
	default:
		slog.Error("request failed", "err", err)
		writeError(w, status, "something went wrong on the server")
		return
	}
	if uses := panel.UsesOf(err); uses != nil {
		writeJSON(w, status, map[string]any{"error": capitalize(err.Error()), "code": errorCode(err), "uses": uses})
		return
	}
	if code := errorCode(err); code != "" {
		writeErrorCode(w, status, err.Error(), code)
		return
	}
	writeError(w, status, err.Error())
}

// errorCode is the "code" answered with err: its own, or not_applied for a
// change that is saved while the web server catches up (502, like an
// outside service that failed, which has no code).
func errorCode(err error) string {
	if code := panel.CodeOf(err); code != "" {
		return code
	}
	if panel.KindOf(err) == panel.NotSynced {
		return panel.CodeNotApplied
	}
	return ""
}

// writeErrorCode is writeError with a machine-readable "code".
func writeErrorCode(w http.ResponseWriter, status int, msg, code string) {
	writeJSON(w, status, map[string]string{"error": capitalize(msg), "code": code})
}

// capitalize: messages are shown to people as they are; Go errors start lowercase.
func capitalize(msg string) string {
	if msg == "" {
		return msg
	}
	return strings.ToUpper(msg[:1]) + msg[1:]
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	// Messages are shown to people as they are; Go errors start lowercase.
	if msg != "" {
		msg = strings.ToUpper(msg[:1]) + msg[1:]
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

// answer writes v with status, or the failure (a change that was saved but
// not applied yet is a NotSynced failure, 502, like in the other areas).
func answer(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, status, v)
}
