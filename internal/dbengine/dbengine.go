// Package dbengine holds the fixed descriptions of the database engines
// ownpanel can run (#237): which image per major version, how the server
// is started, where it puts its socket, how readiness is checked and how a
// dump is written and read back. The panel only ever names an engine; the
// app service turns the name into a container from this data. Nothing here
// is taken from the panel or from a database: every command and path is
// fixed text in this file.
//
// The package depends on nothing of ownpanel, so both the panel and the
// app service import it.
package dbengine

import (
	"net/url"
	"slices"
)

// Engine is one database engine.
type Engine struct {
	// Name is how the panel names the engine ("postgres").
	Name     string
	Versions []Version
	// User is the "uid:gid" the server runs as in its container (--user).
	// The socket folder belongs to that id of the database's range.
	User string
	// UID is the user id of User (the owner of the socket folder).
	UID int64
	// Socket is the folder in the container the server puts its socket in
	// (mounted from the app disk).
	Socket string
	// SocketName is the name of the socket in that folder.
	SocketName string
	// DataDir is below the app's data folder (apps.DataPath).
	DataDir string
	// Args replace the image's command (fixed text only); the image's
	// entrypoint stays.
	Args []string
	// Env are fixed variables of the server. A version may not set them
	// itself.
	Env map[string]string
	// Password names the variables the superuser's password is given in:
	// the first must be one of the version's secrets, the app service gives
	// the others the same value.
	Password []string
	// Ready, Dump and Restore are commands run in the container by the app
	// service (podman exec as User, fixed argv). Ready ends with 0 when the
	// server accepts connections; Dump writes the dump to stdout, Restore
	// reads one from stdin.
	Ready, Dump, Restore []string

	// Exposing the database on a public port of the server (#240).
	//
	// Port is the TCP port the server listens on in its container when it
	// is exposed. TLS is the folder in the container the service mounts
	// read-only with the files of TLSFiles: CertFile, KeyFile (the
	// server's certificate and key, the key readable only by User) and
	// HBAFile with the content HBA. PublicArgs follow Args when the
	// database is exposed (later options win).
	Port                       int
	TLS                        string
	CertFile, KeyFile, HBAFile string
	HBA                        string
	PublicArgs                 []string
	// SetPassword is the command that changes the superuser's password
	// (#241): it reads one statement from its standard input, which
	// PasswordInput makes. The new password is never on a command line.
	SetPassword []string
}

// Version is one major version of an engine.
type Version struct {
	Major string // "17"
	// Image is the reference the image is built from, pinned by digest.
	Image string
}

