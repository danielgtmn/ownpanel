package panel

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtmn/sesam/v2"
	"github.com/danielgtmn/sesam/v2/plugins/oauthserver"

	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// Programs like hosted MCP connectors (Claude, ChatGPT, Cursor) connect
// to the panel's MCP endpoint with OAuth: sesam's oauthserver plugin is
// the authorization server, the panel serves its pages (sign-in and
// consent) and protects /mcp. The person signs in to the panel in the
// browser, agrees, and the program gets an access token for the MCP
// endpoint that acts with that person's rights.
//
// The addresses come from the panel domain at startup: sesam fixes its
// base address, the issuer and the resources when the plugin is created.
// Without a panel domain there is no OAuth (programs need a stable https
// address anyway); after the panel domain changes, OAuth uses the new one
// from the next start of ownpaneld.

// OAuthScope is the one scope programs get: the person's own rights in the
// panel. The MCP tools are not split by permission the way a program could
// ask for (the protected resource metadata lists the scopes every request
// needs, and MCP clients ask for exactly those), so a narrower scope would
// leave programs unable to change anything.
const OAuthScope = "ownpanel"

const oauthScopeText = "See and change your sites, domains, e-mail and settings, with the same rights as you"

// OAuth paths of the web app: sesam sends people to them.
const (
	OAuthLoginPath   = "/"
	OAuthConsentPath = "/oauth/consent"
)

// ViaOAuth: the actor is a program a person connected with OAuth.
const ViaOAuth = "oauth"

// oauthDeleteExpiredEvery is how often expired sign-in data (sessions,
// waiting sign-ins, OAuth codes, requests and tokens) is removed.
const oauthDeleteExpiredEvery = time.Hour

// oauthBaseURL is the address programs reach the panel at, or "" without
// a panel domain.
func (s *Service) oauthBaseURL() string {
	d := s.PanelDomain()
	if d == "" {
		return ""
	}
	scheme, port, def := "https", s.opts.HTTPSPort, 443
	if s.opts.TLSMode == caddy.TLSOff {
		scheme, port, def = "http", s.opts.HTTPPort, 80
	}
	u := url.URL{Scheme: scheme, Host: d}
	if port != 0 && port != def {
		u.Host = d + ":" + strconv.Itoa(port)
	}
	return u.String()
}

// newOAuth returns the OAuth plugin for base.
func newOAuth(base string) *oauthserver.Plugin {
	return oauthserver.New(oauthserver.Options{
		LoginURL:      OAuthLoginPath,
		ConsentURL:    OAuthConsentPath,
		Scopes:        map[string]string{OAuthScope: oauthScopeText},
		DefaultScopes: []string{OAuthScope},
		Resources:     []string{base + MCPPath},
		// Programs identify themselves by the address of a document
		// about them (on by default, how claude.ai does it); some MCP
		// clients still register themselves first.
		AllowRegistration: true,
	})
}

// MCPPath is where the MCP endpoint is served.
const MCPPath = "/mcp"

// OAuth is what the front doors need to serve OAuth; nil when it is off.
type OAuth struct {
	Plugin *oauthserver.Plugin
	// Handler serves sesam's OAuth endpoints under /api/auth/. Requests
	// to the authorize endpoint must carry the person's session in their
	// context (WithSession).
	Handler http.Handler
	// MCP protects the MCP endpoint and describes it.
	MCP oauthserver.ProtectOptions
}

// OAuth returns the OAuth setup, or nil without a panel domain at startup.
func (s *Service) OAuth() *OAuth {
	if s.oa == nil {
		return nil
	}
	return &OAuth{
		Plugin:  s.oa,
		Handler: s.auth.Handler(),
		MCP: oauthserver.ProtectOptions{
			Resource: s.oauthBase + MCPPath,
			Scopes:   []string{OAuthScope},
			Name:     "ownpanel",
		},
	}
}

// WithSession puts the session with the cookie value secret into ctx the
// way sesam's handlers look for it, so the panel's own sign-in counts for
// them. An unknown or ended session leaves ctx as it is.
func (s *Service) WithSession(ctx context.Context, secret string) context.Context {
	if secret == "" {
		return ctx
	}
	sess, au, err := s.auth.Session(ctx, secret)
	if err != nil {
		if !errors.Is(err, sesam.ErrUnauthenticated) {
			slog.Warn("could not read a session", "err", err)
		}
		return ctx
	}
	// Only people of the panel; a left-over sign-in user is nobody.
	if _, err := s.store.UserByAuthID(ctx, au.ID); err != nil {
		return ctx
	}
	return sesam.WithCurrent(ctx, sesam.Current{Session: sess, User: au})
}

