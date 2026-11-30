// Package apps is how the panel runs apps on the server: programs of a
// site that keep running and answer requests (#32), as opposed to builds,
// which end.
//
// An app runs code nobody reviewed and accepts requests from the Internet,
// so it never runs in the panel: the panel only talks to the app service
// (`ownpaneld app-service`, package internal/apps/worker), a separate
// service running as the system user ownpanel-apps, over a Unix socket only
// the panel's user can open. This package holds what both sides share (the
// requests, the limits, the states) and the panel's side of the socket,
// Client.
//
// The interface is deliberately narrow. The panel can say: run version V of
// app A from image I (the ID of an image the service already holds), with
// these limits (never above the service's own), these environment
// variables, listening on container port P; stop it; start it again; remove
// it; how is it going; give me the end of its log. It cannot name a path on
// the server, a mount, a network, a capability, an image reference of its
// own choosing or an option of the container runtime: the service builds
// the runtime's command line from fixed text and validated numbers and
// names. The host port an app is reachable on (by Caddy only) is chosen by
// the service, never by the panel.
//
// The service keeps what should run on its own disk, so apps come back
// after the service or the server restarts without the panel; the panel's
// database stays the source of truth and tells the service again what
// should run (#143).
//
// See wiki/Security.md ("Apps") for the threat model.
package apps

