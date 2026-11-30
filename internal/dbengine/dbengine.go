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
	"strconv"
)

// Engine is one database engine.
type Engine struct {
	// Name is how the panel names the engine ("postgres"), Label the
	// product's name as people know it ("PostgreSQL").
	Name  string
	Label string
	// Superuser is who apps connect as (the superuser the image makes,
	// with the password of Password), Database the database they use.
	Superuser, Database string
	Versions            []Version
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
	// entrypoint stays. ServerArgs is the whole command.
	Args []string
	// LocalArgs follow Args when the database is not exposed (for options
	// the server does not take twice, like MongoDB's --bind_ip).
	LocalArgs []string
	// CacheArg, when set, is the option the server's cache size is given
	// with, in GB: the app service adds it with a size derived from the
	// version's memory limit (cacheSizeGB). MongoDB would otherwise size
	// its cache from the machine's memory.
	CacheArg string
	// NoImageVolumes: the image's VOLUMEs are not mounted at all (MongoDB
	// declares them below /data, the data folder's mount, where nothing
	// else may be mounted; its files are in DataDir).
	NoImageVolumes bool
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
	// HBAFile with the content HBA; a name that is empty is no file.
	// KeyWithCert: the key file holds the key followed by the certificate
	// (MongoDB's --tlsCertificateKeyFile). PublicArgs follow Args when the
	// database is exposed (instead of LocalArgs; later options win).
	Port                       int
	TLS                        string
	CertFile, KeyFile, HBAFile string
	KeyWithCert                bool
	HBA                        string
	PublicArgs                 []string
	// SetPassword is the command that changes the superuser's password
	// (#241): it reads one statement from its standard input, which
	// PasswordInput makes. The new password is never on a command line.
	SetPassword []string
	// SocketTLS: while exposed, the server demands TLS on its socket too
	// (MongoDB knows no exception for it), so PublicURL connects with TLS
	// and without checking the certificate: the socket is the service's
	// own mount, there is nobody in between to authenticate.
	SocketTLS bool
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
	Name:      "postgres",
	Label:     "PostgreSQL",
	Superuser: "postgres",
	Database:  "postgres",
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
	case "mongodb":
		// Read by the fixed script as it is (ValidPassword: letters,
		// digits, - and _ only).
		return []byte(pw + "\n"), true
	}
	return nil, false
}

// MongoDB is MongoDB with the official image. It listens only on its
// socket (--bind_ip with the socket's path: no TCP port at all), asks
// every connection for a password (--auth, the root user made by the
// image's entrypoint at the first start) and keeps its files in
// /data/mongodb. On amd64, MongoDB 5 and later need a processor with AVX;
// on arm64 one with ARMv8.2-A.
//
// Readiness, dump and restore are fixed shell scripts: the password is
// read from the container's variables inside it (mongosh's script; a
// configuration file in the container's /tmp for the database tools,
// removed when they end), never on a command line. While the database is
// exposed they connect over the socket with TLS, like the apps
// (SocketTLS).
var MongoDB = Engine{
	Name:      "mongodb",
	Label:     "MongoDB",
	Superuser: "root",
	// Apps keep their collections here; the users are in admin.
	Database: "app",
	Versions: []Version{
		{Major: "8.0", Image: "docker.io/library/mongo:8.0@sha256:479e85ced54ffb8a40dade1dcde2da2a9ae858515b9415e9cc54bfb8f0575d01"},
	},
	// The image's mongodb user: its entrypoint switches to it only as
	// root, which with every capability dropped it could not.
	User:       "999:999",
	UID:        999,
	Socket:     "/run/mongodb",
	SocketName: "mongodb-27017.sock",
	DataDir:    "/data/mongodb",
	// mongod does not make its data folder (PostgreSQL's entrypoint
	// does): a fixed shell makes it in the data folder (writable for the
	// app's ids), then hands over to the image's entrypoint with mongod.
	Args: []string{
		"sh", "-c", `mkdir -p -m 0700 /data/mongodb && exec /usr/local/bin/docker-entrypoint.sh "$@"`, "mongod",
		"mongod",
		"--dbpath", "/data/mongodb",
		"--auth",
		// The socket can be connected to by the apps' ids (the folder
		// decides who reaches it, the password who gets in).
		"--filePermissions", "0777",
		// Journal files of 20 MB instead of 100 MB: MongoDB keeps one in
		// use and one made ahead, which would take 200 MB of a small
		// data limit before anything is stored.
		"--wiredTigerEngineConfigString", "log=(file_max=20MB)",
	},
	// The socket only. At the first start the entrypoint runs a server
	// without --auth to make the root user: it replaces --bind_ip with
	// 127.0.0.1 in the container, so that server has no socket in the
	// mounted folder and no app reaches it.
	LocalArgs: []string{"--bind_ip", "/run/mongodb/mongodb-27017.sock"},
	CacheArg:  "--wiredTigerCacheSizeGB",
	// Its VOLUMEs are /data/db and /data/configdb.
	NoImageVolumes: true,
	Env: map[string]string{
		"MONGO_INITDB_ROOT_USERNAME": "root",
		// mongosh keeps its history below the home folder; the image's
		// (/data/db) is not writable.
		"HOME": "/tmp",
	},
	Password: []string{"MONGO_INITDB_ROOT_PASSWORD"},
	// The entrypoint's first server (the one that makes the root user)
	// has no socket in the mounted folder, so only the server started for
	// good can be ready.
	Ready: []string{"sh", "-c", mongoURI + `
exec mongosh --quiet --norc "$u" --eval 'const a = db.getSiblingDB("admin"); a.auth("root", process.env.MONGO_INITDB_ROOT_PASSWORD); quit(a.runCommand({ping: 1}).ok === 1 ? 0 : 1)'
`},
	Dump: []string{"sh", "-c", mongoURI + mongoToolsConfig + `
mongodump --config "$f" --uri "$u" --archive --quiet
`},
	// A dump of every database, each collection replaced by the dump's.
	// The users and roles (all kept in admin) are left as they are: an
	// archive from before a password reset would bring the old password of
	// root back, and the tools log in with the current one. Users an app
	// made itself are not restored (as PostgreSQL's dumps carry no
	// passwords of roles).
	Restore: []string{"sh", "-c", mongoURI + mongoToolsConfig + `
mongorestore --config "$f" --uri "$u" --archive --drop --quiet --nsExclude 'admin.system.users' --nsExclude 'admin.system.roles' --nsExclude 'admin.system.version'
`},
	// The new password of root comes on standard input (PasswordInput),
	// never on a command line; mongosh logs in with the current one from
	// the container's variables.
	SetPassword: []string{"sh", "-c", mongoURI + `
exec mongosh --quiet --norc "$u" --eval 'const a = db.getSiblingDB("admin"); a.auth("root", process.env.MONGO_INITDB_ROOT_PASSWORD); const p = require("fs").readFileSync(0, "utf8").trim(); a.changeUserPassword("root", p); quit(0)'
`},

	Port:        27017,
	TLS:         "/run/ownpanel/tls",
	KeyFile:     "server.pem",
	KeyWithCert: true,
	SocketTLS:   true,
	// Every connection needs TLS (on the socket too: SocketTLS) and a
	// password. Without a file of trusted authorities mongod refuses to
	// start with TLS; the system's are taken, and clients need no
	// certificate of their own.
	PublicArgs: []string{
		"--bind_ip", "/run/mongodb/mongodb-27017.sock,0.0.0.0",
		"--tlsMode", "requireTLS",
		"--tlsCertificateKeyFile", "/run/ownpanel/tls/server.pem",
		"--tlsDisabledProtocols", "TLS1_0,TLS1_1",
		"--tlsAllowConnectionsWithoutCertificates",
		"--setParameter", "tlsUseSystemCA=true",
	},
}

