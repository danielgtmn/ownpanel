package api

import "net/http"

// OAuth for programs like MCP connectors (see internal/panel/oauth.go).
// sesam serves the endpoints programs call themselves (token, revoke,
// introspect, register: no cookie, any origin) and the authorize endpoint
// the browser opens. The endpoints of the consent page and the account
// settings are the panel's own, behind its session and request checks.

// oauthSesamPaths are served by sesam's handler, outside authenticate.
var oauthSesamPaths = []string{
	"/api/auth/oauth2/authorize",
	"/api/auth/oauth2/token",
	"/api/auth/oauth2/revoke",
	"/api/auth/oauth2/introspect",
	"/api/auth/oauth2/register",
}

func (s *Server) oauthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/auth/oauth2/request", s.oauthRequest)
	mux.HandleFunc("POST /api/auth/oauth2/consent", s.oauthConsent)
	mux.HandleFunc("GET /api/auth/oauth2/consents", s.oauthConsents)
	mux.HandleFunc("POST /api/auth/oauth2/consents/revoke", s.revokeOAuthConsent)
}

// oauthSesamRoutes mounts sesam's OAuth endpoints. Without OAuth (no panel
// domain at startup) they answer 404 like any unknown endpoint.
func (s *Server) oauthSesamRoutes(outer *http.ServeMux) {
	for _, p := range oauthSesamPaths {
		outer.HandleFunc(p, s.oauthSesam)
	}
}

func (s *Server) oauthSesam(w http.ResponseWriter, r *http.Request) {
	oa := s.Panel.OAuth()
	if oa == nil {
		writeError(w, http.StatusNotFound, "no such API endpoint")
		return
	}
	if r.URL.Path == "/api/auth/oauth2/authorize" {
		// The panel's own sign-in is what counts, never a cookie under
		// sesam's name (one could be set from another host over HTTP).
		ctx := s.Panel.WithSession(r.Context(), sessionSecret(w, r))
		r = r.Clone(ctx)
		r.Header.Del("Cookie")
	}
	oa.Handler.ServeHTTP(w, r)
}

// WellKnownHandler serves the documents programs read to find out how to
// get access (RFC 8414 and RFC 9728), at the root of the site. Without
// OAuth it answers 404.
func (s *Server) WellKnownHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oa := s.Panel.OAuth()
		if oa == nil {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			w.Header().Set("Allow", "GET, HEAD, OPTIONS")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case oa.Plugin.MetadataPath():
			oa.Plugin.Metadata().ServeHTTP(w, r)
		// The MCP endpoint is the only protected resource, so its document
		// is also at the place programs try when the path form is missing.
		case oa.Plugin.ResourceMetadataPath(oa.MCP.Resource), "/.well-known/oauth-protected-resource":
			oa.Plugin.ResourceMetadata(oa.MCP).ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

func (s *Server) oauthRequest(w http.ResponseWriter, r *http.Request) {
	req, err := s.Panel.OAuthRequest(r.Context(), actorOf(r), r.URL.Query().Get("id"))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
}

func (s *Server) oauthConsent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Request string `json:"request"`
		Accept  bool   `json:"accept"`
	}
	if !decodeJSON(w, r, &body, `{"request": "…", "accept": true}`) {
		return
	}
	to, err := s.Panel.DecideOAuth(r.Context(), actorOf(r), body.Request, body.Accept)
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"redirect_to": to})
}

func (s *Server) oauthConsents(w http.ResponseWriter, r *http.Request) {
	list, err := s.Panel.OAuthConsents(r.Context(), actorOf(r))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"consents": list})
}

func (s *Server) revokeOAuthConsent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ClientID string `json:"client_id"`
	}
	if !decodeJSON(w, r, &body, `{"client_id": "…"}`) {
		return
	}
	if err := s.Panel.RevokeOAuthConsent(r.Context(), actorOf(r), body.ClientID); err != nil {
		writeFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
