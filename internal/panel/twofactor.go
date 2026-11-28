package panel

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/danielgtmn/sesam/v2"
	"github.com/danielgtmn/sesam/v2/plugins/twofactor"
	"rsc.io/qr"

	"github.com/danielgtmn/ownpanel/internal/store"
)

// Two-factor sign-in is sesam's twofactor plugin: a code from an
// authenticator app, or one of ten backup codes, after the password. The
// app secrets are sealed with the panel's key (Config.Secrets, the same
// secret.key that seals the other secrets), so without that key nobody
// with two-factor sign-in can sign in until an admin resets it.
//
// Signing in with a password then stops before the session exists: Login
// returns a *TwoFactorRequired whose Pending token the front door keeps in
// a short-lived cookie, and LoginTwoFactor finishes the sign-in with a code.
// Access tokens are not affected: they never go through sesam's sign-in.

// twoFactorIssuer is the name authenticator apps show next to the account.
const twoFactorIssuer = "ownpanel"

// TwoFactorRequired is returned by Login when the person has two-factor
// sign-in on: the password was right, the code is still missing. Pending
// identifies the waiting sign-in for LoginTwoFactor; it works for TTL.
type TwoFactorRequired struct {
	Pending string
	TTL     time.Duration
}

func (e *TwoFactorRequired) Error() string {
	return "enter the code from your authenticator app or one of your backup codes"
}

// Error codes of two-factor sign-in (Error.Code).
const (
	CodeTwoFactorRequired = "two_factor_required"
	CodeInvalidCode       = "invalid_code"
	CodeSignInExpired     = "sign_in_expired"
)

// TwoFactorStatus tells whether two-factor sign-in is on for the actor.
type TwoFactorStatus struct {
	Enabled bool `json:"enabled"`
	// BackupCodesLeft is how many backup codes are still unused.
	BackupCodesLeft int64 `json:"backup_codes_left"`
}

// TwoFactorSetup is what the person adds to an authenticator app. QR is the
// otpauth URI as a QR code: one string per row, "1" for a dark module.
type TwoFactorSetup struct {
	Secret string   `json:"secret"`
	URI    string   `json:"uri"`
	QR     []string `json:"qr"`
}

// BackupCodes are new backup codes, shown once.
type BackupCodes struct {
	Codes []string `json:"backup_codes"`
}

func (s *Service) twoFactor() (*twofactor.Plugin, error) {
	if s.tf == nil {
		return nil, errorf(Unavailable, "two-factor sign-in is not available on this server")
	}
	return s.tf, nil
}

// twoFactorError turns an error of the twofactor plugin into one of the
// panel.
func twoFactorError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, twofactor.ErrInvalidCode):
		return &Error{Kind: Unauthenticated, Msg: "the code is wrong or was already used", Code: CodeInvalidCode}
	case errors.Is(err, twofactor.ErrSignInExpired):
		return &Error{Kind: Unauthenticated, Msg: "this sign-in took too long; please sign in again", Code: CodeSignInExpired}
	case errors.Is(err, twofactor.ErrNotEnabled):
		return errorf(Conflict, "two-factor sign-in is not turned on")
	case errors.Is(err, twofactor.ErrAlreadyEnabled):
		return errorf(Conflict, "two-factor sign-in is already turned on")
	case errors.Is(err, twofactor.ErrNotSetUp):
		return errorf(Conflict, "start setting up two-factor sign-in first")
	case errors.Is(err, twofactor.ErrUnavailable):
		// The cause (usually another key file than before) is logged by
		// sesam.
		return errorf(Unavailable, "two-factor sign-in cannot be checked right now; an administrator can find the reason in the server log")
	}
	return authError(err)
}

