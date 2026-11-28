package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/panzerschrank"

	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/deploy"
	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/store"
)

func newTwoFactorEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "ownpanel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, err := panzerschrank.OpenKeyFile(filepath.Join(dir, panzerschrank.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := panel.New(panel.Config{
		Store:         st,
		Deploys:       &deploy.Manager{Base: filepath.Join(dir, "sites")},
		Web:           nopWeb{},
		Caddy:         caddy.Options{AdminListen: "127.0.0.1:2019", TLSMode: caddy.TLSOff, HTTPPort: 8080, HTTPSPort: 8443},
		SetupCodeFile: filepath.Join(dir, "setup-code"),
		Secrets:       box,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureSetupCode(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, h: (&Server{Panel: svc}).Handler(), svc: svc, st: st, code: filepath.Join(dir, "setup-code")}
	e.cookie = e.setup("root", "root-password-1")
	return e
}

func totpNow(t *testing.T, secret string) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimRight(secret, "=")))
	if err != nil {
		t.Fatal(err)
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(time.Now().Unix()/30))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[off:])&0x7fffffff)%1_000_000)
}

func cookieOf(rec interface{ Result() *http.Response }, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestTwoFactorOverHTTP(t *testing.T) {
	e := newTwoFactorEnv(t)

	rec := e.do(req{method: "GET", path: "/api/account/two-factor", cookie: e.cookie})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("status: %d %s", rec.Code, rec.Body)
	}
	// Changing routes need the CSRF header like every other.
	if rec := e.do(req{method: "POST", path: "/api/account/two-factor/setup", cookie: e.cookie}); rec.Code != 403 {
		t.Fatalf("setup without header: %d", rec.Code)
	}
	rec = e.as("POST", "/api/account/two-factor/setup", "")
	if rec.Code != 200 {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body)
	}
	setup := decode[struct {
		Secret string   `json:"secret"`
		URI    string   `json:"uri"`
		QR     []string `json:"qr"`
	}](t, rec)
	if setup.Secret == "" || len(setup.QR) == 0 {
		t.Fatalf("setup: %+v", setup)
	}
	rec = e.as("POST", "/api/account/two-factor/enable", `{"code":"000000"}`)
	if rec.Code != 401 || !strings.Contains(rec.Body.String(), `"code":"invalid_code"`) {
		t.Fatalf("wrong code: %d %s", rec.Code, rec.Body)
	}
	rec = e.as("POST", "/api/account/two-factor/enable", `{"code":"`+totpNow(t, setup.Secret)+`"}`)
	if rec.Code != 200 {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body)
	}
	codes := decode[struct {
		Codes []string `json:"backup_codes"`
	}](t, rec).Codes
	if len(codes) != 10 {
		t.Fatalf("codes: %v", codes)
	}

	// Sign-in: 202 and a short-lived cookie the page cannot read, no session.
	rec = e.do(req{method: "POST", path: "/api/login", body: `{"name":"root","password":"root-password-1"}`})
	if rec.Code != 202 || !strings.Contains(rec.Body.String(), `"code":"two_factor_required"`) {
		t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	if c := cookieOf(rec, SessionCookie); c != nil {
		t.Fatalf("session cookie set before the code: %+v", c)
	}
	pending := cookieOf(rec, PendingCookie)
	if pending == nil || pending.Value == "" || !pending.HttpOnly || pending.MaxAge <= 0 || pending.MaxAge > 600 {
		t.Fatalf("pending cookie: %+v", pending)
	}
	withPending := map[string]string{"Cookie": PendingCookie + "=" + pending.Value}

	// Without the cookie the sign-in is unknown.
	rec = e.do(req{method: "POST", path: "/api/login/two-factor", body: `{"code":"` + codes[0] + `"}`})
	if rec.Code != 401 || !strings.Contains(rec.Body.String(), `"code":"sign_in_expired"`) {
		t.Fatalf("no cookie: %d %s", rec.Code, rec.Body)
	}
	rec = e.do(req{method: "POST", path: "/api/login/two-factor", body: `{"code":"000000"}`, headers: withPending})
	if rec.Code != 401 || !strings.Contains(rec.Body.String(), `"code":"invalid_code"`) {
		t.Fatalf("wrong code: %d %s", rec.Code, rec.Body)
	}
	rec = e.do(req{method: "POST", path: "/api/login/two-factor", body: `{"code":"` + codes[0] + `"}`, headers: withPending})
	if rec.Code != 200 {
		t.Fatalf("backup code: %d %s", rec.Code, rec.Body)
	}
	session := sessionCookie(t, rec)
	if c := cookieOf(rec, PendingCookie); c == nil || c.MaxAge >= 0 {
		t.Fatalf("pending cookie not cleared: %+v", c)
	}
	rec = e.do(req{method: "GET", path: "/api/session", cookie: session})
	if !strings.Contains(rec.Body.String(), `"name":"root"`) || !strings.Contains(rec.Body.String(), `"two_factor":true`) {
		t.Fatalf("session: %s", rec.Body)
	}

	// New backup codes, then off.
	rec = e.do(req{method: "POST", path: "/api/account/two-factor/backup-codes", body: `{"code":"` + codes[1] + `"}`, cookie: session, csrf: true})
	if rec.Code != 200 {
		t.Fatalf("new codes: %d %s", rec.Code, rec.Body)
	}
	fresh := decode[struct {
		Codes []string `json:"backup_codes"`
	}](t, rec).Codes
	rec = e.do(req{method: "POST", path: "/api/account/two-factor/disable", body: `{"code":"` + fresh[0] + `"}`, cookie: session, csrf: true})
	if rec.Code != 204 {
		t.Fatalf("disable: %d %s", rec.Code, rec.Body)
	}
	rec = e.do(req{method: "POST", path: "/api/login", body: `{"name":"root","password":"root-password-1"}`})
	if rec.Code != 200 {
		t.Fatalf("login after off: %d %s", rec.Code, rec.Body)
	}
}

