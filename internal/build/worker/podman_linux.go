//go:build linux

package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// Podman runs builds with rootless Podman through its command line. Every
// argument is fixed text, a number, or a path the worker made itself; the
// panel's input (the command, the variables) never becomes an argument:
// it is in files the container reads. Podman's own configuration files are
// the worker's (written at Check), so settings an administrator made for
// other uses of Podman on the server do not reach builds.
type Podman struct {
	// Bin is the podman command (default /usr/bin/podman).
	Bin string
	// Home is the build user's home, RunDir its XDG_RUNTIME_DIR (0700).
	Home, RunDir string
	// Work is the build disk; images live in its images area.
	Work string
	// Seccomp is the system call filter of builds, root's (written by
	// ownpanel-build-setup; default /run/ownpanel-build-setup/seccomp.json).
	Seccomp string
	Log     *slog.Logger

	cgroups *sandbox.Cgroups // the unit's control group, delegated to the worker
	parent  string           // the control group under which builds run
	version string           // Podman's version, as Check found it
}

func (p *Podman) storage() string { return filepath.Join(p.Work, dirImages, "storage") }
func (p *Podman) tmpDir() string  { return filepath.Join(p.Work, dirImages, "tmp") }

func (p *Podman) base() *sandbox.Podman {
	return &sandbox.Podman{Bin: p.Bin, Home: p.Home, RunDir: p.RunDir, Storage: p.storage(), TmpDir: p.tmpDir(), Service: "build service", LogDriver: "none"}
}

func (p *Podman) bin() string { return p.base().Binary() }

func (p *Podman) seccompPath() string {
	if p.Seccomp != "" {
		return p.Seccomp
	}
	return "/run/ownpanel-build-setup/seccomp.json"
}

// env is the whole environment of every podman process: nothing of the
// worker's own is passed on.
func (p *Podman) env() []string { return p.base().Env() }

// global are the options before every podman command.
func (p *Podman) global() []string { return p.base().Global() }

// podman runs a podman command and returns its standard output. Errors
// carry the first line of what it printed on standard error.
func (p *Podman) podman(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	return p.base().Run(ctx, timeout, args...)
}

// Check implements Runtime.
func (p *Podman) Check(ctx context.Context) (RuntimeInfo, error) {
	info := RuntimeInfo{CPUs: runtime.NumCPU(), MemoryBytes: sandbox.MemTotal()}
	if _, err := os.Stat(p.bin()); err != nil {
		return info, unavailable(build.UnavailableRuntime, "podman is not installed (%s is missing)", p.bin())
	}
	// First, before podman starts a process of its own (its namespace
	// keeper) that would land in the unit's control group, which must hold
	// no processes for its controllers to be handed down.
	cg, err := sandbox.DelegateCgroups("build service", "builds")
	if err != nil {
		return info, unavailable(build.UnavailableLimits, "%v", err)
	}
	p.cgroups, p.parent = cg, cg.Parent
	if err := p.base().WriteConfig(); err != nil {
		return info, unavailable(build.UnavailableRuntime, "writing podman's configuration: %v", err)
	}
	if err := sandbox.CheckRootFile(p.seccompPath()); err != nil {
		return info, unavailable(build.UnavailableRuntime, "the system call filter for builds is not in place: %v (is ownpanel-build-setup running?)", err)
	}
	version, err := p.base().Version(ctx)
	if err != nil {
		return info, unavailable(build.UnavailableRuntime, "%v", err)
	}
	p.version = version
	info.Name = "podman " + version
	if !sandbox.AtLeast(version, build.MinRuntime) {
		return info, unavailable(build.UnavailableRuntime, "podman %s is too old; builds need %d.%d or newer", version, build.MinRuntime[0], build.MinRuntime[1])
	}
	// Containers need a range of user ids of their own (/etc/subuid):
	// root inside is this user outside, everyone else an id from that range.
	n, err := p.base().SubordinateIDs(ctx)
	if err != nil {
		return info, unavailable(build.UnavailableRuntime, "%v", err)
	}
	if n == 0 {
		return info, unavailable(build.UnavailableRuntime, "the build user has no subordinate user ids (/etc/subuid)")
	}
	return info, nil
}

