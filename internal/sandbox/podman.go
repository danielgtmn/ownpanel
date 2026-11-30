package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Podman runs rootless Podman through its command line for one service.
// Podman's own configuration files are the service's (WriteConfig), so
// settings an administrator made for other uses of Podman on the server do
// not reach its containers. Callers pass every argument themselves: fixed
// text, numbers and paths of their own, never input of the panel.
type Podman struct {
	// Bin is the podman command (default /usr/bin/podman).
	Bin string
	// Home is the service user's home, RunDir its XDG_RUNTIME_DIR (0700).
	Home, RunDir string
	// Storage is where images and containers are kept, TmpDir where
	// images are unpacked first; both on the service's quota disk.
	Storage, TmpDir string
	// RunTmpDir, when set, is the TMPDIR of "podman run" (and of what it
	// starts); every other command keeps TmpDir. Podman 5.2 and later put
	// a mount point of a container's files there when the service's user
	// is not mapped into the container (every app has user ids of its
	// own), and the container's runtime opens it from inside the
	// container's user namespace: it must be a folder every user can
	// enter, such as the service's private /tmp, unlike TmpDir (0700).
	// Only "run" makes that mount point. Other commands must keep TmpDir:
	// Podman puts the large temporary files of loading an image in
	// TMPDIR whenever it is set (image_copy_tmp_dir counts only without
	// it), and TmpDir is on the service's quota disk.
	RunTmpDir string
	// Service names the service in the configuration files' comments.
	Service string
	// LogDriver is the default log driver of containers.
	LogDriver string
	// Conf and Run, when set, replace ConfDir and RunRoot: a second store
	// of the same user (e.g. the image store of one build) has
	// configuration files and a run root of its own.
	Conf, RunRootDir string
	// DockerHub lets short image names ("node:24") mean Docker Hub's, as
	// Dockerfiles expect; otherwise images are always named in full.
	DockerHub bool
	// Slirp pins the user-space network of containers that get no
	// --network of their own (the steps of an image build) to slirp4netns
	// without the server's loopback: Podman 5 would otherwise use pasta,
	// which maps an address of its own to the server.
	Slirp bool
}

func (p *Podman) bin() string {
	if p.Bin != "" {
		return p.Bin
	}
	return "/usr/bin/podman"
}

// Binary is the podman command.
func (p *Podman) Binary() string { return p.bin() }

// ConfDir holds Podman's configuration files.
func (p *Podman) ConfDir() string {
	if p.Conf != "" {
		return p.Conf
	}
	return filepath.Join(p.RunDir, "conf")
}

// RunRoot is Podman's state of running containers (in memory, /run).
func (p *Podman) RunRoot() string {
	if p.RunRootDir != "" {
		return p.RunRootDir
	}
	return filepath.Join(p.RunDir, "storage")
}

// Env is the whole environment of every podman process: nothing of the
// service's own is passed on.
func (p *Podman) Env() []string {
	return []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"LANG=C.UTF-8",
		"HOME=" + p.Home,
		"XDG_RUNTIME_DIR=" + p.RunDir,
		"XDG_CONFIG_HOME=" + filepath.Join(p.RunDir, "config"),
		"XDG_DATA_HOME=" + filepath.Join(p.Home, ".local", "share"),
		"CONTAINERS_CONF=" + filepath.Join(p.ConfDir(), "containers.conf"),
		"CONTAINERS_STORAGE_CONF=" + filepath.Join(p.ConfDir(), "storage.conf"),
		"CONTAINERS_REGISTRIES_CONF=" + filepath.Join(p.ConfDir(), "registries.conf"),
		"TMPDIR=" + p.TmpDir,
	}
}

// CommandEnv is the environment of one podman command (Env, with
// RunTmpDir for "run").
func (p *Podman) CommandEnv(args ...string) []string {
	env := p.Env()
	if p.RunTmpDir != "" && len(args) > 0 && args[0] == "run" {
		env[len(env)-1] = "TMPDIR=" + p.RunTmpDir
	}
	return env
}

// Global are the options before every podman command.
func (p *Podman) Global() []string {
	return []string{
		"--root", p.Storage,
		"--runroot", p.RunRoot(),
		"--storage-driver", "overlay",
		"--cgroup-manager", "cgroupfs",
		"--events-backend", "none",
		"--log-level", "error",
	}
}

// Command is a podman command with the global options and the environment
// set; the caller runs it.
func (p *Podman) Command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, p.bin(), append(p.Global(), args...)...)
	cmd.Env = p.CommandEnv(args...)
	cmd.Dir = p.RunDir
	return cmd
}

