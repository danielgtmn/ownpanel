package panel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/danielgtmn/ablage"
	"github.com/danielgtmn/sesam/v2"
	"github.com/danielgtmn/sesam/v2/plugins/password"
	"github.com/danielgtmn/sesam/v2/plugins/twofactor"

	"github.com/danielgtmn/ownpanel/internal/store"
)

// Signing in is done by sesam: its users, password hashes, sessions,
// attempt counters and reset links live in the auth_* tables, in the same
// ablage store as the panel's own data (store.Ablage). A panel user (users
// table: id, name, role) points at its sesam user with auth_user_id, a
// reference to auth_users; the panel's own references use the panel user's
// id. The panel calls sesam's Go API from its own handlers and
// keeps its own cookie and request checks (internal/api), because it is
// served on the panel domain and on the server's addresses, and the panel
// domain changes at runtime.

// The panel sends no e-mail: sesam's reset links by e-mail stay off
// (password.Options.ResetURL and sesam.Config.SendEmail unset), and an
// admin sets a new password for someone who lost theirs.

// initAuth sets up sesam on the store and moves users from before sesam
// over.
func (s *Service) initAuth(ctx context.Context) error {
	opts := password.Options{
		Identifier:           password.EmailOrUsername,
		DisableSignUp:        true,
		MinLength:            minPasswordLen,
		MaxLength:            maxPasswordLen,
		MaxAttemptsPerName:   loginMaxPerName,
		MaxAttemptsPerClient: loginMaxPerClient,
		AttemptWindow:        loginWindow,
	}
	cfg := sesam.Config{
		Store: s.store.Ablage(),
		// BaseURL, cookie and request header settings only matter for
		// sesam's own HTTP handler, which the panel uses only for OAuth
		// (oauth.go, which sets BaseURL); sign-in, cookies and request
		// checks are the panel's own.
		BaseURL: "http://localhost",
		Session: sesam.SessionConfig{IdleTimeout: SessionIdleTimeout, MaxLifetime: SessionLifetime},
		Now:     func() time.Time { return s.now() },
		// Limits of sesam's own endpoints (registering programs) count
		// per client, not per loopback address of the local web server.
		ClientIP: s.clientIP,
	}
	s.pw = password.New(opts)
	cfg.Plugins = []sesam.Plugin{s.pw}
	if s.secrets != nil {
		s.tf = twofactor.New(twofactor.Options{Box: s.secrets, Issuer: twoFactorIssuer})
		cfg.Plugins = append(cfg.Plugins, s.tf)
	}
	if base := s.oauthBaseURL(); base != "" {
		// sesam builds the addresses of its OAuth endpoints from BaseURL.
		cfg.BaseURL = base
		s.oauthBase = base
		s.oa = newOAuth(base)
		cfg.Plugins = append(cfg.Plugins, s.oa)
	}
	var err error
	if s.auth, err = sesam.New(cfg); err != nil {
		return err
	}
	// The store migrated sesam's tables with its own already; this adds
	// what the plugins declared, if anything.
	if err := s.auth.Migrate(ctx); err != nil {
		return fmt.Errorf("sign-in tables: %w", err)
	}
	return s.moveUsersToAuth(ctx)
}

// moveUsersToAuth gives every panel user from before sesam a sesam user:
// the name becomes the username, the password hash is taken over unchanged
// and running sessions are copied, so nobody has to sign in again. Each
// step can be repeated, and the panel user is only linked (and its old hash
// and sessions removed) at the end, so an interrupted run loses nothing and
// the next start finishes it. Afterwards sesam users that no panel user
// points at (left over by an interrupted run or a failed create or delete)
// are removed.
//
// Nothing here runs inside a transaction: the store has one connection
// (see store.Open).
func (s *Service) moveUsersToAuth(ctx context.Context) error {
	users, err := s.store.UnmovedUsers(ctx)
	if err != nil {
		return err
	}
	for _, u := range users {
		if err := s.moveUserToAuth(ctx, u); err != nil {
			// The user stays as it is and is tried again at the next start.
			slog.Error("could not move a user to the new sign-in", "user", u.Name, "err", err)
			continue
		}
		slog.Info("moved a user to the new sign-in", "user", u.Name)
	}
	linked, err := s.store.AuthUserIDs(ctx)
	if err != nil {
		return err
	}
	for offset := 0; ; {
		list, err := s.auth.Users(ctx, sesam.ListOptions{Limit: 100, Offset: offset})
		if err != nil {
			return err
		}
		for _, au := range list {
			if linked[au.ID] {
				offset++
				continue
			}
			if err := s.auth.DeleteUser(ctx, au.ID); err != nil {
				return err
			}
		}
		if len(list) < 100 {
			return nil
		}
	}
}

