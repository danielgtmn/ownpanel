package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/apps/appdata"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

// Runtime is what the service needs from the container runtime. The real
// one is Podman (podman_linux.go); tests use a fake so everything around it
// (the socket, the restarts, the state, the files) is tested without one.
type Runtime interface {
	// Check tells whether apps can run here: the runtime exists and is new
	// enough, it works for this user with enough subordinate ids for
	// maxApps apps, and the limits of a container can be enforced. A
	// reason why not comes back as *Unavailable.
	Check(ctx context.Context, maxApps int) (RuntimeInfo, error)
	// Containers lists every container of the service.
	Containers(ctx context.Context) ([]Container, error)
	// Start makes and starts the container of a version, detached. On an
	// error nothing of it is left.
	Start(ctx context.Context, s Start) error
	// Ended says how the container name ended.
	Ended(ctx context.Context, name string) (Ended, error)
	// Stop stops the container name (the app gets a moment to finish) and
	// removes it with every process of it. A missing one is fine. It fails
	// while a process of it is left.
	Stop(ctx context.Context, name string) error
	// Images lists the images the service holds; HasImage tells whether it
	// holds id (an apps.ValidImage).
	Images(ctx context.Context) ([]apps.Image, error)
	HasImage(ctx context.Context, id string) (bool, error)
	// RemoveImage removes an image no container uses any more (with its
	// copies for the apps' id ranges).
	RemoveImage(ctx context.Context, id string) error
	// PruneVolumes removes every volume no container uses.
	PruneVolumes(ctx context.Context) error
	// Sweep ends every process of a version that is not one of keep (the
	// names of the containers the service adopted), also of versions whose
	// container is gone, and fails while one is left.
	Sweep(ctx context.Context, keep []string) error
	// Matches tells whether c was made from s (its label is the hash of s
	// and of the whole command line the runtime would use for it now: a
	// container made with older options does not match).
	Matches(c Container, s Start) bool
	// Verify checks a running container that Matches against what the
	// runtime sees of it: its image, user id range, capabilities, system
	// call filter, read-only root, mounts, network, port, control group
	// and limits. Only a verified container is adopted.
	Verify(ctx context.Context, c Container, s Start) error
	// SetResolvers gives a running container new name servers.
	SetResolvers(ctx context.Context, name string, addrs []netip.Addr) error
	// RemoveTree deletes a folder of the service, including files that
	// belong to other users inside its containers. dir is always one of
	// the service's own folders.
	RemoveTree(ctx context.Context, dir string) error

	// The data of an app (data.go); dir is its folder data/<app>, files
	// its files/ in it. Each runs in the app user's namespace, never as
	// root, and never follows a link the app placed.
	//
	// PrepareData gives the new folder dir and its files/ to the app's
	// root (idBase).
	PrepareData(ctx context.Context, dir string, idBase int64) error
	// PackData writes files as the data stream of app to w, within the
	// budgets of o.
	PackData(ctx context.Context, files, app string, idBase int64, o appdata.PackOptions, w io.Writer) error
	// UnpackData writes the data stream of app from r into dir/restore
	// (removing what an earlier restore left first).
	UnpackData(ctx context.Context, dir, app string, idBase int64, r io.Reader) error
	// SwapData makes dir/restore the app's files/; the old one becomes
	// dir/old-<time>.
	SwapData(ctx context.Context, dir string) error
	// DropData removes the old-* folders swaps left in dir, never
	// dir/restore (the next restore may be writing it).
	DropData(ctx context.Context, dir string) error
	// RepairData puts dir in order after a restore or swap was cut off
	// (the service stopped in the middle).
	RepairData(ctx context.Context, dir string, idBase int64) error

	// Databases (#239).
	//
	// PrepareSocket gives the new socket folder dir (sockets/<app>) to
	// owner, an id of the database's range in the app user's namespace.
	PrepareSocket(ctx context.Context, dir string, owner int64) error
	// PrepareTLS gives the new TLS folder dir (tls/<app>.new) and its
	// files to owner, an id of the database's range in the app user's
	// namespace (#240).
	PrepareTLS(ctx context.Context, dir string, owner int64) error
	// Exec runs a command of a database engine (an ExecOp) in the running
	// container name as the engine's user: in is its standard input (nil
	// for none), out receives its standard output (nil: discarded). It
	// returns the command's exit code; err is a failure to run it at all.
	// Standard error is never passed on: it may hold the database's data.
	Exec(ctx context.Context, name, engine, op string, in io.Reader, out io.Writer) (ExecResult, error)
}