// OAuthActor returns the actor of a program's access token, checked by
// oauthserver's Protect: the person's current rights.
func (s *Service) OAuthActor(ctx context.Context, acc oauthserver.Access) (Actor, error) {
	u, err := s.store.UserByAuthID(ctx, acc.User.ID)
	if errors.Is(err, store.ErrNotFound) {
		return Actor{}, errorf(Unauthenticated, "the access token is not valid")
	}
	if err != nil {
		return Actor{}, newError(Internal, err)
	}
	return Actor{
		UserID: u.ID, Name: u.Name, Admin: u.Role == store.RoleAdmin, Via: ViaOAuth,
		authUserID: u.AuthUserID, tokenName: s.programLabel(ctx, acc.ClientID), oauthClient: acc.ClientID,
	}, nil
}

// programConnected tells whether the user still lets the program with
// clientID act for them.
func (s *Service) programConnected(ctx context.Context, u store.User, clientID string) (bool, error) {
	if s.oa == nil || u.AuthUserID == "" {
		return false, nil
	}
	list, err := s.oa.Consents(ctx, u.AuthUserID)
	if err != nil {
		return false, err
	}
	for _, c := range list {
		if c.Client.ID == clientID {
			return true, nil
		}
	}
	return false, nil
}

// programLabel names a program in the activity log: the host of a program
// that describes itself at an address (its name is chosen by whoever runs
// it), else its name, else its id.
func (s *Service) programLabel(ctx context.Context, clientID string) string {
	if u, err := url.Parse(clientID); err == nil && u.Scheme == "https" && u.Host != "" {
		return u.Host
	}
	if s.oa != nil {
		if c, err := s.oa.Client(ctx, clientID); err == nil && c.Name != "" {
			return c.Name
		}
	}
	return clientID
}

func (s *Service) needOAuth() (*oauthserver.Plugin, error) {
	if s.oa == nil {
		return nil, errorf(NotFound, "connecting programs is not set up here: the panel needs a domain")
	}
	return s.oa, nil
}

// oauthError turns an error of the OAuth plugin into one of the panel.
func oauthError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, oauthserver.ErrRequestExpired):
		return errorf(NotFound, "this request has expired; start again from the program")
	case errors.Is(err, sesam.ErrNotFound):
		return errorf(NotFound, "this program has no access")
	}
	return authError(err)
}

// OAuthRequest returns a program's request for access, for the consent
// page. Only the person it was made for sees it.
func (s *Service) OAuthRequest(ctx context.Context, a Actor, id string) (oauthserver.Request, error) {
	if err := needSession(a, "connecting a program"); err != nil {
		return oauthserver.Request{}, err
	}
	oa, err := s.needOAuth()
	if err != nil {
		return oauthserver.Request{}, err
	}
	req, err := oa.PendingRequest(ctx, a.authUserID, id)
	return req, oauthError(err)
}

// DecideOAuth answers a program's request and returns where to send the
// browser: back to the program, with access or without.
func (s *Service) DecideOAuth(ctx context.Context, a Actor, id string, accept bool) (string, error) {
	if err := needSession(a, "connecting a program"); err != nil {
		return "", err
	}
	oa, err := s.needOAuth()
	if err != nil {
		return "", err
	}
	var program string
	if accept {
		// For the activity log; the request is gone after Decide.
		if req, err := oa.PendingRequest(ctx, a.authUserID, id); err == nil {
			program = s.programLabel(ctx, req.Client.ID)
		}
	}
	to, err := oa.Decide(ctx, a.authUserID, id, accept)
	if err != nil {
		return "", oauthError(err)
	}
	if accept {
		s.record(ctx, a, "account.oauth_grant", program, "")
	}
	return to, nil
}

// OAuthConsents lists the programs the actor gave access to.
func (s *Service) OAuthConsents(ctx context.Context, a Actor) ([]oauthserver.Consent, error) {
	if err := needSession(a, "seeing connected programs"); err != nil {
		return nil, err
	}
	oa, err := s.needOAuth()
	if err != nil {
		return nil, err
	}
	list, err := oa.Consents(ctx, a.authUserID)
	if err != nil {
		return nil, oauthError(err)
	}
	return list, nil
}

// RevokeOAuthConsent takes back a program's access: it can no longer use
// the panel until the person agrees again.
func (s *Service) RevokeOAuthConsent(ctx context.Context, a Actor, clientID string) error {
	if err := needSession(a, "disconnecting a program"); err != nil {
		return err
	}
	oa, err := s.needOAuth()
	if err != nil {
		return err
	}
	if strings.TrimSpace(clientID) == "" {
		return errorf(Invalid, "say which program")
	}
	program := s.programLabel(ctx, clientID)
	if err := oa.RevokeConsent(ctx, a.authUserID, clientID); err != nil {
		return oauthError(err)
	}
	s.record(ctx, a, "account.oauth_revoke", program, "")
	return nil
}

// cleanUpAuth removes expired sessions, waiting sign-ins and OAuth codes,
// requests and tokens every oauthDeleteExpiredEvery, until ctx ends; with
// them the failed installs of templates kept long enough
// (forgetOldInstalls).
func (s *Service) cleanUpAuth(ctx context.Context) {
	t := time.NewTicker(oauthDeleteExpiredEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.auth.DeleteExpired(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("could not remove expired sign-in data", "err", err)
			}
			s.forgetOldInstalls(ctx)
		}
	}
}
