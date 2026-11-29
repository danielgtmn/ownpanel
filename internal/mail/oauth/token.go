package oauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// maxFormBytes bounds a request to the token and revocation endpoints.
const maxFormBytes = 16 << 10

// errGrantEnded: the grant's mailbox changed its password, was removed or
// made shared; check functions return it and the grant is ended.
var errGrantEnded = errors.New("grant ended")

func readForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") || r.ParseForm() != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "Send the parameters as a form (application/x-www-form-urlencoded).")
		return false
	}
	for k, v := range r.PostForm {
		if len(v) > 1 && k != "resource" {
			oauthError(w, http.StatusBadRequest, "invalid_request", "A parameter was sent twice.")
			return false
		}
	}
	return true
}

// clientID is the program calling: client_id in the form, or the user of
// HTTP Basic (programs that send their id that way; there are no secrets
// to check, every program is public).
func clientID(r *http.Request) string {
	if id := r.PostForm.Get("client_id"); id != "" {
		return id
	}
	if u, _, ok := r.BasicAuth(); ok {
		if id, err := url.QueryUnescape(u); err == nil {
			return id
		}
	}
	return ""
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

func (s *Server) newTokens() (access, refresh string, t storage.MCPTokens) {
	access, refresh = newSecret(accessPrefix), newSecret(refreshPrefix)
	now := s.o.Now()
	return access, refresh, storage.MCPTokens{Access: hash(access), Refresh: hash(refresh),
		AccessExpires: now.Add(AccessTTL), RefreshExpires: now.Add(RefreshTTL)}
}

// token exchanges codes and refresh tokens (RFC 6749 4.1.3, 6).
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if !readForm(w, r) {
		return
	}
	id := clientID(r)
	if id == "" {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "client_id is missing.")
		return
	}
	dir := s.o.Backend.Directory()
	if _, ok := checkResource(dir, r.PostForm["resource"]); !ok {
		oauthError(w, http.StatusBadRequest, "invalid_target", "Tokens are issued for "+Resource(dir)+" only.")
		return
	}
	st := s.o.Backend.Store()
	access, refresh, t := s.newTokens()
	var g storage.MCPGrant
	var err error
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		code, verifier, redirect := r.PostForm.Get("code"), r.PostForm.Get("code_verifier"), r.PostForm.Get("redirect_uri")
		if code == "" || len(code) > 256 {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "The code is not valid.")
			return
		}
		var bad string
		g, err = st.RedeemMCPCode(r.Context(), hash(code), s.o.Now(), func(g storage.MCPGrant) error {
			switch {
			case g.ClientID != id:
				bad = "The code was issued to another program."
			case (redirect != "" || g.RedirectGiven) && redirect != g.RedirectURI:
				bad = "redirect_uri differs from the one of the authorization request."
			case !verifierOK(verifier, g.Challenge):
				bad = "The code_verifier does not match the code_challenge."
			default:
				if _, ok := bound(dir, g); !ok {
					bad = "The mailbox changed; connect again."
				}
			}
			if bad != "" {
				return errGrantEnded
			}
			return nil
		}, t)
		switch {
		case bad != "":
			oauthError(w, http.StatusBadRequest, "invalid_grant", bad)
			return
		case errors.Is(err, storage.ErrMCPInvalid), errors.Is(err, storage.ErrMCPReused):
			if errors.Is(err, storage.ErrMCPReused) && g.Active {
				s.revokedEvent(g, "", "a code was used twice")
			}
			oauthError(w, http.StatusBadRequest, "invalid_grant", "The code is not valid, expired or was used already.")
			return
		case err != nil:
			s.serverError(w, "redeem a code", err)
			return
		}
		if m, ok := bound(dir, g); ok {
			s.grantedEvent(m, g)
			s.notice(r.Context(), m, g)
		}
	case "refresh_token":
		rt := r.PostForm.Get("refresh_token")
		if rt == "" || len(rt) > 256 {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "The refresh token is not valid.")
			return
		}
		g, err = st.RefreshMCPToken(r.Context(), hash(rt), s.o.Now(), RefreshGrace, func(g storage.MCPGrant) error {
			if g.ClientID != id {
				return storage.ErrMCPInvalid
			}
			if _, ok := bound(dir, g); !ok {
				return errGrantEnded
			}
			return nil
		}, t)
		switch {
		case errors.Is(err, errGrantEnded):
			s.endGrant(r.Context(), g, "the mailbox's password changed, or it was removed or made shared")
			oauthError(w, http.StatusBadRequest, "invalid_grant", "The connection has ended; connect again.")
			return
		case errors.Is(err, storage.ErrMCPReused):
			s.revokedEvent(g, "", "a refresh token was used twice")
			oauthError(w, http.StatusBadRequest, "invalid_grant", "The refresh token was used before; the connection has ended. Connect again.")
			return
		case errors.Is(err, storage.ErrMCPInvalid):
			oauthError(w, http.StatusBadRequest, "invalid_grant", "The refresh token is not valid or expired.")
			return
		case err != nil:
			s.serverError(w, "refresh", err)
			return
		}
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "Only authorization_code and refresh_token are offered.")
		return
	}
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, tokenResponse{AccessToken: access, TokenType: "Bearer", ExpiresIn: int64(AccessTTL.Seconds()),
		RefreshToken: refresh, Scope: Scope})
}