// LoginTwoFactor finishes a sign-in that stopped with *TwoFactorRequired:
// pending is its token, code a code from the app or a backup code. It
// returns the user and the secret for the session cookie. Wrong codes are
// limited per person.
func (s *Service) LoginTwoFactor(ctx context.Context, pending, code string, c Credentials) (User, string, error) {
	tf, err := s.twoFactor()
	if err != nil {
		return User{}, "", err
	}
	if strings.TrimSpace(code) == "" {
		return User{}, "", errorf(Invalid, "enter the code from your authenticator app or one of your backup codes")
	}
	if pending == "" {
		return User{}, "", twoFactorError(twofactor.ErrSignInExpired)
	}
	au, secret, _, err := tf.VerifySignIn(ctx, pending, code, c.meta())
	if err != nil {
		return User{}, "", twoFactorError(err)
	}
	return s.finishLogin(ctx, au, secret, "with two-factor sign-in")
}

// finishLogin looks up the panel user of a new sign-in session and records
// the sign-in.
func (s *Service) finishLogin(ctx context.Context, au sesam.User, secret, detail string) (User, string, error) {
	u, err := s.store.UserByAuthID(ctx, au.ID)
	if err != nil {
		// A sign-in user without a panel user (left over, removed at the
		// next start) cannot use the panel.
		s.endSession(ctx, secret)
		if errors.Is(err, store.ErrNotFound) {
			return User{}, "", errorf(Unauthenticated, "Wrong name or password.")
		}
		return User{}, "", newError(Internal, err)
	}
	s.record(ctx, Actor{Name: u.Name}, "account.login", u.Name, detail)
	return userView(u, au), secret, nil
}

// TwoFactorStatus tells whether the actor has two-factor sign-in on and
// how many backup codes are left.
func (s *Service) TwoFactorStatus(ctx context.Context, a Actor) (TwoFactorStatus, error) {
	if err := needSession(a, "two-factor sign-in"); err != nil {
		return TwoFactorStatus{}, err
	}
	tf, err := s.twoFactor()
	if err != nil {
		return TwoFactorStatus{}, err
	}
	st, err := tf.Status(ctx, a.authUserID)
	if err != nil {
		return TwoFactorStatus{}, twoFactorError(err)
	}
	return TwoFactorStatus{Enabled: st.Enabled, BackupCodesLeft: st.BackupCodesLeft}, nil
}

// StartTwoFactor creates a new secret for the actor's authenticator app.
// Two-factor sign-in is on only after EnableTwoFactor with a code. Calling
// it again replaces a secret that was not confirmed.
func (s *Service) StartTwoFactor(ctx context.Context, a Actor) (TwoFactorSetup, error) {
	if err := needSession(a, "setting up two-factor sign-in"); err != nil {
		return TwoFactorSetup{}, err
	}
	tf, err := s.twoFactor()
	if err != nil {
		return TwoFactorSetup{}, err
	}
	au, err := s.auth.User(ctx, a.authUserID)
	if err != nil {
		return TwoFactorSetup{}, newError(Internal, err)
	}
	// The app shows the panel's user name, not the e-mail address (which
	// may change or be missing).
	au.Email = ""
	info, err := tf.Setup(ctx, au)
	if err != nil {
		return TwoFactorSetup{}, twoFactorError(err)
	}
	rows, err := qrRows(info.URI)
	if err != nil {
		return TwoFactorSetup{}, newError(Internal, err)
	}
	return TwoFactorSetup{Secret: info.Secret, URI: info.URI, QR: rows}, nil
}

// EnableTwoFactor turns two-factor sign-in on with a code from the app and
// returns the backup codes. They are shown only here.
func (s *Service) EnableTwoFactor(ctx context.Context, a Actor, code string) (BackupCodes, error) {
	if err := needSession(a, "turning on two-factor sign-in"); err != nil {
		return BackupCodes{}, err
	}
	tf, err := s.twoFactor()
	if err != nil {
		return BackupCodes{}, err
	}
	if err := needCode(code); err != nil {
		return BackupCodes{}, err
	}
	codes, err := tf.Enable(ctx, a.authUserID, code)
	if err != nil {
		return BackupCodes{}, twoFactorError(err)
	}
	s.record(ctx, a, "account.two_factor", a.Name, "two-factor sign-in turned on")
	return BackupCodes{Codes: codes}, nil
}

