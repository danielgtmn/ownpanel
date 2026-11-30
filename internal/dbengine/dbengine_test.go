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

func TestPostgresPublicRequiresTLS(t *testing.T) {
	e := Postgres
	if e.Port != 5432 || !strings.HasPrefix(e.TLS, "/run/") || e.CertFile == "" || e.KeyFile == "" || e.HBAFile == "" {
		t.Fatalf("incomplete: %+v", e)
	}
	args := strings.Join(e.PublicArgs, " ") + " "
	for _, want := range []string{
		"listen_addresses=* ", "ssl=on ", "ssl_min_protocol_version=TLSv1.2 ",
		"ssl_cert_file=" + e.TLS + "/" + e.CertFile + " ",
		"ssl_key_file=" + e.TLS + "/" + e.KeyFile + " ",
		"hba_file=" + e.TLS + "/" + e.HBAFile + " ",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("public args %q lack %q", args, want)
		}
	}
	// Every line of the hba either asks for a password over the socket,
	// for TLS and a password over the network, or refuses.
	for _, line := range strings.Split(strings.TrimSpace(e.HBA), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		method := f[len(f)-1]
		switch f[0] {
		case "local", "hostssl":
			if method != "scram-sha-256" {
				t.Errorf("hba line %q does not ask for a password", line)
			}
		case "hostnossl":
			if method != "reject" {
				t.Errorf("hba line %q lets connections without TLS in", line)
			}
		default:
			t.Errorf("hba line %q: plain host lines must not exist", line)
		}
	}
	if !strings.Contains(e.HBA, "hostnossl all all all reject") {
		t.Error("connections without TLS are not refused")
	}
}

func TestPasswordInput(t *testing.T) {
	pw := "abcdefghijklmnopqrstuvwxyz-_09"
	in, ok := Postgres.PasswordInput(pw)
	if !ok || string(in) != "SET log_statement = 'none';\nSET log_min_error_statement = panic;\nSET log_min_duration_statement = -1;\nALTER ROLE postgres WITH PASSWORD '"+pw+"';\n" {
		t.Fatalf("%q %v", in, ok)
	}
	for _, bad := range []string{"", "short", pw + "'", pw + `\`, pw + ";", pw + " ", pw + "\n", pw + "é"} {
		if _, ok := Postgres.PasswordInput(bad); ok {
			t.Errorf("%q taken", bad)
		}
	}
}

// A dump carries no password: restoring one must not change the
// superuser's password (psql's \connect during the restore logs in with
// the current one).
func TestPostgresDumpHasNoPasswords(t *testing.T) {
	if !strings.Contains(strings.Join(Postgres.Dump, " "), "--no-role-passwords") {
		t.Errorf("dump %v carries the passwords of roles", Postgres.Dump)
	}
}