// Commands of a database engine run in its container (Exec).
const (
	ExecReady   = "ready"
	ExecDump    = "dump"
	ExecRestore = "restore"
	// ExecPassword changes the superuser's password: the standard input
	// is dbengine.Engine.PasswordInput.
	ExecPassword = "password"
)

// ExecResult is how a command of an engine ended: its exit code and how
// many lines of its standard error report an error (their text is never
// kept).
type ExecResult struct {
	Exit   int `json:"exit"`
	Errors int `json:"errors"`
}

// engineCommand is the fixed command line of an engine's op.
func engineCommand(e dbengine.Engine, op string) []string {
	switch op {
	case ExecReady:
		return e.Ready
	case ExecDump:
		return e.Dump
	case ExecRestore:
		return e.Restore
	case ExecPassword:
		return e.SetPassword
	}
	return nil
}

// RuntimeInfo describes the machine and the runtime.
type RuntimeInfo struct {
	// Name is the runtime and its version, e.g. "podman 4.9.3".
	Name string
	// CPUs and MemoryBytes are what the machine has.
	CPUs        int
	MemoryBytes int64
}

// Unavailable is why apps cannot run (apps.Unavailable* and a technical
// detail for administrators).
type Unavailable struct {
	Reason string
	Detail string
}

func (u *Unavailable) Error() string { return u.Reason + ": " + u.Detail }

