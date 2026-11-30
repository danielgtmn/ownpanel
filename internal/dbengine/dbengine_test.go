package dbengine

import (
	"net/url"
	"regexp"
	"slices"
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

func TestMongoDBListensOnlyOnItsSocket(t *testing.T) {
	e := MongoDB
	local := strings.Join(e.ServerArgs(512<<20, false), " ") + " "
	for _, want := range []string{"--auth ", "--bind_ip " + e.Socket + "/" + e.SocketName + " ", "--filePermissions 0777 ", "--dbpath " + e.DataDir + " ", "--wiredTigerCacheSizeGB 0.25 "} {
		if !strings.Contains(local, want) {
			t.Errorf("args %q lack %q", local, want)
		}
	}
	if strings.Contains(local, "tls") || strings.Contains(local, "0.0.0.0") || strings.Contains(local, "bind_ip_all") {
		t.Errorf("not only the socket: %q", local)
	}
	if img, ok := e.Image("8.0"); !ok || !strings.Contains(img, "mongo:8.0@sha256:") {
		t.Errorf("image of 8.0: %q", img)
	}
	// The password only from the container's variables, never as text
	// of a command.
	for _, cmd := range [][]string{e.Ready, e.Dump, e.Restore} {
		s := strings.Join(cmd, " ")
		if !strings.Contains(s, "$MONGO_INITDB_ROOT_PASSWORD") && !strings.Contains(s, "process.env.MONGO_INITDB_ROOT_PASSWORD") {
			t.Errorf("%q does not read the password from the environment", s)
		}
		if strings.Contains(s, "--password") || strings.Contains(s, "-p ") {
			t.Errorf("%q has a password option", s)
		}
	}
	if !strings.Contains(e.Restore[2], "--archive --drop") || !strings.Contains(e.Dump[2], "mongodump --config") {
		t.Error("dump or restore is not of a whole archive")
	}
	if e.Env["MONGO_INITDB_ROOT_USERNAME"] != "root" || e.Password[0] != "MONGO_INITDB_ROOT_PASSWORD" {
		t.Error("the root user is not made by the image")
	}
}

func TestMongoDBPublicRequiresTLS(t *testing.T) {
	e := MongoDB
	if e.Port != 27017 || !e.KeyWithCert || !e.SocketTLS || !slices.Equal(e.TLSFiles(), []string{"server.pem"}) {
		t.Fatalf("incomplete: %+v", e)
	}
	pub := e.ServerArgs(512<<20, true)
	args := strings.Join(pub, " ") + " "
	for _, want := range []string{
		"--tlsMode requireTLS ", "--tlsCertificateKeyFile " + e.TLS + "/" + e.KeyFile + " ",
		"--bind_ip " + e.Socket + "/" + e.SocketName + ",0.0.0.0 ", "--tlsDisabledProtocols TLS1_0,TLS1_1 ",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("public args %q lack %q", args, want)
		}
	}
	if n := slices.Index(pub, "--bind_ip"); n < 0 || slices.Index(pub[n+1:], "--bind_ip") >= 0 {
		t.Errorf("--bind_ip not exactly once: %q", args)
	}
	// The scripts' socket URL is the same the apps get.
	if !strings.Contains(e.Ready[2], "'mongodb://"+url.PathEscape(e.Socket+"/"+e.SocketName)+"/?authSource=admin'") {
		t.Errorf("the scripts connect elsewhere: %s", e.Ready[2])
	}
	if !strings.Contains(e.Ready[2], "[ -e "+e.TLS+"/"+e.KeyFile+" ]") {
		t.Error("the scripts do not use TLS while the database is exposed")
	}
}

func TestMongoDBURL(t *testing.T) {
	raw := MongoDB.URL("/run/ownpanel/db/shop-db", "shop", "shop", "p@ss/w:rd?&")
	want := "mongodb://shop:p%40ss%2Fw%3Ard%3F&@%2Frun%2Fownpanel%2Fdb%2Fshop-db%2Fmongodb-27017.sock/shop?authSource=admin"
	if raw != want {
		t.Fatalf("\n got %s\nwant %s", raw, want)
	}
	if pub := MongoDB.PublicURL("/run/ownpanel/db/shop-db", "shop", "shop", "pw"); !strings.HasSuffix(pub, "/shop?authSource=admin&tls=true&tlsInsecure=true") {
		t.Errorf("public: %s", pub)
	}
	if Postgres.PublicURL("/s", "d", "u", "p") != Postgres.URL("/s", "d", "u", "p") {
		t.Error("postgres' URL changes when exposed")
	}
}

func TestMongoDBPasswordAndRestore(t *testing.T) {
	pw := "abcdefghijklmnopqrstuvwxyz-_09"
	in, ok := MongoDB.PasswordInput(pw)
	if !ok || string(in) != pw+"\n" {
		t.Fatalf("%q %v", in, ok)
	}
	if _, ok := MongoDB.PasswordInput(pw + "'"); ok {
		t.Error("a password with a quote taken")
	}
	s := strings.Join(MongoDB.SetPassword, " ")
	if strings.Contains(s, pw) || !strings.Contains(s, "readFileSync(0") || !strings.Contains(s, "process.env.MONGO_INITDB_ROOT_PASSWORD") {
		t.Errorf("set password: %s", s)
	}
	if !strings.Contains(MongoDB.Restore[2], "--nsExclude 'admin.system.users'") {
		t.Error("a restore would bring back the users and their passwords")
	}
}

func TestEnginesNameTheirUsers(t *testing.T) {
	for _, n := range Names() {
		e, _ := Get(n)
		if e.Label == "" || e.Superuser == "" || e.Database == "" {
			t.Errorf("%s: label %q, superuser %q, database %q", n, e.Label, e.Superuser, e.Database)
		}
	}
	if u := MongoDB.URL("/s", MongoDB.Database, MongoDB.Superuser, "pw"); !strings.HasPrefix(u, "mongodb://root:pw@") || !strings.Contains(u, "/app?authSource=admin") {
		t.Errorf("mongodb url %s", u)
	}
}

func TestCacheSize(t *testing.T) {
	for mem, want := range map[int64]string{256 << 20: "0.25", 1 << 30: "0.25", 1536 << 20: "0.25", 2 << 30: "0.5", 3 << 30: "1", 8 << 30: "3.5", 1792 << 20: "0.375"} {
		if got := cacheSizeGB(mem); got != want {
			t.Errorf("%d MiB: %s, want %s", mem>>20, got, want)
		}
	}
	if Postgres.CacheArg != "" || len(Postgres.ServerArgs(1<<30, false)) != len(Postgres.Args) {
		t.Error("postgres got a cache size")
	}
}
