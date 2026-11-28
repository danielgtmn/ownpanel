package panel

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/panzerschrank"

	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/deploy"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// newServiceWithSecrets is newService with the panel's key, which
// two-factor sign-in needs.
func newServiceWithSecrets(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	st := openSQLite(t, dir)
	st.NewUserID = countingIDs()
	box, err := panzerschrank.OpenKeyFile(filepath.Join(dir, panzerschrank.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Config{
		Store:   st,
		Deploys: &deploy.Manager{Base: filepath.Join(dir, "sites")},
		Web:     &fakeWeb{},
		Caddy: caddy.Options{
			AdminListen: "127.0.0.1:2019", StorageDir: filepath.Join(dir, "caddy"),
			TLSMode: caddy.TLSOff, HTTPPort: 8080, HTTPSPort: 8443,
		},
		SetupCodeFile: filepath.Join(dir, "setup-code"),
		Secrets:       box,
	})
	if err != nil {
		t.Fatal(err)
	}
	addUser(t, svc, admin.Name, store.RoleAdmin)
	return svc
}

// totp is the code of an authenticator app for secret at t (RFC 6238,
// SHA-1, 6 digits, 30 seconds).
func totp(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimRight(secret, "=")))
	if err != nil {
		t.Fatal(err)
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(at.Unix()/30))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1_000_000)
}

