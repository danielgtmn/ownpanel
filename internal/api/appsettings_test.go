package api

import (
	"context"
	"crypto/rand"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/deploy"
	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/panzerschrank"
)

// The variables of a running app through the API: secret values are never
// in an answer, an error or the activity log.
func TestAppVariablesRoute(t *testing.T) {
	const secret = "s3cr3t-acme-key-9f8e7d"
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "ownpanel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	key := make([]byte, panzerschrank.KeySize)
	rand.Read(key)
	box, _ := panzerschrank.New(key)
	svc, err := panel.New(panel.Config{
		Store: st, Deploys: &deploy.Manager{Base: filepath.Join(dir, "sites")}, Web: nopWeb{},
		Caddy:         caddy.Options{AdminListen: "127.0.0.1:2019", TLSMode: caddy.TLSOff, HTTPPort: 8080, HTTPSPort: 8443},
		SetupCodeFile: filepath.Join(dir, "setup-code"), Secrets: box,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureSetupCode(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, h: (&Server{Panel: svc}).Handler(), svc: svc, st: st, code: filepath.Join(dir, "setup-code")}
	e.cookie = e.setup("root", "root-password-1")
	root, _ := st.UserByName(context.Background(), "root")
	if _, err := st.CreateAppSite(context.Background(), "shop", nil, root.ID, store.SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60}, 0); err != nil {
		t.Fatal(err)
	}
	all := ""
	rec := e.as("PUT", "/api/sites/shop/app/variables", `{"variables":[{"name":"API_KEY","value":"`+secret+`","secret":true},{"name":"MODE","value":"production"}]}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `{"name":"API_KEY","secret":true}`) || !strings.Contains(rec.Body.String(), `{"name":"MODE","value":"production","secret":false}`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	all += rec.Body.String()
	rec = e.as("PUT", "/api/sites/shop/app/settings", `{"health_path":"/","health_timeout_seconds":30,"port":4000}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"port":4000`) || !strings.Contains(rec.Body.String(), `"API_KEY"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	all += rec.Body.String()
	// Leaving the port out keeps it.
	rec = e.as("PUT", "/api/sites/shop/app/settings", `{"health_path":"/","health_timeout_seconds":40}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"port":4000`) {
		t.Fatalf("port left out: %d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{
		`{"variables":[{"name":"PORT","value":"` + secret + `"}]}`,
		`{"variables":[{"name":"NEW","secret":true}]}`,
		`{"variables":[{"name":"A","value":"` + secret + `\n"}]}`,
	} {
		rec := e.as("PUT", "/api/sites/shop/app/variables", bad)
		if rec.Code != 400 {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Body)
		}
		all += rec.Body.String()
	}
	// Making the secret plain without sending its value would show it.
	rec = e.as("PUT", "/api/sites/shop/app/variables", `{"variables":[{"name":"API_KEY"}]}`)
	if rec.Code != 400 {
		t.Errorf("secret made plain without a value: %d %s", rec.Code, rec.Body)
	}
	all += rec.Body.String()
	if rec := e.as("PUT", "/api/sites/nope/app/variables", `{"variables":[]}`); rec.Code != 404 {
		t.Errorf("missing site: %d", rec.Code)
	}
	for _, path := range []string{"/api/sites/shop", "/api/sites", "/api/activity"} {
		rec := e.as("GET", path, "")
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		all += rec.Body.String()
	}
	if strings.Contains(all, secret) {
		t.Fatalf("the secret was shown: %s", all)
	}
	if !strings.Contains(all, "secret variables API_KEY") {
		t.Error("no activity entry naming the variable")
	}
}