// DisableTwoFactor turns two-factor sign-in off. It needs a code from the
// app or a backup code, so a session left open is not enough.
func (s *Service) DisableTwoFactor(ctx context.Context, a Actor, code string) error {
	if err := needSession(a, "turning off two-factor sign-in"); err != nil {
		return err
	}
	tf, err := s.twoFactor()
	if err != nil {
		return err
	}
	if err := needCode(code); err != nil {
		return err
	}
	if err := tf.Disable(ctx, a.authUserID, code); err != nil {
		return twoFactorError(err)
	}
	s.record(ctx, a, "account.two_factor", a.Name, "two-factor sign-in turned off")
	return nil
}

// NewBackupCodes replaces the actor's backup codes after checking a code.
func (s *Service) NewBackupCodes(ctx context.Context, a Actor, code string) (BackupCodes, error) {
	if err := needSession(a, "making new backup codes"); err != nil {
		return BackupCodes{}, err
	}
	tf, err := s.twoFactor()
	if err != nil {
		return BackupCodes{}, err
	}
	if err := needCode(code); err != nil {
		return BackupCodes{}, err
	}
	codes, err := tf.RegenerateBackupCodes(ctx, a.authUserID, code)
	if err != nil {
		return BackupCodes{}, twoFactorError(err)
	}
	s.record(ctx, a, "account.two_factor", a.Name, "new backup codes")
	return BackupCodes{Codes: codes}, nil
}

// ResetTwoFactor turns two-factor sign-in off for a user who lost both the
// app and the backup codes (admins only). The admin checks who asks. Not
// for the admin's own account: turning it off there needs a code
// (DisableTwoFactor), so a session or token left somewhere is not enough.
func (s *Service) ResetTwoFactor(ctx context.Context, a Actor, userID string) (User, error) {
	if err := needAdmin(a); err != nil {
		return User{}, err
	}
	if userID == a.UserID {
		return User{}, errorf(Forbidden, "turn off your own two-factor sign-in in the account menu, with a code; another admin can do it for you")
	}
	tf, err := s.twoFactor()
	if err != nil {
		return User{}, err
	}
	u, err := s.store.User(ctx, userID)
	if err != nil {
		return User{}, storeError(err)
	}
	au, err := s.authUser(ctx, u)
	if err != nil {
		return User{}, err
	}
	on, err := tf.Enabled(ctx, au.ID)
	if err != nil {
		return User{}, newError(Internal, err)
	}
	if on {
		if err := tf.Reset(ctx, au.ID); err != nil {
			return User{}, newError(Internal, err)
		}
		s.record(ctx, a, "user.update", u.Name, "two-factor sign-in turned off")
	}
	return userView(u, au), nil
}

// twoFactorOn tells whether a sign-in user has two-factor sign-in on.
// Without the plugin nobody has.
func (s *Service) twoFactorOn(ctx context.Context, authUserID string) (bool, error) {
	if s.tf == nil || authUserID == "" {
		return false, nil
	}
	on, err := s.tf.Enabled(ctx, authUserID)
	if err != nil {
		return false, newError(Internal, err)
	}
	return on, nil
}

func needCode(code string) error {
	if strings.TrimSpace(code) == "" {
		return errorf(Invalid, "enter a code from your authenticator app or one of your backup codes")
	}
	return nil
}

// qrRows draws text as a QR code, one string per row.
func qrRows(text string) ([]string, error) {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return nil, fmt.Errorf("QR code: %w", err)
	}
	rows := make([]string, c.Size)
	var b strings.Builder
	for y := range c.Size {
		b.Reset()
		for x := range c.Size {
			if c.Black(x, y) {
				b.WriteByte('1')
			} else {
				b.WriteByte('0')
			}
		}
		rows[y] = b.String()
	}
	return rows, nil
}