// killCgroups kills every process in the control groups below builds whose
// name contains match ("" for all) and removes them. The kernel does this
// at once for a whole group (cgroup.kill), so nothing escapes by forking.
func (p *Podman) killCgroups(match string) { p.cgroups.Kill(match) }

const containerLabel = "ownpanel.build"

func containerName(id uint64) string { return fmt.Sprintf("ownpanel-build-%d", id) }

// Cleanup implements Runtime.
func (p *Podman) Cleanup(ctx context.Context) error {
	out, err := p.podman(ctx, time.Minute, "ps", "--all", "--quiet", "--no-trunc", "--filter", "label="+containerLabel)
	if err != nil {
		return err
	}
	for _, id := range strings.Fields(string(out)) {
		if _, err := p.podman(ctx, time.Minute, "rm", "--force", "--time", "0", "--", id); err != nil {
			return err
		}
	}
	p.killCgroups("")
	return nil
}

// Images implements Runtime.
func (p *Podman) Images(ctx context.Context, list []build.Image) ([]build.ImageStatus, error) {
	status := make([]build.ImageStatus, len(list))
	keep := map[string]bool{}
	// In the images area (made by the worker after Check), so downloads
	// count against its quota.
	if err := os.MkdirAll(p.tmpDir(), 0o700); err != nil {
		return status, err
	}
	var firstErr error
	for i, img := range list {
		status[i].Image = img
		if !build.ValidImage(img) {
			return status, fmt.Errorf("the image %q is not valid", img.Name)
		}
		if _, err := p.podman(ctx, time.Minute, "image", "exists", img.Ref); err != nil {
			p.Log.Info("fetching a build image", "image", img.Name, "ref", img.Ref)
			if _, err := p.podman(ctx, 30*time.Minute, "pull", "--quiet", img.Ref); err != nil {
				if firstErr == nil {
					if unreachable(err.Error()) {
						firstErr = unavailable(build.UnavailableOffline, "fetching %s: %v", img.Name, err)
					} else {
						firstErr = fmt.Errorf("fetching %s: %v", img.Name, err)
					}
				}
				continue
			}
		}
		out, err := p.podman(ctx, time.Minute, "image", "inspect", "--format", "{{.ID}}", img.Ref)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		keep[strings.TrimPrefix(strings.TrimSpace(string(out)), "sha256:")] = true
		status[i].Present = true
	}
	if firstErr != nil {
		return status, firstErr
	}
	out, err := p.podman(ctx, time.Minute, "images", "--all", "--quiet", "--no-trunc")
	if err != nil {
		return status, err
	}
	for _, id := range strings.Fields(string(out)) {
		id = strings.TrimPrefix(id, "sha256:")
		if keep[id] {
			continue
		}
		p.Log.Info("removing an image that is no longer on the list of build images", "id", id)
		if _, err := p.podman(ctx, time.Minute, "rmi", "--force", "--", id); err != nil {
			p.Log.Warn("removing an image", "id", id, "err", err)
		}
	}
	return status, nil
}

// runArgs is the complete command line of a build: fixed options, the
// limits as numbers, and the worker's own paths. The order is fixed; tests
// compare it.
func (p *Podman) runArgs(r Run) []string {
	l := r.Limits
	args := []string{
		"run",
		"--name", containerName(r.ID),
		"--label", fmt.Sprintf("%s=%d", containerLabel, r.ID),
		"--pull", "never",
		"--log-driver", "none",
		// Its own network stack in user space: no access to the server's
		// loopback (allow_host_loopback=false); the packet filter of the
		// build user decides what else is reachable.
		"--network", "slirp4netns:allow_host_loopback=false",
	}
	for _, a := range r.Resolvers {
		args = append(args, "--dns", a.String())
	}
	args = append(args,
		"--dns-search", ".",
		"--no-hosts",
		"--hostname", "build",
		"--http-proxy=false",
		"--cap-drop", "all",
		"--security-opt", "no-new-privileges",
		// Podman's filter without new namespaces (sandbox.SeccompProfile).
		"--security-opt", "seccomp="+p.seccompPath(),
		"--read-only",
		"--read-only-tmpfs",
		"--ipc", "private",
		"--pid", "private",
		"--uts", "private",
		"--cgroupns", "private",
		"--cgroups", "enabled",
		"--cgroup-parent", p.parent,
		"--memory", strconv.FormatInt(l.MemoryBytes, 10),
		"--memory-swap", strconv.FormatInt(l.MemoryBytes, 10),
		"--cpus", strconv.FormatFloat(float64(l.CPUMillis)/1000, 'f', 3, 64),
		"--pids-limit", strconv.Itoa(l.Processes),
		"--ulimit", "core=0:0",
		"--oom-score-adj", "1000",
		// Podman's own hard stop, should the worker not get to it.
		"--timeout", strconv.Itoa(l.Seconds+60),
		"--user", "0:0",
		"--workdir", containerWorkspace,
		"--entrypoint", "/bin/sh",
		"--volume", r.Workspace+":"+containerWorkspace+":rw,nosuid,nodev",
		"--volume", r.Cache+":"+containerCache+":rw,nosuid,nodev",
		"--volume", r.Control+":"+containerControl+":ro,nosuid,nodev,noexec",
		r.Image.Ref,
		containerControl+"/"+controlInit,
	)
	return args
}