func (s *Service) moveUserToAuth(ctx context.Context, u store.UnmovedUser) error {
	au, err := s.auth.UserByUsername(ctx, u.Name)
	if errors.Is(err, sesam.ErrNotFound) {
		au, err = s.auth.CreateUser(ctx, sesam.NewUser{Username: u.Name})
	}
	if err != nil {
		return err
	}
	if u.PasswordHash != "" {
		// Setting the hash ends the sesam user's sessions; they are copied
		// (again) below.
		if err := s.pw.SetPasswordHash(ctx, au.ID, u.PasswordHash); err != nil {
			if !errors.Is(err, sesam.ErrInvalidInput) {
				return err
			}
			slog.Warn("the password of a user could not be taken over; an admin has to set a new one", "user", u.Name)
		}
	}
	now := s.now()
	sessions, err := s.store.OldSessions(ctx, u.ID, now)
	if err != nil {
		return err
	}
	for _, o := range sessions {
		// Last used: when the idle timeout started that ends it.
		seen := o.ExpiresAt.Add(-SessionIdleTimeout)
		if seen.Before(o.CreatedAt) {
			seen = o.CreatedAt
		}
		err := s.auth.ImportSession(ctx, sesam.Session{
			ID: o.ID, UserID: au.ID, CreatedAt: o.CreatedAt, ExpiresAt: o.ExpiresAt, LastSeenAt: seen,
		})
		if err != nil && !errors.Is(err, ablage.ErrDuplicate) {
			return err
		}
	}
	return s.store.LinkAuthUser(ctx, u.ID, au.ID)
}

// authUser returns the sesam user of a panel user.
func (s *Service) authUser(ctx context.Context, u store.User) (sesam.User, error) {
	if u.AuthUserID == "" {
		return sesam.User{}, errorf(Internal, "the sign-in of %s has not been set up yet; restart the panel", u.Name)
	}
	au, err := s.auth.User(ctx, u.AuthUserID)
	if err != nil {
		return sesam.User{}, newError(Internal, err)
	}
	return au, nil
}

// authUsers returns all sesam users by id.
func (s *Service) authUsers(ctx context.Context) (map[string]sesam.User, error) {
	out := map[string]sesam.User{}
	for offset := 0; ; offset += 100 {
		list, err := s.auth.Users(ctx, sesam.ListOptions{Limit: 100, Offset: offset})
		if err != nil {
			return nil, newError(Internal, err)
		}
		for _, au := range list {
			out[au.ID] = au
		}
		if len(list) < 100 {
			return out, nil
		}
	}
}

// authError turns an error of sesam into one of the panel, with the
// panel's wording.
func authError(err error) error {
	var rl *sesam.RateLimitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &rl):
		return throttled(rl.RetryAfter)
	case errors.Is(err, sesam.ErrUsernameTaken):
		return errorf(Conflict, "this user name is already taken")
	case errors.Is(err, sesam.ErrEmailTaken):
		return errorf(Conflict, "this e-mail address is already used by another person")
	case errors.Is(err, sesam.ErrInvalidToken):
		return errorf(Invalid, "this link is invalid or has expired; ask for a new one")
	case errors.Is(err, sesam.ErrWrongPassword):
		return errorf(Invalid, "the current password is wrong")
	case errors.Is(err, sesam.ErrInvalidInput):
		return errorf(Invalid, "%s", lowerFirst(strings.TrimSuffix(err.Error(), ".")))
	}
	return newError(Internal, err)
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// normalizeEmail checks an optional e-mail address: "" stays "".
func normalizeEmail(email string) (string, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return "", nil
	}
	e, err := sesam.NormalizeEmail(email)
	if err != nil {
		return "", errorf(Invalid, "enter a valid e-mail address, like name@example.com")
	}
	return e, nil
}

// throttled says how long to wait after too many attempts.
func throttled(wait time.Duration) error {
	if wait < time.Second {
		wait = time.Second
	}
	minutes := int((wait + time.Minute - 1) / time.Minute)
	unit := "minutes"
	if minutes == 1 {
		unit = "minute"
	}
	return errorf(Throttled, "too many failed attempts. Please try again in %d %s.", minutes, unit)
}

// errBusy answers when too many passwords are being checked at once.
func errBusy() error {
	return errorf(Throttled, "too many sign-in attempts right now. Please try again in a minute.")
}