func unavailable(reason, format string, args ...any) *Unavailable {
	return &Unavailable{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// Container is a container of the service as the runtime lists it.
type Container struct {
	Name, ID     string
	App, Version string
	// Spec is the hash of what the container was made from (specHash);
	// the service adopts a running container only when it is the one it
	// wants.
	Spec      string
	Running   bool
	StartedAt time.Time
}

// Ended is how a container ended.
type Ended struct {
	ExitCode    int
	OutOfMemory bool
}

// Start is one version for the runtime. Every path is the service's own,
// made from its directories and the validated app and version names.
type Start struct {
	Name         string
	App, Version string
	// Image is a validated image ID the service holds.
	Image string
	// Port is the app's port in the container; HostPort the port on the
	// server's loopback it is published on (from the service's range).
	Port, HostPort int
	// IDBase is where the app's 65536 user and group ids start in the
	// service's user namespace (1 + slot × 65536): root in the container
	// is a subordinate id of its own on the server, never the service's
	// user, and no two apps share one.
	IDBase int64
	Limits apps.Limits
	// Resolvers are the name servers of the container.
	Resolvers []netip.Addr
	// LogPath is the app's raw log (in its folder on the app disk); EnvFile
	// the file with its variables, read when the container is made.
	LogPath string
	EnvFile string
	// DataDir is the app's data folder (data/<app>/files on the app
	// disk), mounted at apps.DataPath.
	DataDir string
	// Engine is the dbengine engine the version runs as ("" for an app).
	Engine string
	// User is the "UID:GID" of the app's own range it starts as
	// (apps.Spec.User), "" for its image's user.
	User string
	// Sockets are the socket folders mounted besides the data: a
	// database's own (writable, at its engine's Socket), or those of the
	// databases an app uses (read-only, at apps.SocketsPath/<database>).
	Sockets []SocketMount
	// Public is set when a database is exposed on a public port (#240).
	Public *PublicStart
	// Spec is specHash of the version, kept as a label of the container.
	Spec string
}

// PublicStart is how a database version is exposed: published on Port of
// every address of the server, its TLS folder (tls/<db> below the mount
// without programs) mounted read-only at its engine's TLS folder.
type PublicStart struct {
	Port int
	TLS  string
}

// Labels of the service's containers.
const (
	labelApp     = "ownpanel.app"
	labelVersion = "ownpanel.version"
	labelSpec    = "ownpanel.spec"
)

// SocketMount is a socket folder of a database (sockets/<db> below the
// mount without programs) mounted at Target.
type SocketMount struct {
	Source, Target string
	Write          bool
}

// dataMountOptions are the options of the data mount (Verify checks the
// kernel has them); socketOptions those of a socket folder an app uses.
const (
	dataMountOptions = "rw,nosuid,nodev,noexec,rprivate"
	socketOptions    = "ro,nosuid,nodev,noexec,rprivate"
)

// wantMount is a mount a container must have.
type wantMount struct {
	source, target string
	write          bool
}

// mounts are every mount of s: its data, then its socket folders.
func (s Start) mounts() []wantMount {
	out := []wantMount{{s.DataDir, apps.DataPath, true}}
	for _, m := range s.Sockets {
		out = append(out, wantMount{m.Source, m.Target, m.Write})
	}
	if e, ok := dbengine.Get(s.Engine); ok && s.Public != nil {
		out = append(out, wantMount{s.Public.TLS, e.TLS, false})
	}
	return out
}

// IDsPerApp is the size of the user and group id range of one app.
const IDsPerApp = 65536

func containerName(app, version string) string { return "ownpanel-app-" + app + "_" + version }

// runArgs is the complete command line (after podman's global options) of
// a version: fixed options, the limits as numbers, validated names and the
// service's own paths; cgroupParent is the version's own control group
// below the service's; seccomp the runtime's system call filter. The order
// is fixed; tests compare it.
func runArgs(s Start, cgroupParent, seccomp string) []string {
	l := s.Limits
	ids := fmt.Sprintf("0:%d:%d", s.IDBase, IDsPerApp)
	args := []string{
		"run",
		"--detach",
		"--name", s.Name,
		"--label", labelApp + "=" + s.App,
		"--label", labelVersion + "=" + s.Version,
		"--label", labelSpec + "=" + s.Spec,
		"--pull", "never",
		// Its own network stack in user space, without access to the
		// server's loopback (allow_host_loopback=false); the packet filter
		// of the app user decides what else is reachable.
		"--network", "slirp4netns:allow_host_loopback=false",
		// Published on loopback only; the packet filter lets only the web
		// server's user connect to the service's ports.
		"--publish", fmt.Sprintf("127.0.0.1:%d:%d/tcp", s.HostPort, s.Port),
	}
	engine, isEngine := dbengine.Get(s.Engine)
	public := isEngine && s.Public != nil
	if public {
		// A database exposed on a public port (#240): on every address of
		// the server. Root's packet filter lets connections to it reach
		// only the runtime's port forwarder, only from the allowed
		// networks.
		args = append(args, "--publish", fmt.Sprintf("%d:%d/tcp", s.Public.Port, engine.Port))
	}
	for _, a := range s.Resolvers {
		args = append(args, "--dns", a.String())
	}
	args = append(args,
		"--dns-search", ".",
		"--no-hosts",
		"--hostname", "app",
		"--http-proxy=false",
		// A user namespace of its own: the app's ids are a range of
		// subordinate ids no other app and not the service's user has.
		"--uidmap", ids,
		"--gidmap", ids,
		"--cap-drop", "all",
		"--security-opt", "no-new-privileges",
		// Podman's filter without new namespaces (sandbox.SeccompProfile).
		"--security-opt", "seccomp="+seccomp,
		"--read-only",
		"--read-only-tmpfs=false",
		// A VOLUME of the image becomes memory (counted against the
		// memory limit), never a volume on the disk that would outlive
		// the container and fill the images area; an engine whose image
		// has its VOLUMEs below the data folder gets none (imageVolumes).
		"--image-volume", imageVolumes(s.Engine),
		// /tmp is memory, counted against the memory limit.
		"--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777,size="+strconv.FormatInt(l.MemoryBytes, 10),
		// The app's data (#147): its own folder only, on the app disk
		// with the quota of its project; nothing in it can be run, no
		// set-user-ID and no devices. Every version of the app has the
		// same one.
		"--volume", s.DataDir+":"+apps.DataPath+":"+dataMountOptions,
	)
	// Socket folders of databases (#239): a database's own, writable for
	// its server; those of the databases an app uses, read-only (a socket
	// can be connected to on a read-only mount). Nothing in them can be
	// run, no set-user-ID, no devices.
	for _, m := range s.Sockets {
		opts := socketOptions
		if m.Write {
			opts = dataMountOptions
		}
		args = append(args, "--volume", m.Source+":"+m.Target+":"+opts)
	}
	if public {
		// Its certificate, key and access rules: read-only, the key
		// readable only by the engine's user.
		args = append(args, "--volume", s.Public.TLS+":"+engine.TLS+":"+socketOptions)
	}
	if isEngine {
		// The engine's server runs as its own user of the range: with
		// every capability dropped, root in the container could not switch
		// to it.
		args = append(args, "--user", engine.User)
	} else if s.User != "" {
		// An app that asked to start as one of its own ids (apps.Spec.User):
		// still inside its range, with no capabilities.
		args = append(args, "--user", s.User)
	}
	args = append(args,
		"--ipc", "private",
		"--pid", "private",
		"--uts", "private",
		"--cgroupns", "private",
		"--cgroups", "enabled",
		"--cgroup-parent", cgroupParent,
		"--memory", strconv.FormatInt(l.MemoryBytes, 10),
		"--memory-swap", strconv.FormatInt(l.MemoryBytes, 10),
		"--cpus", strconv.FormatFloat(float64(l.CPUMillis)/1000, 'f', 3, 64),
		"--pids-limit", strconv.Itoa(l.Processes),
		"--ulimit", "core=0:0",
		// Not the runtime unit's limit (high, for the port forwarders).
		"--ulimit", "nofile=65536:65536",
		"--systemd", "false",
		"--restart", "no",
		// The image's HEALTHCHECK is the image author's command, run
		// inside the app by Podman; the service has its own HTTP check.
		"--no-healthcheck",
		"--stop-timeout", "10",
		// A small buffer the service takes the output from at once
		// (logs.go); what it keeps is bounded by LogBytes.
		"--log-driver", "k8s-file",
		"--log-opt", "path="+s.LogPath,
		"--log-opt", "max-size="+strconv.FormatInt(apps.RawLogBytes, 10),
		"--env-file", s.EnvFile,
		// The full ID, never a name: nothing is looked up or fetched.
		strings.TrimPrefix(s.Image, "sha256:"),
	)
	if isEngine {
		args = append(args, engine.ServerArgs(l.MemoryBytes, public)...)
	}
	return args
}

// imageVolumes is how the image's VOLUMEs of a version are mounted.
func imageVolumes(engine string) string {
	if e, ok := dbengine.Get(engine); ok && e.NoImageVolumes {
		return "ignore"
	}
	return "tmpfs"
}

// specHash is what makes a container the one the service wants: the image,
// the ports, the id range, the limits and the variables (secrets included,
// as a hash only). Health checks and name servers are not part of it: they
// change without a new container.
func specHash(spec apps.Spec, hostPort int, idBase int64) string {
	norm := func(m map[string]string) map[string]string {
		if len(m) == 0 {
			return nil
		}
		return m
	}
	// The public port and a hash of the certificate and key (#240), not
	// the allowed networks: root's filter changes those without a new
	// container.
	type public struct {
		Port int
		TLS  string
	}
	var pub *public
	if spec.Public != nil {
		sum := sha256.Sum256([]byte(spec.Public.Cert + "\x00" + spec.Public.Key))
		pub = &public{spec.Public.Port, hex.EncodeToString(sum[:])}
	}
	// Engine, Uses, Public and User only when set: the hash of every other app
	// stays what it was, so an update does not make their containers
	// again.
	data, _ := json.Marshal(struct {
		Image    string
		Port     int
		HostPort int
		IDBase   int64
		Limits   apps.Limits
		Env      map[string]string
		Secrets  map[string]string
		Engine   string   `json:",omitempty"`
		Uses     []string `json:",omitempty"`
		Public   *public  `json:",omitempty"`
		User     string   `json:",omitempty"`
	}{spec.Image, spec.Port, hostPort, idBase, spec.Limits, norm(spec.Env), norm(spec.Secrets), spec.Engine, spec.Uses, pub, spec.User})
	sum := sha256.Sum256(append([]byte("ownpanel app spec 1\n"), data...))
	return hex.EncodeToString(sum[:])
}

// healthcheck is what `podman inspect` says of a container's own check.
type healthcheck struct {
	Test []string `json:"Test"`
}

// noHealthcheck: the container runs no check of its image's (none, or
// "NONE", as --no-healthcheck leaves it).
func noHealthcheck(h *healthcheck) bool {
	return h == nil || len(h.Test) == 0 || (len(h.Test) == 1 && h.Test[0] == "NONE")
}