// Postgres is PostgreSQL with the official image. It listens only on its
// socket, asks every connection for a password (scram-sha-256, also over
// the socket: the image's default would trust every local connection) and
// keeps its files in /data/pgdata.
var Postgres = Engine{
	Name: "postgres",
	Versions: []Version{
		{Major: "17", Image: "docker.io/library/postgres:17@sha256:97fb53376be3e4fb1a8a61421daa69dcc3bf2fa39bda3259f5245f9a455af1a9"},
	},
	// The image's postgres user. With every capability dropped its
	// entrypoint cannot switch users as root, so it is started as this user.
	User:       "999:999",
	UID:        999,
	Socket:     "/run/postgresql", // the image's default (/var/run is a link to /run)
	SocketName: ".s.PGSQL.5432",
	DataDir:    "/data/pgdata",
	Args: []string{
		"postgres",
		"-c", "listen_addresses=",
		"-c", "unix_socket_directories=/run/postgresql",
		"-c", "unix_socket_permissions=0777",
	},
	Env: map[string]string{
		"PGDATA":                    "/data/pgdata",
		"POSTGRES_USER":             "postgres",
		"POSTGRES_INITDB_ARGS":      "--auth-local=scram-sha-256 --auth-host=scram-sha-256",
		"POSTGRES_HOST_AUTH_METHOD": "scram-sha-256",
	},
	Password: []string{"POSTGRES_PASSWORD", "PGPASSWORD"},
	Ready:    []string{"pg_isready", "-q", "-h", "/run/postgresql", "-U", "postgres"},
	// --no-role-passwords: a dump never carries a password. One with the
	// superuser's password of its time would set that back on restore,
	// and psql's \connect to each database (with the current password)
	// would then fail halfway through the restore. Roles an app made
	// itself come back without a password, too.
	Dump: []string{"pg_dumpall", "-h", "/run/postgresql", "-U", "postgres", "--clean", "--if-exists", "--no-role-passwords"},
	// Without ON_ERROR_STOP: a dump of pg_dumpall is meant to be restored
	// like that (creating the role it connects as always fails).
	Restore: []string{"psql", "-X", "-q", "-h", "/run/postgresql", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=0"},

	Port:     5432,
	TLS:      "/run/ownpanel/tls",
	CertFile: "cert.pem",
	KeyFile:  "key.pem",
	HBAFile:  "pg_hba.conf",
	// Connections over the network reach the server through the runtime's
	// port forwarder, so it never sees the client's address: which
	// networks may connect is root's packet filter's to decide. Every
	// connection over the network must use TLS and a password; the socket
	// of linked apps keeps asking for the password.
	HBA: "# Written by the ownpanel app service; read-only for the server.\n" +
		"local all all scram-sha-256\n" +
		"hostssl all all 0.0.0.0/0 scram-sha-256\n" +
		"hostssl all all ::/0 scram-sha-256\n" +
		"hostnossl all all all reject\n",
	PublicArgs: []string{
		"-c", "listen_addresses=*",
		"-c", "ssl=on",
		"-c", "ssl_cert_file=/run/ownpanel/tls/cert.pem",
		"-c", "ssl_key_file=/run/ownpanel/tls/key.pem",
		"-c", "ssl_min_protocol_version=TLSv1.2",
		"-c", "password_encryption=scram-sha-256",
		"-c", "hba_file=/run/ownpanel/tls/pg_hba.conf",
	},
	// Stops at the first error: the statement is all there is.
	SetPassword: []string{"psql", "-X", "-q", "-h", "/run/postgresql", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=1"},
}

// Limits of a password PasswordInput takes.
const (
	MinPasswordLen = 24
	MaxPasswordLen = 128
)

// ValidPassword tells whether a password may be set: MinPasswordLen to
// MaxPasswordLen letters, digits, - and _ (what the panel generates).
// Nothing else is accepted, so the statement PasswordInput makes cannot
// be anything but that statement.
func ValidPassword(pw string) bool {
	if len(pw) < MinPasswordLen || len(pw) > MaxPasswordLen {
		return false
	}
	for i := 0; i < len(pw); i++ {
		c := pw[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// PasswordInput is the standard input of SetPassword that gives the
// superuser the password pw; false for a password ValidPassword refuses.
func (e Engine) PasswordInput(pw string) ([]byte, bool) {
	if !ValidPassword(pw) || len(e.SetPassword) == 0 {
		return nil, false
	}
	switch e.Name {
	case "postgres":
		// The server hashes it (scram-sha-256, its default). The settings
		// before it keep the statement out of the server's log, also when
		// it fails (log_min_error_statement would quote it) or when
		// statements are logged.
		return []byte("SET log_statement = 'none';\n" +
			"SET log_min_error_statement = panic;\n" +
			"SET log_min_duration_statement = -1;\n" +
			"ALTER ROLE postgres WITH PASSWORD '" + pw + "';\n"), true
	}
	return nil, false
}

var engines = []Engine{Postgres}

// Get returns the engine called name.
func Get(name string) (Engine, bool) {
	for _, e := range engines {
		if e.Name == name {
			return e, true
		}
	}
	return Engine{}, false
}

// Names lists the engines.
func Names() []string {
	out := make([]string, len(engines))
	for i, e := range engines {
		out[i] = e.Name
	}
	return out
}

// Image returns the pinned image of a major version.
func (e Engine) Image(major string) (string, bool) {
	i := slices.IndexFunc(e.Versions, func(v Version) bool { return v.Major == major })
	if i < 0 {
		return "", false
	}
	return e.Versions[i].Image, true
}

// URL is the connection URL for an app that has the socket folder of a
// database mounted at mount, for database db as user with password. The
// host is "localhost" with the folder in the host parameter, which libpq,
// node-postgres and Prisma all take.
func (e Engine) URL(mount, db, user, password string) string {
	switch e.Name {
	case "postgres":
		u := url.URL{
			Scheme:   "postgresql",
			User:     url.UserPassword(user, password),
			Host:     "localhost",
			Path:     "/" + db,
			RawQuery: url.Values{"host": {mount}}.Encode(),
		}
		return u.String()
	}
	return ""
}