// Run implements Runtime.
func (p *Podman) Run(ctx context.Context, r Run) (Result, error) {
	if p.parent == "" {
		return Result{}, errors.New("the control groups for builds are not set up")
	}
	for _, dir := range []string{r.Workspace, r.Cache, r.Control} {
		if !p.inWork(dir) || strings.ContainsAny(dir, ":,") {
			return Result{}, fmt.Errorf("%s is not a folder of the build disk", dir)
		}
	}
	name := containerName(r.ID)
	cmd := exec.Command(p.bin(), append(p.global(), p.runArgs(r)...)...)
	cmd.Env = p.env()
	cmd.Dir = p.RunDir
	cmd.Stdout = r.Output
	cmd.Stderr = r.Output
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		return Result{}, err
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	var res Result
	var err error
	select {
	case err = <-waited:
	case <-ctx.Done():
		res.Killed = true
		p.kill(name)
		select {
		case err = <-waited:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			err = <-waited
		}
	}
	res.ExitCode = sandbox.ExitCode(err)
	if err != nil && res.ExitCode < 0 {
		p.remove(name)
		return res, err
	}

	full := ""
	out, ierr := p.podman(context.Background(), time.Minute, "inspect", "--type", "container", "--format", "{{.ID}} {{.State.OOMKilled}} {{.State.ExitCode}}", "--", name)
	if f := strings.Fields(string(out)); ierr == nil && len(f) == 3 {
		full = f[0]
		res.OutOfMemory = f[1] == "true"
		if code, err := strconv.Atoi(f[2]); err == nil && !res.Killed {
			res.ExitCode = code
		}
	}
	p.remove(name)
	if full != "" {
		p.killCgroups(full)
	}
	if ierr != nil && !res.Killed {
		// The container was never made (e.g. the image is gone): podman's
		// message is in the build's log.
		return res, fmt.Errorf("the container could not be started (podman exited with %d)", res.ExitCode)
	}
	return res, nil
}

func (p *Podman) kill(name string) {
	if _, err := p.podman(context.Background(), 30*time.Second, "kill", "--signal", "KILL", "--", name); err != nil {
		p.Log.Warn("killing a build", "container", name, "err", err)
	}
}

func (p *Podman) remove(name string) {
	if _, err := p.podman(context.Background(), time.Minute, "rm", "--force", "--ignore", "--time", "0", "--", name); err != nil {
		p.Log.Warn("removing a build container", "container", name, "err", err)
	}
}

func (p *Podman) inWork(dir string) bool { return sandbox.InDir(p.Work, dir) }

// RemoveTree implements Runtime: inside the build user's namespace, where
// it is root over the files of every id its containers used.
func (p *Podman) RemoveTree(ctx context.Context, dir string) error {
	if !p.inWork(dir) {
		return fmt.Errorf("refusing to remove %s: not on the build disk", dir)
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if _, err := p.podman(ctx, 10*time.Minute, "unshare", "rm", "-rf", "--one-file-system", "--", dir); err != nil {
		// Without the namespace (e.g. podman broke): what this user can.
		if rerr := removeTree(dir); rerr != nil {
			return fmt.Errorf("%v; %v", err, rerr)
		}
	}
	return nil
}