func TestTwoFactorResetOverHTTP(t *testing.T) {
	e := newTwoFactorEnv(t)
	rec := e.as("POST", "/api/users", `{"name":"bob","password":"bob-password-1","role":"member"}`)
	if rec.Code != 201 {
		t.Fatalf("user: %d %s", rec.Code, rec.Body)
	}
	bob := decode[panel.User](t, rec)
	rec = e.do(req{method: "POST", path: "/api/login", body: `{"name":"bob","password":"bob-password-1"}`})
	bobSession := sessionCookie(t, rec)
	rec = e.do(req{method: "POST", path: "/api/account/two-factor/setup", cookie: bobSession, csrf: true})
	secret := decode[struct {
		Secret string `json:"secret"`
	}](t, rec).Secret
	rec = e.do(req{method: "POST", path: "/api/account/two-factor/enable", body: `{"code":"` + totpNow(t, secret) + `"}`, cookie: bobSession, csrf: true})
	if rec.Code != 200 {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body)
	}
	rec = e.as("GET", "/api/users", "")
	if !strings.Contains(rec.Body.String(), `"name":"bob","email":"","role":"member"`) || !strings.Contains(rec.Body.String(), `"two_factor":true`) {
		t.Fatalf("users: %s", rec.Body)
	}
	// Members cannot reset anyone.
	if rec := e.do(req{method: "DELETE", path: "/api/users/" + bob.ID + "/two-factor", cookie: bobSession, csrf: true}); rec.Code != 403 {
		t.Fatalf("member reset: %d", rec.Code)
	}
	rec = e.as("DELETE", "/api/users/"+bob.ID+"/two-factor", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"two_factor":false`) {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do(req{method: "POST", path: "/api/login", body: `{"name":"bob","password":"bob-password-1"}`}); rec.Code != 200 {
		t.Fatalf("login after reset: %d %s", rec.Code, rec.Body)
	}
}

// Over HTTPS the waiting sign-in uses the __Host- cookie, and wrong codes
// are limited.
func TestTwoFactorPendingCookieOverHTTPSAndLimit(t *testing.T) {
	e := newTwoFactorEnv(t)
	rec := e.as("POST", "/api/account/two-factor/setup", "")
	secret := decode[struct {
		Secret string `json:"secret"`
	}](t, rec).Secret
	if rec := e.as("POST", "/api/account/two-factor/enable", `{"code":"`+totpNow(t, secret)+`"}`); rec.Code != 200 {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body)
	}
	rec = e.do(req{method: "POST", path: "/api/login", body: `{"name":"root","password":"root-password-1"}`, tls: true})
	if rec.Code != 202 {
		t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	pending := cookieOf(rec, SecurePendingCookie)
	if pending == nil || !pending.Secure || pending.Path != "/" || pending.Domain != "" || !pending.HttpOnly {
		t.Fatalf("pending cookie over HTTPS: %+v", pending)
	}
	if cookieOf(rec, PendingCookie) != nil {
		t.Fatal("plain pending cookie set over HTTPS")
	}
	withPending := map[string]string{"Cookie": SecurePendingCookie + "=" + pending.Value}
	// The cookie of plain HTTP does not count over HTTPS.
	rec = e.do(req{method: "POST", path: "/api/login/two-factor", body: `{"code":"000000"}`, tls: true,
		headers: map[string]string{"Cookie": PendingCookie + "=" + pending.Value}})
	if !strings.Contains(rec.Body.String(), `"code":"sign_in_expired"`) {
		t.Fatalf("plain cookie over HTTPS: %d %s", rec.Code, rec.Body)
	}
	for i := range 5 {
		rec = e.do(req{method: "POST", path: "/api/login/two-factor", body: `{"code":"000000"}`, tls: true, headers: withPending})
		if rec.Code != 401 {
			t.Fatalf("wrong code %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	rec = e.do(req{method: "POST", path: "/api/login/two-factor", body: `{"code":"000000"}`, tls: true, headers: withPending})
	if rec.Code != 429 {
		t.Fatalf("after 5 wrong codes: %d %s", rec.Code, rec.Body)
	}
}