// Run runs a podman command and returns its standard output (at most
// 4 MB). Errors carry the first line of what it printed on standard error.
func (p *Podman) Run(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := p.Command(ctx, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &LimitedBuffer{B: &stdout, N: 4 << 20}
	cmd.Stderr = &LimitedBuffer{B: &stderr, N: 64 << 10}
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		msg := detail
		if i := strings.IndexByte(msg, '\n'); i >= 0 {
			msg = msg[:i]
		}
		if msg == "" {
			msg = err.Error()
		}
		return stdout.Bytes(), &PodmanError{Command: args[0], Msg: msg, Detail: detail, Err: err}
	}
	return stdout.Bytes(), nil
}

// PodmanError is a podman command that failed.
type PodmanError struct {
	Command string
	// Msg is the first line of what Podman printed on standard error.
	Msg string
	// Detail is all of it (at most 64 KB): Podman puts the reasons of
	// some failures on the lines after the first (loading an image names
	// why each format it tried failed, a full disk among them).
	Detail string
	Err    error
}

func (e *PodmanError) Error() string { return "podman " + e.Command + ": " + e.Msg }
func (e *PodmanError) Unwrap() error { return e.Err }

// PodmanDetail is all Podman printed on standard error for err, when it
// is a *PodmanError, else err's message.
func PodmanDetail(err error) string {
	var pe *PodmanError
	if errors.As(err, &pe) && pe.Detail != "" {
		return pe.Detail
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

// WriteConfig writes Podman's configuration files. They are complete files
// of the service's own: /etc/containers and the user's ~/.config/containers
// are not read. Images are always named in full (no search registries),
// unless DockerHub is set.
func (p *Podman) WriteConfig() error {
	if err := os.MkdirAll(p.ConfDir(), 0o700); err != nil {
		return err
	}
	logDriver := p.LogDriver
	if logDriver == "" {
		logDriver = "none"
	}
	search := "[]"
	if p.DockerHub {
		search = `["docker.io"]`
	}
	network := ""
	if p.Slirp {
		network = `network_cmd_options = ["allow_host_loopback=false"]
[network]
default_rootless_network_cmd = "slirp4netns"
`
	}
	files := map[string]string{
		"containers.conf": `# Written by the ownpanel ` + p.Service + `; it replaces every other containers.conf.
[containers]
http_proxy = false
log_driver = "` + logDriver + `"
default_sysctls = []
[engine]
cgroup_manager = "cgroupfs"
events_logger = "none"
# Podman takes TMPDIR instead whenever it is set; Env sets it to the same folder.
image_copy_tmp_dir = "` + p.TmpDir + `"
# A VOLUME of an image is memory in the container, never a volume on disk.
image_volume_mode = "tmpfs"
` + network,
		"storage.conf": `# Written by the ownpanel ` + p.Service + `.
[storage]
driver = "overlay"
graphroot = "` + p.Storage + `"
runroot = "` + p.RunRoot() + `"
rootless_storage_path = "` + p.Storage + `"
`,
		"registries.conf": `# Written by the ownpanel ` + p.Service + `.
unqualified-search-registries = ` + search + `
short-name-mode = "enforcing"
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(p.ConfDir(), name), []byte(content), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// Version returns the version of Podman ("4.9.3").
func (p *Podman) Version(ctx context.Context) (string, error) {
	out, err := p.Run(ctx, 30*time.Second, "version", "--format", "{{.Client.Version}}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// SubordinateIDs returns how many user ids the service's containers can
// use besides its own (the ranges of /etc/subuid, as Podman maps them).
func (p *Podman) SubordinateIDs(ctx context.Context) (int64, error) {
	out, err := p.Run(ctx, 30*time.Second, "unshare", "cat", "/proc/self/uid_map")
	if err != nil {
		return 0, err
	}
	return SubordinateCount(string(out)), nil
}

// SubordinateCount adds up the ranges of a uid_map other than the one of
// id 0 (the user itself).
func SubordinateCount(uidMap string) int64 {
	var total int64
	for _, line := range strings.Split(strings.TrimSpace(uidMap), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[0] == "0" {
			continue
		}
		var n int64
		for _, c := range f[2] {
			if c < '0' || c > '9' {
				n = 0
				break
			}
			n = n*10 + int64(c-'0')
		}
		total += n
	}
	return total
}

// InDir tells whether path is a plain path inside dir (not dir itself).
func InDir(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && filepath.IsLocal(rel) && filepath.Clean(path) == path
}