import (
	"crypto/tls"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

// DefaultSocket is where ownpanel-apps.service lets the service listen.
const DefaultSocket = "/run/ownpanel-apps/apps.sock"

// StateFile is where install.sh records whether it set the app service up
// on this server, and why not. The panel reads it when the service does not
// answer.
const StateFile = "/etc/ownpanel/apps"

// Socket endpoints (see Client for their use). Answers that are not a
// success carry a plain-text reason meant for people: 400 invalid input,
// 404 unknown app version or image, 409 not possible now, 429 too many
// apps, 503 apps are unavailable on this server.
//
//	GET    /status                          Status
//	GET    /images                          []Image
//	GET    /apps                            []Instance, by app and version
//	PUT    /apps/{app}/{version}            body Spec → Instance: run it (again)
//	GET    /apps/{app}/{version}            Instance
//	POST   /apps/{app}/{version}/stop       Instance: stop it, keep it known
//	POST   /apps/{app}/{version}/start      Instance: run a stopped one again
//	DELETE /apps/{app}/{version}            204: stop it and forget it;
//	                                        ?keep=image keeps its image
//	                                        (Client.Forget)
//	GET    /apps/{app}/{version}/log        the end of its log as text;
//	                                        ?bytes=N (default 64 KB, at most 1 MB)
//	GET    /apps/{app}/{version}/log/follow the same, then new lines as they
//	                                        come (PathFollowLog, logs.go)
//	GET    /apps/{app}/dump                 the engine's dump of the running
//	                                        version of a database (Spec.Engine;
//	                                        409 for other apps), at most
//	                                        DumpLimit of its data limit
//	PUT    /apps/{app}/dump                 body: a dump → 204: restore it into
//	                                        the running version (at most the
//	                                        data limit)
//	PUT    /databases/{app}/password        body: PasswordInput → 204: the
//	                                        engine's fixed SetPassword command
//	                                        gives the superuser that password
//	                                        (dbengine.ValidPassword)
const (
	PathStatus    = "/status"
	PathImages    = "/images"
	PathApps      = "/apps"
	PathDatabases = "/databases"
)

// What the panel wants of a version (Instance.Desired).
const (
	DesiredRunning = "running"
	DesiredStopped = "stopped"
)

// States of a version of an app (Instance.State).
const (
	// StateStarting: its container is being made and started.
	StateStarting = "starting"
	// StateRunning: its container runs.
	StateRunning = "running"
	// StateRestarting: it ended without being asked to and starts again
	// after a pause that grows with every crash (Instance.RetryAt).
	StateRestarting = "restarting"
	// StateCrashLoop: it ended CrashLoopCount times within CrashLoopWindow.
	// It is still started again, at the longest pause, until it is stopped
	// or replaced; the panel shows that it keeps crashing.
	StateCrashLoop = "crash_loop"
	// StateFailed: it could not be started at all (Instance.Message says
	// why, e.g. its image is gone); tried again like a crash.
	StateFailed = "failed"
	// StateStopped: it was stopped and does not run.
	StateStopped = "stopped"
	// StatePaused: the service stopped it because the limits that keep apps
	// away from the server are not in place; it starts again once they are.
	StatePaused = "paused"
)

// Restarts after a crash: the pause starts at RestartFirst and doubles with
// every crash up to RestartMax; a version that ran RestartReset without a
// crash starts over. CrashLoopCount crashes within CrashLoopWindow are a
// crash loop.
const (
	RestartFirst    = time.Second
	RestartMax      = 5 * time.Minute
	RestartReset    = 10 * time.Minute
	CrashLoopCount  = 5
	CrashLoopWindow = 10 * time.Minute
)

// Why apps are unavailable (Status.Reason).
const (
	// UnavailableOff: an administrator turned apps off (install.sh
	// --no-apps).
	UnavailableOff = "off"
	// UnavailableSystem: the operating system, its version or the kernel
	// cannot run isolated apps.
	UnavailableSystem = "system"
	// UnavailableRuntime: the container runtime is missing, too old (older
	// than MinRuntime) or does not work for the app user.
	UnavailableRuntime = "runtime"
	// UnavailableInstall: installing the app service failed (see the
	// output of install.sh).
	UnavailableInstall = "install"
	// UnavailableLimits: processor, memory and process limits cannot be
	// enforced (the service's control group is not delegated to it).
	UnavailableLimits = "limits"
	// UnavailableDisk: the app disk with its size limits is not in place.
	UnavailableDisk = "disk"
	// UnavailableNetwork: the packet filter that keeps apps away from the
	// server's own services and private networks, and lets only the web
	// server reach them, is not active. Running apps are stopped.
	UnavailableNetwork = "network"
	// UnavailablePreparing: the service is still starting.
	UnavailablePreparing = "preparing"
	// UnavailableWorker: the app service does not answer.
	UnavailableWorker = "worker"
	// UnavailableNotConfigured: this panel was started without an app
	// service (development setups).
	UnavailableNotConfigured = "not_configured"
)

// MinRuntime is the oldest Podman apps run with (as for builds: Debian 12
// ships 4.3, Ubuntu 22.04 3.4).
var MinRuntime = [2]int{4, 3}

// Limits of a running version. The zero value of a field means the
// default; values above the service's maxima are lowered to them. Disk
// space is the same for every app (Status.AppBytes), enforced by the
// kernel.
type Limits struct {
	// CPUMillis is processor time per second in thousandths of a CPU.
	CPUMillis int `json:"cpu_millis"`
	// MemoryBytes is memory including swap and the files in /tmp.
	MemoryBytes int64 `json:"memory_bytes"`
	// Processes is the number of processes and threads.
	Processes int `json:"processes"`
	// LogBytes is how much of the app's output is kept; older output is
	// dropped when it is reached.
	LogBytes int64 `json:"log_bytes"`
}

// DefaultLimits and MaxLimits are what a version gets when it asks for
// nothing, and the most it can ask for, on a server with enough memory and
// processors; the service lowers both to what the machine has (Status).
var (
	DefaultLimits = Limits{CPUMillis: 1000, MemoryBytes: 512 << 20, Processes: 512, LogBytes: 10 << 20}
	MaxLimits     = Limits{CPUMillis: 4000, MemoryBytes: 4 << 30, Processes: 4096, LogBytes: 100 << 20}
)

// Resolve fills the zero fields of l from def and lowers every field to
// max. Negative values and values too small to run anything are refused.
func (l Limits) Resolve(def, max Limits) (Limits, error) {
	if l.CPUMillis < 0 || l.MemoryBytes < 0 || l.Processes < 0 || l.LogBytes < 0 {
		return Limits{}, errors.New("limits must not be negative")
	}
	pick := func(v, d, m int64) int64 {
		if v == 0 {
			v = d
		}
		return min(v, m)
	}
	out := Limits{
		CPUMillis:   int(pick(int64(l.CPUMillis), int64(def.CPUMillis), int64(max.CPUMillis))),
		MemoryBytes: pick(l.MemoryBytes, def.MemoryBytes, max.MemoryBytes),
		Processes:   int(pick(int64(l.Processes), int64(def.Processes), int64(max.Processes))),
		LogBytes:    pick(l.LogBytes, def.LogBytes, max.LogBytes),
	}
	switch {
	case out.CPUMillis < 100:
		return Limits{}, errors.New("the processor limit must be at least a tenth of a CPU")
	case out.MemoryBytes < 32<<20:
		return Limits{}, errors.New("the memory limit must be at least 32 MB")
	case out.Processes < 16:
		return Limits{}, errors.New("the process limit must be at least 16")
	case out.LogBytes < 64<<10:
		return Limits{}, errors.New("the log limit must be at least 64 KB")
	}
	return out, nil
}

// Fixed limits.
const (
	// MaxVersionsPerApp is how many versions of one app the service knows
	// at once (the live one, the next one while it starts, previews).
	MaxVersionsPerApp = 4
	// MaxEnvVars, MaxEnvNameBytes, MaxEnvValueBytes and MaxEnvBytes bound
	// the environment variables of a version.
	MaxEnvVars       = 100
	MaxEnvNameBytes  = 128
	MaxEnvValueBytes = 32 << 10
	MaxEnvBytes      = 256 << 10
	// MinSecretMask is the shortest secret value that is blanked out in
	// logs; shorter ones would blank out ordinary text.
	MinSecretMask = 4
	// DefaultLogTail and MaxLogTail bound what Log returns.
	DefaultLogTail = 64 << 10
	MaxLogTail     = 1 << 20
	// MaxUses is how many databases one version may use.
	MaxUses = 8
)

// SocketsPath is where a version finds the socket folders of the databases
// it uses (Spec.Uses): SocketsPath/<database>.
const SocketsPath = "/run/ownpanel/db"

// DumpVersion is the name a version cannot have: GET and PUT
// /apps/{app}/dump are the dump of a database.
const DumpVersion = "dump"

// DumpLimit is the most a dump of a database with a data limit of limit
// bytes may be: a dump is text and may be larger than the files.
func DumpLimit(limit int64) int64 { return 4*limit + 64<<20 }

// Spec is a version of an app as the panel asks for it.
type Spec struct {
	// Image is the ID of an image the service holds ("sha256:" and 64
	// lower-case hex digits; see Client.Images). The service never fetches
	// an image.
	Image string `json:"image"`
	// Port is the TCP port the app listens on inside its container.
	Port int `json:"port"`
	// Env are environment variables of the app. Secrets are more of them
	// whose values are also blanked out in its log. Neither appears in the
	// service's log, in process lists or in error messages.
	Env     map[string]string `json:"env,omitempty"`
	Secrets map[string]string `json:"secrets,omitempty"`
	// Limits lowers (or, up to the service's maxima, raises) the limits.
	Limits Limits `json:"limits"`
	// Health is how the service checks that the app answers; nil for no
	// check. Changing only the check changes no container.
	Health *HealthCheck `json:"health,omitempty"`
	// DataKey says whose data the app's data folder is (#147): the
	// service keeps the key of the data and refuses to run a version
	// with another key while that data is there, so a new app with the
	// name of a deleted one never gets the deleted one's data ("" is a
	// key too). Every version of an app has its data at DataPath.
	DataKey string `json:"data_key,omitempty"`
	// DataSince is when the app the key stands for came to be (Unix
	// seconds, 0 for unknown): data without a key that is older is an
	// earlier app's and never taken over.
	DataSince int64 `json:"data_since,omitempty"`
	// Engine names a dbengine engine: the version runs as that database
	// server (its user, arguments, variables, socket folder, readiness and
	// dump). "" is an app. Health must be nil: the engine's readiness is
	// its check.
	Engine string `json:"engine,omitempty"`
	// Uses are databases (apps whose versions have an Engine) whose socket
	// folder is mounted read-only at SocketsPath+"/"+name in this version.
	Uses []string `json:"uses,omitempty"`
	// Public publishes the engine's TCP port on every address of the
	// server (#240; only for versions with an Engine). nil: the database
	// is reached only over its socket.
	Public *Public `json:"public,omitempty"`
	// User is "UID:GID" the app starts as instead of its image's user
	// (ValidUser), for an image that would start as root and switch users,
	// which an app cannot do. Both are ids of the app's own range (the
	// container's 1 to 65535), never the server's. "" keeps the image's
	// user; a database runs as its engine's user and has none.
	User string `json:"user,omitempty"`
}

// ValidUser tells whether s is "UID:GID" with both numbers from 1 to
// 65535, written plainly (no sign, no leading zeros): root (0) is the
// image's default anyway and nothing an app asks for.
func ValidUser(s string) bool {
	uid, gid, ok := strings.Cut(s, ":")
	return ok && validID(uid) && validID(gid)
}

func validID(s string) bool {
	if s == "" || len(s) > 5 || s[0] == '0' {
		return false
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
	}
	return n >= 1 && n <= 65535
}

// Public is how a database is exposed on a public port of the server.
type Public struct {
	// Port on the server, from the service's public range
	// (OWNPANEL_APPS_PUBLIC_PORTS, default DefaultPublicPorts; empty
	// disables exposing). The panel chooses it; the service refuses one
	// outside the range or taken by another app.
	Port int `json:"port"`
	// Allow are the source networks that may connect; empty means
	// everyone. Root's packet filter enforces them.
	Allow []netip.Prefix `json:"allow,omitempty"`
	// Cert and Key (PEM) are the server's TLS certificate (with its chain)
	// and key; both are required. Key is a secret: it is never logged nor
	// part of an error message or of String, and the service writes it to
	// a file only the database's user can read, mounted read-only.
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

// DefaultPublicPorts is the public range of databases unless the
// administrator chose another one (install.sh --db-public-ports).
const DefaultPublicPorts = "15432-15531"

// Bounds of Public.
const (
	MaxPublicAllow = 64
	MaxPEMBytes    = 16 << 10
)

// String and GoString keep the key out of logs.
func (p Public) String() string {
	return fmt.Sprintf("public port %d (%d allowed networks)", p.Port, len(p.Allow))
}

// GoString is String.
func (p Public) GoString() string { return "apps.Public{" + p.String() + "}" }

// Validate checks a Public apart from the service's range; the messages
// never quote the certificate or the key.
func (p Public) Validate() error {
	if p.Port < 1024 || p.Port > 65535 {
		return errors.New("the public port must be between 1024 and 65535")
	}
	if len(p.Allow) > MaxPublicAllow {
		return fmt.Errorf("at most %d allowed networks", MaxPublicAllow)
	}
	for i, a := range p.Allow {
		if !a.IsValid() || a.Addr().Zone() != "" || a.Addr().Is4In6() || a != a.Masked() {
			return errors.New("an allowed network is not a network address with its prefix length (like 203.0.113.0/24)")
		}
		if slices.Contains(p.Allow[:i], a) {
			return errors.New("an allowed network is named twice")
		}
	}
	if len(p.Cert) > MaxPEMBytes || len(p.Key) > MaxPEMBytes {
		return fmt.Errorf("the certificate and the key must each be at most %d KB", MaxPEMBytes>>10)
	}
	if b, _ := pem.Decode([]byte(p.Cert)); b == nil || b.Type != "CERTIFICATE" {
		return errors.New("the certificate must be in PEM")
	}
	if b, _ := pem.Decode([]byte(p.Key)); b == nil || !strings.HasSuffix(b.Type, "PRIVATE KEY") {
		return errors.New("the key must be a private key in PEM")
	}
	if _, err := tls.X509KeyPair([]byte(p.Cert), []byte(p.Key)); err != nil {
		return errors.New("the certificate and the key do not belong together")
	}
	return nil
}

// HealthCheck is an HTTP check of a running version: the service asks
// GET Path on the app's port every Interval seconds and calls it healthy
// when it answers with a status of Statuses within Timeout seconds. Until
// it answered once, failures in the first Start seconds after it started
// do not count; after that, HealthFailures failures in a row make it
// unhealthy, one good answer healthy again. A failed check never restarts
// the app (see wiki/Security.md#apps): it is reported, and the panel
// decides (#143 switches to a new version only once it is healthy).
type HealthCheck struct {
	// Path is the path (and query) asked for, e.g. "/health".
	Path string `json:"path"`
	// Statuses is "2xx" or "2xx-3xx" (the default): which answers count.
	Statuses string `json:"statuses,omitempty"`
	// IntervalSeconds (default 10, 1 to 300), TimeoutSeconds (default 3, 1
	// to 60, at most the interval) and StartSeconds (default 30, 0 to 600).
	IntervalSeconds int `json:"interval_seconds,omitempty"`
	TimeoutSeconds  int `json:"timeout_seconds,omitempty"`
	StartSeconds    int `json:"start_seconds,omitempty"`
}

// Health states (Instance.Health); empty when no check is set or the
// version does not run.
const (
	HealthStarting  = "starting"
	HealthHealthy   = "healthy"
	HealthUnhealthy = "unhealthy"
)

// HealthFailures failed checks in a row make a version unhealthy;
// UnhealthyLong is how long it may stay so before Instance.LongUnhealthy
// reports it.
const (
	HealthFailures = 3
	UnhealthyLong  = 5 * time.Minute
)

// Resolved returns the check with its defaults filled in.
func (h HealthCheck) Resolved() HealthCheck {
	if h.Statuses == "" {
		h.Statuses = "2xx-3xx"
	}
	if h.IntervalSeconds == 0 {
		h.IntervalSeconds = 10
	}
	if h.TimeoutSeconds == 0 {
		h.TimeoutSeconds = min(3, h.IntervalSeconds)
	}
	if h.StartSeconds == 0 {
		h.StartSeconds = 30
	}
	return h
}

// Accepts tells whether an answer's status counts as healthy.
func (h HealthCheck) Accepts(status int) bool {
	if h.Resolved().Statuses == "2xx" {
		return status >= 200 && status < 300
	}
	return status >= 200 && status < 400
}

var healthPathRe = regexp.MustCompile(`^/[A-Za-z0-9\-._~!$&'()*+,;=:@/%?]*$`)

// Validate checks a health check; the messages repeat no value.
func (h HealthCheck) Validate() error {
	r := h.Resolved()
	switch {
	case len(h.Path) > 512 || !healthPathRe.MatchString(h.Path) || strings.HasPrefix(h.Path, "//"):
		return errors.New("the path of the health check must start with / and hold only the characters of a URL path")
	case r.Statuses != "2xx" && r.Statuses != "2xx-3xx":
		return errors.New(`the statuses of the health check must be "2xx" or "2xx-3xx"`)
	case h.IntervalSeconds < 0 || r.IntervalSeconds < 1 || r.IntervalSeconds > 300:
		return errors.New("the interval of the health check must be between 1 and 300 seconds")
	case h.TimeoutSeconds < 0 || r.TimeoutSeconds < 1 || r.TimeoutSeconds > 60 || r.TimeoutSeconds > r.IntervalSeconds:
		return errors.New("the timeout of the health check must be between 1 and 60 seconds and at most its interval")
	case h.StartSeconds < 0 || r.StartSeconds > 600:
		return errors.New("the start period of the health check must be between 0 and 600 seconds")
	}
	return nil
}

// String and GoString keep the variables out of logs and error messages
// that print a Spec.
func (s Spec) String() string {
	out := fmt.Sprintf("app spec (image %s, port %d, %d variables", s.Image, s.Port, len(s.Env)+len(s.Secrets))
	if s.Public != nil {
		out += ", " + s.Public.String()
	}
	return out + ")"
}

// GoString is String.
func (s Spec) GoString() string { return "apps.Spec{" + s.String() + "}" }

var (
	nameRe    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	versionRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,62}[A-Za-z0-9])?$`)
	imageRe   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	envRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ValidApp tells whether s can name an app: a site's name (lower-case
// letters, digits, hyphens; the rule of internal/store).
func ValidApp(s string) bool { return nameRe.MatchString(s) }

// ValidVersion tells whether s can name a version: letters, digits, dots
// and hyphens, up to 64 characters (a release ID of internal/deploy fits).
func ValidVersion(s string) bool { return versionRe.MatchString(s) && s != DumpVersion }

// ValidImage tells whether s is an image ID.
func ValidImage(s string) bool { return imageRe.MatchString(s) }

// Validate checks everything of a Spec except its limits (Limits.Resolve)
// and that the image exists (the service decides). The messages name what
// is wrong without repeating values.
func (s Spec) Validate() error {
	if !ValidImage(s.Image) {
		return errors.New("the image must be the ID of an image the app service holds (sha256:…)")
	}
	if s.Port < 1 || s.Port > 65535 {
		return errors.New("the port must be between 1 and 65535")
	}
	if !ValidDataKey(s.DataKey) {
		return errors.New("the data key is not valid")
	}
	if len(s.Env)+len(s.Secrets) > MaxEnvVars {
		return fmt.Errorf("more than %d environment variables", MaxEnvVars)
	}
	total := 0
	for _, vars := range []map[string]string{s.Env, s.Secrets} {
		for name, value := range vars {
			switch {
			case len(name) > MaxEnvNameBytes || !envRe.MatchString(name):
				return errors.New("the name of an environment variable is not valid (letters, digits and _, not starting with a digit)")
			case len(value) > MaxEnvValueBytes:
				return fmt.Errorf("the value of the environment variable %s is longer than %d KB", name, MaxEnvValueBytes>>10)
			case strings.ContainsAny(value, "\x00\n\r"):
				// The runtime reads variables from a file of lines.
				return fmt.Errorf("the value of the environment variable %s contains a line break or a zero byte", name)
			}
			total += len(name) + len(value)
		}
	}
	for name := range s.Secrets {
		if _, twice := s.Env[name]; twice {
			return fmt.Errorf("the environment variable %s is given twice", name)
		}
	}
	if total > MaxEnvBytes {
		return fmt.Errorf("the environment variables are larger than %d KB together", MaxEnvBytes>>10)
	}
	if s.Health != nil {
		if err := s.Health.Validate(); err != nil {
			return err
		}
	}
	if len(s.Uses) > MaxUses {
		return fmt.Errorf("a version may use at most %d databases", MaxUses)
	}
	for i, db := range s.Uses {
		if !ValidApp(db) {
			return errors.New("the name of a database it uses is not valid")
		}
		if slices.Contains(s.Uses[:i], db) {
			return fmt.Errorf("the database %s is named twice", db)
		}
	}
	if s.User != "" && !ValidUser(s.User) {
		return errors.New("the user must be UID:GID, numbers from 1 to 65535")
	}
	if s.Engine != "" {
		return s.validateEngine()
	}
	if s.Public != nil {
		return errors.New("only a database can have a public port")
	}
	return nil
}

// validateEngine checks what a database version needs: a known engine, no
// health check of its own, no databases of its own, the password as a
// secret, and none of the engine's fixed variables.
func (s Spec) validateEngine() error {
	e, ok := dbengine.Get(s.Engine)
	switch {
	case !ok:
		return fmt.Errorf("the database engine must be one of %s", strings.Join(dbengine.Names(), ", "))
	case s.Health != nil:
		return errors.New("a database has no health check of its own: its engine says when it is ready")
	case len(s.Uses) > 0:
		return errors.New("a database cannot use other databases")
	case s.User != "":
		return errors.New("a database runs as its engine's user")
	}
	if len(s.Secrets[e.Password[0]]) < MinSecretMask {
		return fmt.Errorf("a database needs its password in the secret variable %s (at least %d characters)", e.Password[0], MinSecretMask)
	}
	for _, vars := range []map[string]string{s.Env, s.Secrets} {
		for name := range vars {
			if _, fixed := e.Env[name]; fixed || slices.Contains(e.Password[1:], name) {
				return fmt.Errorf("the variable %s is set by the database engine", name)
			}
		}
	}
	if s.Public != nil {
		return s.Public.Validate()
	}
	return nil
}

// Instance is the state of one version of an app.
type Instance struct {
	App     string `json:"app"`
	Version string `json:"version"`
	Image   string `json:"image"`
	Port    int    `json:"port"`
	// PublicPort is the public port it runs with (Spec.Public), 0 when it
	// is not exposed.
	PublicPort int `json:"public_port,omitempty"`
	// Upstream is where the web server reaches the app while it runs (empty
	// otherwise): an address on this server's loopback that only the web
	// server's user may connect to and only the app may answer on.
	Upstream string `json:"upstream,omitempty"`
	Desired  string `json:"desired"`
	State    string `json:"state"`
	// Since is when the state began; StartedAt when the container last
	// started; RetryAt when a crashed version starts again.
	Since     string `json:"since"`
	StartedAt string `json:"started_at,omitempty"`
	RetryAt   string `json:"retry_at,omitempty"`
	// Restarts counts the times it was started again after it ended by
	// itself; ExitCode and OutOfMemory say how it ended last.
	Restarts    int  `json:"restarts"`
	ExitCode    int  `json:"exit_code,omitempty"`
	OutOfMemory bool `json:"out_of_memory,omitempty"`
	// Message says for people what went wrong last.
	Message string `json:"message,omitempty"`
	// Health is the result of its health check (Health* constants; empty
	// without a check or while it does not run), since HealthSince;
	// HealthFailures counts the failed checks in a row and HealthMessage
	// says why the last one failed. LongUnhealthy: unhealthy for
	// UnhealthyLong or more.
	Health         string `json:"health,omitempty"`
	HealthSince    string `json:"health_since,omitempty"`
	HealthFailures int    `json:"health_failures,omitempty"`
	HealthMessage  string `json:"health_message,omitempty"`
	LongUnhealthy  bool   `json:"long_unhealthy,omitempty"`
	// Limits are the limits in force; Usage what it uses of them while it
	// runs (nil until it was measured, see Usage).
	Limits Limits `json:"limits"`
	Usage  *Usage `json:"usage,omitempty"`
}

// Image is an image the service holds.
type Image struct {
	ID        string `json:"id"`
	Bytes     int64  `json:"bytes"`
	CreatedAt string `json:"created_at,omitempty"`
	// Kept lists the versions that keep the image ("app/version"), see
	// Client.LoadImage.
	Kept []string `json:"kept,omitempty"`
}

// Status is what the service says about itself.
type Status struct {
	// Available: apps can run. Otherwise Reason (Unavailable* constants)
	// says why not and Detail carries the technical cause for
	// administrators (never a secret).
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	Detail    string `json:"detail,omitempty"`
	// Runtime names the container runtime and its version.
	Runtime string `json:"runtime,omitempty"`
	// Apps is how many apps the service knows, MaxApps how many it may;
	// Running how many versions run now and Failing how many keep crashing
	// or cannot start.
	Apps    int `json:"apps"`
	MaxApps int `json:"max_apps"`
	Running int `json:"running"`
	Failing int `json:"failing"`
	// Unhealthy is how many running versions fail their health check.
	Unhealthy int `json:"unhealthy"`
	// DefaultLimits and MaxLimits as lowered to this machine.
	DefaultLimits Limits `json:"default_limits"`
	MaxLimits     Limits `json:"max_limits"`
	// AppBytes is the disk space of one app (its logs, later its data),
	// ImagesBytes that of all images, DiskBytes the app disk as a whole and
	// FreeBytes what is free on it.
	AppBytes int64 `json:"app_bytes"`
	// DataBytes is the room for the data of every app together (#147),
	// DataAssignedBytes how much of it the limits of the apps take.
	DataBytes         int64 `json:"data_bytes"`
	DataAssignedBytes int64 `json:"data_assigned_bytes"`
	ImagesBytes       int64 `json:"images_bytes"`
	// AppImagesBytes is the share of the images area the images of one
	// app's versions may take together (kept or running).
	AppImagesBytes int64 `json:"app_images_bytes,omitempty"`
	DiskBytes      int64 `json:"disk_bytes"`
	FreeBytes      int64 `json:"free_bytes"`
	// PublicFirst and PublicLast are the ports databases can be exposed
	// on (Spec.Public); both 0 when this server does not expose databases.
	PublicFirst int `json:"public_first,omitempty"`
	PublicLast  int `json:"public_last,omitempty"`
}

// MaxPanelVariables is how many variables the panel lets one app have
// (fewer than MaxEnvVars: the server adds its own).
const MaxPanelVariables = 50

// ReservedEnv tells whether name is a variable an app cannot set: PORT is
// the port setting; HOSTNAME and HOME are set by the container runtime;
// PATH and the dynamic linker's variables would change which program of
// the image starts, invisibly; OWNPANEL_* is the server's.
func ReservedEnv(name string) bool {
	switch name {
	case "PORT", "HOSTNAME", "HOME", "PATH", "GCONV_PATH":
		return true
	}
	return strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "OWNPANEL_")
}

// ValidEnvName tells whether name has the form of an app's variable:
// upper-case letters, digits and _, not starting with a digit, at most
// MaxEnvNameBytes. ReservedEnv is checked separately.
func ValidEnvName(name string) bool {
	if name == "" || len(name) > MaxEnvNameBytes {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'A' && c <= 'Z', c == '_':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}
