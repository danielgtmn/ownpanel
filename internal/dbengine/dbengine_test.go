package dbengine

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestEngines(t *testing.T) {
	pinned := regexp.MustCompile(`^docker\.io/library/[a-z0-9]+:[0-9.]+@sha256:[0-9a-f]{64}$`)
	for _, name := range Names() {
		e, ok := Get(name)
		if !ok || e.Name != name {
			t.Fatalf("%s: not found", name)
		}
		for _, v := range e.Versions {
			if !pinned.MatchString(v.Image) {
				t.Errorf("%s %s: image %q is not pinned", name, v.Major, v.Image)
			}
		}
		if !strings.HasPrefix(e.Socket, "/") || !strings.HasPrefix(e.DataDir, "/data/") || e.UID <= 0 || len(e.Password) == 0 {
			t.Errorf("%s: incomplete %+v", name, e)
		}
		for _, cmd := range [][]string{e.Args, e.Ready, e.Dump, e.Restore} {
			if len(cmd) == 0 {
				t.Errorf("%s: a command is missing", name)
			}
		}
		for _, p := range e.Password {
			if _, fixed := e.Env[p]; fixed {
				t.Errorf("%s: %s is fixed and a password", name, p)
			}
		}
	}
	if _, ok := Get("mysql"); ok {
		t.Error("unknown engine found")
	}
}

func TestPostgresListensOnlyOnItsSocket(t *testing.T) {
	args := strings.Join(Postgres.Args, " ")
	for _, want := range []string{"listen_addresses= ", "unix_socket_directories=" + Postgres.Socket, "unix_socket_permissions=0777"} {
		if !strings.Contains(args+" ", want) {
			t.Errorf("args %q lack %q", args, want)
		}
	}
	if !strings.Contains(Postgres.Env["POSTGRES_INITDB_ARGS"], "--auth-local=scram-sha-256") {
		t.Error("local connections would not need a password")
	}
	if img, ok := Postgres.Image("17"); !ok || !strings.Contains(img, "postgres:17@sha256:") {
		t.Errorf("image of 17: %q", img)
	}
}

func TestPostgresURL(t *testing.T) {
	raw := Postgres.URL("/run/ownpanel/db/shop-db", "shop", "shop", "p@ss/w:rd?&")
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	if u.Scheme != "postgresql" || u.Host != "localhost" || u.Path != "/shop" || u.User.Username() != "shop" || pw != "p@ss/w:rd?&" || u.Query().Get("host") != "/run/ownpanel/db/shop-db" {
		t.Fatalf("%s", raw)
	}
}