// endGrant deletes a grant whose mailbox no longer holds it.
func (s *Server) endGrant(ctx context.Context, g storage.MCPGrant, why string) {
	if g.ID == "" {
		return
	}
	ended, ok, err := s.o.Backend.Store().DeleteMCPGrant(ctx, g.StorageID, g.ID)
	if err != nil {
		s.log.Error("mail: end a connection", "err", err)
		return
	}
	if ok && ended.Active {
		s.revokedEvent(ended, "", why)
	}
}

// verifierOK: SHA-256 of the verifier (43 to 128 unreserved characters) is
// the challenge (RFC 7636 4.6).
func verifierOK(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	for i := 0; i < len(verifier); i++ {
		if c := verifier[i]; !b64url(c) && c != '.' && c != '~' {
			return false
		}
	}
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

// revoke (RFC 7009): a refresh token ends its grant, an access token
// itself. Unknown tokens are not an error.
func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	if !readForm(w, r) {
		return
	}
	id := clientID(r)
	if id == "" {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "client_id is missing.")
		return
	}
	if tok := r.PostForm.Get("token"); tok != "" && len(tok) <= 256 {
		g, ended, err := s.o.Backend.Store().RevokeMCPToken(r.Context(), hash(tok), id)
		if err != nil {
			s.serverError(w, "revoke", err)
			return
		}
		if ended {
			s.revokedEvent(g, "", "the program disconnected itself")
		}
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) serverError(w http.ResponseWriter, what string, err error) {
	s.log.Error("mail: connected programs: "+what, "err", err)
	oauthError(w, http.StatusInternalServerError, "server_error", "Something went wrong on the server.")
}

// Access is what a valid access token allows.
type Access struct {
	GrantID   string
	StorageID string
	Rights    Rights
}

// Errors of Verify.
var ErrInvalidToken = errors.New("the access token is not valid")

// Verify checks an access token for /mcp: known, not expired, of an
// active grant whose mailbox still has the password it had at consent
// (else the grant ends now) and may be used from AI programs (else
// ErrNotAllowed; the grant stays).
func (s *Server) Verify(ctx context.Context, token string) (Access, error) {
	if !IsToken(token) || len(token) > 256 {
		return Access{}, ErrInvalidToken
	}
	st := s.o.Backend.Store()
	now := s.o.Now()
	g, ok, err := st.MCPAccess(ctx, hash(token), now)
	if errors.Is(err, storage.ErrMCPReused) {
		s.revokedEvent(g, "", "a token replaced by a concurrent refresh was used")
		return Access{}, ErrInvalidToken
	}
	if err != nil {
		return Access{}, err
	}
	if !ok {
		return Access{}, ErrInvalidToken
	}
	dir := s.o.Backend.Directory()
	m, ok := bound(dir, g)
	if !ok {
		s.endGrant(ctx, g, "the mailbox's password changed, or it was removed or made shared")
		return Access{}, ErrInvalidToken
	}
	if !dir.MayUseAI(m) {
		return Access{}, ErrNotAllowed
	}
	if now.Sub(g.Used) >= touchEvery {
		if err := st.TouchMCPGrant(ctx, g.ID, now); err != nil {
			s.log.Error("mail: record use of a connection", "err", err)
		}
	}
	return Access{GrantID: g.ID, StorageID: g.StorageID, Rights: Rights(g.Rights).Normalize()}, nil
}

// Connection is a connected program as the account page lists it.
type Connection struct {
	ID           string
	Name         string
	SelfReported bool
	Host         string
	Rights       Rights
	Created      time.Time
	LastUsed     time.Time
}

// Connections lists the active grants of a mailbox.
func (s *Server) Connections(ctx context.Context, storageID string) ([]Connection, error) {
	list, err := s.o.Backend.Store().MCPGrants(ctx, storageID)
	if err != nil {
		return nil, err
	}
	dir := s.o.Backend.Directory()
	out := make([]Connection, 0, len(list))
	for _, g := range list {
		if _, ok := bound(dir, g); !ok {
			s.endGrant(ctx, g, "the mailbox's password changed, or it was removed or made shared")
			continue
		}
		out = append(out, Connection{ID: g.ID, Name: g.Name, SelfReported: g.SelfReported, Host: g.Host,
			Rights: Rights(g.Rights).Normalize(), Created: g.Created, LastUsed: g.Used})
	}
	return out, nil
}

// Disconnect ends a grant of the mailbox m (the person removed it on the
// account page). ok is false when m has no such grant.
func (s *Server) Disconnect(ctx context.Context, m *config.Mailbox, id string) (bool, error) {
	g, ok, err := s.o.Backend.Store().DeleteMCPGrant(ctx, m.StorageID, id)
	if err != nil || !ok {
		return false, err
	}
	if g.Active {
		s.revokedEvent(g, m.Address, "removed on the mailbox's page")
	}
	return true, nil
}