// mongoURI starts MongoDB's scripts: u is the socket (mongosh logs in
// itself), with TLS while the database is exposed (its TLS folder is
// mounted only then).
const mongoURI = `set -eu
u='mongodb://%2Frun%2Fmongodb%2Fmongodb-27017.sock/?authSource=admin'
if [ -e /run/ownpanel/tls/server.pem ]; then u="$u&tls=true&tlsInsecure=true"; fi`

// mongoToolsConfig makes u the socket as root and writes the root
// password into a configuration file of the database tools (f, only for
// the server's user, removed at the end): the tools read it from no
// variable, and on the command line every user of the server would see
// it.
const mongoToolsConfig = `
u="mongodb://root@${u#mongodb://}"
umask 077
f=$(mktemp)
trap 'rm -f "$f"' EXIT
printf "password: '%s'\n" "$(printf %s "$MONGO_INITDB_ROOT_PASSWORD" | sed "s/'/''/g")" > "$f"`

var engines = []Engine{Postgres, MongoDB}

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

// ServerArgs is the command of a database version: Args, then LocalArgs
// or (exposed) PublicArgs, then the cache size for a memory limit of
// memoryBytes when the engine has a CacheArg.
func (e Engine) ServerArgs(memoryBytes int64, public bool) []string {
	out := slices.Clone(e.Args)
	if public {
		out = append(out, e.PublicArgs...)
	} else {
		out = append(out, e.LocalArgs...)
	}
	if e.CacheArg != "" && memoryBytes > 0 {
		out = append(out, e.CacheArg, cacheSizeGB(memoryBytes))
	}
	return out
}

// cacheSizeGB is MongoDB's own rule for its cache, applied to the memory
// limit instead of the machine's memory: half of what is above 1 GiB, at
// least 256 MiB (its smallest).
func cacheSizeGB(memoryBytes int64) string {
	mib := (memoryBytes>>20 - 1024) / 2
	mib = max(mib, 256)
	return strconv.FormatFloat(float64(mib)/1024, 'f', -1, 64)
}

// TLSFiles are the names of the files in the TLS folder.
func (e Engine) TLSFiles() []string {
	var out []string
	for _, f := range []string{e.CertFile, e.KeyFile, e.HBAFile} {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

// URL is the connection URL for an app that has the socket folder of a
// database mounted at mount, for database db as user with password.
//
// PostgreSQL: the host is "localhost" with the folder in the host
// parameter, which libpq, node-postgres and Prisma all take. MongoDB: the
// host is the socket's path, percent-encoded, the user's database admin.
func (e Engine) URL(mount, db, user, password string) string {
	return e.url(mount, db, user, password, false)
}

// PublicURL is URL while the database is exposed on a public port: for
// an engine with SocketTLS it asks for TLS on the socket.
func (e Engine) PublicURL(mount, db, user, password string) string {
	return e.url(mount, db, user, password, e.SocketTLS)
}

func (e Engine) url(mount, db, user, password string, tls bool) string {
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
	case "mongodb":
		q := "authSource=admin"
		if tls {
			q += "&tls=true&tlsInsecure=true"
		}
		return "mongodb://" + url.UserPassword(user, password).String() + "@" +
			url.PathEscape(mount+"/"+e.SocketName) + "/" + url.PathEscape(db) + "?" + q
	}
	return ""
}