func signedIn(t *testing.T, svc *Service, c Credentials) Actor {
	t.Helper()
	_, secret, err := svc.Login(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.SessionActor(context.Background(), secret)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// pendingLogin signs in with the password and returns the waiting sign-in.
func pendingLogin(t *testing.T, svc *Service, c Credentials) string {
	t.Helper()
	_, secret, err := svc.Login(context.Background(), c)
	var step *TwoFactorRequired
	if !errors.As(err, &step) || step.Pending == "" || secret != "" {
		t.Fatalf("login with two-factor on: %q %v", secret, err)
	}
	return step.Pending
}

func TestTwoFactorSignIn(t *testing.T) {
	svc := newServiceWithSecrets(t)
	clk := withClock(svc)
	ctx := context.Background()
	if _, err := svc.CreateUser(ctx, admin, alice); err != nil {
		t.Fatal(err)
	}
	creds := Credentials{Name: "alice", Password: "alice-password-1", ClientIP: "1.2.3.4"}
	a := signedIn(t, svc, creds)

	st, err := svc.TwoFactorStatus(ctx, a)
	if err != nil || st.Enabled {
		t.Fatalf("status before: %+v %v", st, err)
	}
	// Turning it on needs the setup first, and a session.
	_, err = svc.EnableTwoFactor(ctx, a, "123456")
	wantKind(t, err, Conflict)
	_, err = svc.StartTwoFactor(ctx, Actor{UserID: a.UserID, Name: a.Name, Via: ViaToken})
	wantKind(t, err, Forbidden)

	setup, err := svc.StartTwoFactor(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(setup.URI, "otpauth://totp/") || !strings.Contains(setup.URI, "issuer=ownpanel") || !strings.Contains(setup.URI, "alice") {
		t.Fatalf("uri %q", setup.URI)
	}
	if len(setup.QR) < 21 || len(setup.QR[0]) != len(setup.QR) || strings.Trim(setup.QR[0], "01") != "" {
		t.Fatalf("qr: %d rows", len(setup.QR))
	}
	_, err = svc.EnableTwoFactor(ctx, a, "000000")
	if KindOf(err) != Unauthenticated || CodeOf(err) != CodeInvalidCode {
		t.Fatalf("wrong code: %v", err)
	}
	codes, err := svc.EnableTwoFactor(ctx, a, totp(t, setup.Secret, clk.now()))
	if err != nil {
		t.Fatal(err)
	}
	if len(codes.Codes) != 10 {
		t.Fatalf("backup codes: %v", codes.Codes)
	}
	if me, err := svc.Me(ctx, a); err != nil || !me.TwoFactor {
		t.Fatalf("me: %+v %v", me, err)
	}
	_, err = svc.StartTwoFactor(ctx, a)
	wantKind(t, err, Conflict)

	// The password alone no longer signs in.
	pending := pendingLogin(t, svc, creds)
	// A wrong code, an unknown waiting sign-in.
	_, _, err = svc.LoginTwoFactor(ctx, pending, "000000", creds)
	if CodeOf(err) != CodeInvalidCode {
		t.Fatalf("wrong code: %v", err)
	}
	_, _, err = svc.LoginTwoFactor(ctx, "nope", "123456", creds)
	if CodeOf(err) != CodeSignInExpired {
		t.Fatalf("unknown pending: %v", err)
	}
	// The code of the period used to turn it on works only once; the next
	// period's does.
	_, _, err = svc.LoginTwoFactor(ctx, pending, totp(t, setup.Secret, clk.now()), creds)
	if CodeOf(err) != CodeInvalidCode {
		t.Fatalf("used code: %v", err)
	}
	clk.advance(30 * time.Second)
	u, secret, err := svc.LoginTwoFactor(ctx, pending, totp(t, setup.Secret, clk.now()), creds)
	if err != nil || secret == "" || u.Name != "alice" {
		t.Fatalf("code: %+v %v", u, err)
	}
	// The waiting sign-in is used up.
	clk.advance(30 * time.Second)
	_, _, err = svc.LoginTwoFactor(ctx, pending, totp(t, setup.Secret, clk.now()), creds)
	if CodeOf(err) != CodeSignInExpired {
		t.Fatalf("pending used twice: %v", err)
	}

	// A backup code works once, with spaces for dashes and in any case.
	pending = pendingLogin(t, svc, creds)
	if _, _, err := svc.LoginTwoFactor(ctx, pending, strings.ToUpper(strings.ReplaceAll(codes.Codes[0], "-", " ")), creds); err != nil {
		t.Fatal(err)
	}
	pending = pendingLogin(t, svc, creds)
	if _, _, err := svc.LoginTwoFactor(ctx, pending, codes.Codes[0], creds); CodeOf(err) != CodeInvalidCode {
		t.Fatalf("used backup code: %v", err)
	}
	if st, _ := svc.TwoFactorStatus(ctx, a); st.BackupCodesLeft != 9 {
		t.Fatalf("left: %+v", st)
	}

	// Waiting sign-ins end after a few minutes.
	clk.advance(6 * time.Minute)
	if _, _, err := svc.LoginTwoFactor(ctx, pending, codes.Codes[1], creds); CodeOf(err) != CodeSignInExpired {
		t.Fatalf("expired: %v", err)
	}

	// New backup codes replace the old ones.
	fresh, err := svc.NewBackupCodes(ctx, a, codes.Codes[1])
	if err != nil || len(fresh.Codes) != 10 {
		t.Fatalf("new codes: %v %v", fresh, err)
	}
	pending = pendingLogin(t, svc, creds)
	if _, _, err := svc.LoginTwoFactor(ctx, pending, codes.Codes[2], creds); CodeOf(err) != CodeInvalidCode {
		t.Fatalf("old backup code: %v", err)
	}

	// Turning it off needs a code.
	err = svc.DisableTwoFactor(ctx, a, "")
	wantKind(t, err, Invalid)
	if err := svc.DisableTwoFactor(ctx, a, fresh.Codes[0]); err != nil {
		t.Fatal(err)
	}
	if _, secret, err := svc.Login(ctx, creds); err != nil || secret == "" {
		t.Fatalf("login after turning off: %v", err)
	}
}

func TestTwoFactorResetByAdmin(t *testing.T) {
	svc := newServiceWithSecrets(t)
	clk := withClock(svc)
	ctx := context.Background()
	created, err := svc.CreateUser(ctx, admin, alice)
	if err != nil {
		t.Fatal(err)
	}
	creds := Credentials{Name: "alice", Password: "alice-password-1", ClientIP: "1.2.3.4"}
	a := signedIn(t, svc, creds)
	setup, err := svc.StartTwoFactor(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnableTwoFactor(ctx, a, totp(t, setup.Secret, clk.now())); err != nil {
		t.Fatal(err)
	}
	users, err := svc.Users(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		if u.TwoFactor != (u.Name == "alice") {
			t.Fatalf("list: %+v", u)
		}
	}

	// Only admins reset it.
	_, err = svc.ResetTwoFactor(ctx, a, created.ID)
	wantKind(t, err, Forbidden)
	_, err = svc.ResetTwoFactor(ctx, admin, "nobody")
	wantKind(t, err, NotFound)
	// Not for the own account: that needs a code.
	_, err = svc.ResetTwoFactor(ctx, admin, admin.UserID)
	wantKind(t, err, Forbidden)
	u, err := svc.ResetTwoFactor(ctx, admin, created.ID)
	if err != nil || u.TwoFactor {
		t.Fatalf("reset: %+v %v", u, err)
	}
	if _, secret, err := svc.Login(ctx, creds); err != nil || secret == "" {
		t.Fatalf("login after reset: %v", err)
	}
	// Resetting again changes nothing.
	if _, err := svc.ResetTwoFactor(ctx, admin, created.ID); err != nil {
		t.Fatal(err)
	}
}

// Access tokens never go through the sign-in, so two-factor sign-in does
// not stop them.
func TestTwoFactorLeavesTokensAlone(t *testing.T) {
	svc := newServiceWithSecrets(t)
	clk := withClock(svc)
	ctx := context.Background()
	if _, err := svc.CreateUser(ctx, admin, alice); err != nil {
		t.Fatal(err)
	}
	a := signedIn(t, svc, Credentials{Name: "alice", Password: "alice-password-1", ClientIP: "1.2.3.4"})
	tok, err := svc.CreateToken(ctx, a, "ci", "write", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	setup, err := svc.StartTwoFactor(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnableTwoFactor(ctx, a, totp(t, setup.Secret, clk.now())); err != nil {
		t.Fatal(err)
	}
	ta, err := svc.TokenActor(ctx, tok.Secret)
	if err != nil || ta.Name != "alice" {
		t.Fatalf("token after two-factor: %+v %v", ta, err)
	}
	// Managing two-factor sign-in takes a session.
	_, err = svc.TwoFactorStatus(ctx, ta)
	wantKind(t, err, Forbidden)
	err = svc.DisableTwoFactor(ctx, ta, "123456")
	wantKind(t, err, Forbidden)
}

func TestTwoFactorWithoutKey(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()
	_, err := svc.StartTwoFactor(ctx, admin)
	wantKind(t, err, Unavailable)
	if users, err := svc.Users(ctx, admin); err != nil || users[0].TwoFactor {
		t.Fatalf("users: %+v %v", users, err)
	}
}
