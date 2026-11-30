//go:build linux

package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// Podman runs apps with rootless Podman through the runtime agent (see
// agent.go): the app service sends the command lines, the agent runs them
// in the runtime unit's control group. Every argument is fixed text, a
// number, a validated name or ID, or a path the service made itself
// (runArgs); the variables of an app are in a file the runtime reads,
// never on a command line. Podman's configuration files are the agent's
// own, and Podman runs without an API socket.
type Podman struct {
	// Agent is the runtime agent's socket.
	Agent string
	// Work is the app disk; images live in its images area.
	Work string
	// DataMount is the app disk mounted without programs (the source of
	// the data mounts); "" means Work.
	DataMount string
	Log       *slog.Logger

	client  *agentClient
	parent  string // the control group below which containers run
	seccomp string // the system call filter of containers
	// seccompSum is the SHA-256 of the filter's content, as the runtime
	// read it last.
	seccompSum string
	// subStart is the id on the server of id 1 in the app user's
	// namespace (the first of its subordinate ids).
	subStart int64
}

func (p *Podman) storage() string { return filepath.Join(p.Work, dirImages, "storage") }

func (p *Podman) podman(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	if p.client == nil {
		p.client = newAgentClient(p.Agent)
	}
	return p.client.podman(ctx, timeout, args...)
}

// Check implements Runtime.
func (p *Podman) Check(ctx context.Context, maxApps int) (RuntimeInfo, error) {
	info := RuntimeInfo{CPUs: runtime.NumCPU(), MemoryBytes: sandbox.MemTotal()}
	if p.client == nil {
		p.client = newAgentClient(p.Agent)
	}
	ai, err := p.client.info(ctx)
	if err != nil {
		return info, unavailable(apps.UnavailableRuntime, "%v", err)
	}
	if ai.Protocol != AgentProtocol {
		return info, unavailable(apps.UnavailableRuntime, "the app runtime speaks version %d, the app service %d: restart ownpanel-apps-runtime (every app restarts)", ai.Protocol, AgentProtocol)
	}
	if ai.Problem != "" {
		reason := ai.ProblemReason
		if reason == "" {
			reason = apps.UnavailableRuntime
		}
		return info, unavailable(reason, "%s", ai.Problem)
	}
	p.parent = ai.CgroupParent
	p.seccomp, p.seccompSum = ai.Seccomp, ai.SeccompSum
	if !sandbox.InDir("/run", p.seccomp) || p.seccompSum == "" {
		return info, unavailable(apps.UnavailableRuntime, "the app runtime names no system call filter for containers")
	}
	out, err := p.podman(ctx, 30*time.Second, "version", "--format", "{{.Client.Version}}")
	if err != nil {
		return info, unavailable(apps.UnavailableRuntime, "%v", err)
	}
	version := strings.TrimSpace(string(out))
	info.Name = "podman " + version
	if !sandbox.AtLeast(version, apps.MinRuntime) {
		return info, unavailable(apps.UnavailableRuntime, "podman %s is too old; apps need %d.%d or newer", version, apps.MinRuntime[0], apps.MinRuntime[1])
	}
	// Every app gets a range of subordinate ids of its own (runArgs).
	out, err = p.podman(ctx, 30*time.Second, "unshare", "cat", "/proc/self/uid_map")
	if err != nil {
		return info, unavailable(apps.UnavailableRuntime, "%v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 3 && f[0] == "1" {
			p.subStart, _ = strconv.ParseInt(f[1], 10, 64)
		}
	}
	if n, need := sandbox.SubordinateCount(string(out)), int64(maxApps)*IDsPerApp; n < need {
		return info, unavailable(apps.UnavailableRuntime, "the app user has %d subordinate user ids (/etc/subuid); %d apps need %d", n, maxApps, need)
	}
	p.tighten()
	return info, nil
}

// Sweep implements Runtime.
func (p *Podman) Sweep(ctx context.Context, keep []string) error {
	if p.client == nil {
		p.client = newAgentClient(p.Agent)
	}
	return p.client.post(ctx, "/sweep", sweepRequest{Keep: keep}, nil)
}

// PruneVolumes implements Runtime: volumes no container uses (none should
// exist: image volumes are memory) go.
func (p *Podman) PruneVolumes(ctx context.Context) error {
	_, err := p.podman(ctx, 5*time.Minute, "volume", "prune", "--force")
	return err
}

// tighten takes the bits for others off the files Podman leaves in the top
// of its storage: its database of containers (with their variables) and
// its lock files, which it makes 0644 whatever the umask. The folders above
// them must stay traversable for the apps' id ranges (Podman makes them
// 0711, so an app's root can reach its copy of the image), so these files
// themselves must not be readable. The folders of each container and layer
// are 0700 already.
func (p *Podman) tighten() {
	storage := p.storage()
	for _, dir := range []string{storage, filepath.Join(storage, "overlay-containers"), filepath.Join(storage, "overlay-images"), filepath.Join(storage, "overlay-layers"), filepath.Join(storage, "libpod")} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 == 0 {
				continue
			}
			if err := os.Chmod(filepath.Join(dir, e.Name()), info.Mode().Perm()&0o700); err != nil {
				p.Log.Warn("making a file of podman private", "file", e.Name(), "err", err)
			}
		}
	}
}

// psEntry is what the service reads of `podman ps --format json`.
type psEntry struct {
	ID        string            `json:"Id"`
	Names     []string          `json:"Names"`
	State     string            `json:"State"`
	Labels    map[string]string `json:"Labels"`
	StartedAt int64             `json:"StartedAt"`
}

// Containers implements Runtime.
func (p *Podman) Containers(ctx context.Context) ([]Container, error) {
	out, err := p.podman(ctx, time.Minute, "ps", "--all", "--format", "json", "--filter", "label="+labelApp)
	if err != nil {
		return nil, err
	}
	var list []psEntry
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("podman ps: unreadable answer: %v", err)
	}
	cs := make([]Container, 0, len(list))
	for _, e := range list {
		if len(e.Names) == 0 {
			continue
		}
		c := Container{
			Name: e.Names[0], ID: e.ID, App: e.Labels[labelApp], Version: e.Labels[labelVersion],
			Spec: e.Labels[labelSpec], Running: e.State == "running",
		}
		if e.StartedAt > 0 {
			c.StartedAt = time.Unix(e.StartedAt, 0)
		}
		cs = append(cs, c)
	}
	return cs, nil
}

// Start implements Runtime.
func (p *Podman) Start(ctx context.Context, s Start) error {
	if p.parent == "" {
		return errors.New("the control groups for apps are not set up")
	}
	for _, f := range []string{s.LogPath, s.EnvFile} {
		if !sandbox.InDir(p.Work, f) || strings.ContainsAny(f, ":,=") {
			return fmt.Errorf("%s is not a file of the app disk", f)
		}
	}
	for _, m := range s.Sockets {
		if !sandbox.InDir(p.Work, m.Source) && (p.DataMount == "" || !sandbox.InDir(p.DataMount, m.Source)) || strings.ContainsAny(m.Source+m.Target, ":,=") {
			return fmt.Errorf("%s is not a folder of the app disk", m.Source)
		}
	}
	if s.Engine != "" {
		if _, ok := dbengine.Get(s.Engine); !ok {
			return errors.New("unknown database engine")
		}
	}
	if s.Public != nil {
		inDisk := sandbox.InDir(p.Work, s.Public.TLS) || p.DataMount != "" && sandbox.InDir(p.DataMount, s.Public.TLS)
		if s.Engine == "" || !inDisk || strings.ContainsAny(s.Public.TLS, ":,=") || s.Public.Port < 1024 || s.Public.Port > 65535 {
			return errors.New("the public port or the TLS folder of the database is not valid")
		}
	}
	if s.Name != containerName(s.App, s.Version) || !apps.ValidApp(s.App) || !apps.ValidVersion(s.Version) || !apps.ValidImage(s.Image) {
		return errors.New("the app's names are not valid")
	}
	// A control group of its own per version, below the service's: its
	// memory.events tell whether the kernel stopped it at its memory
	// limit (Ended), and Stop removes it by its exact name.
	if err := p.cgroup(ctx, "kill", s.Name, nil); err != nil {
		return err
	}
	// The filter as it is now: the container's label names it, so a
	// container made with another filter is not kept (Matches).
	ai, err := p.client.info(ctx)
	if err != nil {
		return err
	}
	if ai.Problem != "" || ai.SeccompSum == "" || ai.Seccomp != p.seccomp {
		return fmt.Errorf("the app runtime cannot start apps: %s", ai.Problem)
	}
	p.seccompSum = ai.SeccompSum
	s.Spec = p.containerHash(s)
	if _, err := p.podman(ctx, 2*time.Minute, runArgs(s, p.parent+"/"+s.Name, p.seccomp)...); err != nil {
		p.remove(s.Name)
		var pe *sandbox.PodmanError
		if errors.As(err, &pe) {
			return errors.New(pe.Msg)
		}
		return err
	}
	// Its helpers below its limits, or it does not run.
	if err := p.client.post(ctx, "/cgroup", cgroupRequest{Op: "place", Name: s.Name, Limits: s.Limits}, nil); err != nil {
		p.remove(s.Name)
		_ = p.cgroup(context.Background(), "kill", s.Name, nil)
		return err
	}
	p.tighten()
	return nil
}

// containerHash is the label of the container of s: the hash of s's spec
// hash, of the content of the system call filter, and of the whole command
// line the runtime uses for it now, without the name servers (they change
// without a new container) and the file of variables (its path is the
// same, its content is in the spec hash).
func (p *Podman) containerHash(s Start) string {
	spec := s.Spec
	s.Spec, s.Resolvers, s.EnvFile = "", nil, ""
	args := runArgs(s, p.parent+"/"+s.Name, p.seccomp)
	h := sha256.New()
	h.Write([]byte("ownpanel container 2\x00" + spec + "\x00" + p.seccompSum + "\x00"))
	for _, a := range args {
		h.Write([]byte(a + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Matches implements Runtime.
func (p *Podman) Matches(c Container, s Start) bool {
	return c.Spec != "" && p.parent != "" && p.seccompSum != "" && c.Spec == p.containerHash(s)
}

// inspected is what Verify reads of `podman inspect`.
type inspected struct {
	Image string `json:"Image"`
	State struct {
		Pid     int  `json:"Pid"`
		Running bool `json:"Running"`
	} `json:"State"`
	Mounts []inspectedMount `json:"Mounts"`
	Config struct {
		Healthcheck *healthcheck `json:"Healthcheck"`
		User        string       `json:"User"`
		Cmd         []string     `json:"Cmd"`
	} `json:"Config"`
	HostConfig struct {
		ReadonlyRootfs bool                     `json:"ReadonlyRootfs"`
		SecurityOpt    []string                 `json:"SecurityOpt"`
		NetworkMode    string                   `json:"NetworkMode"`
		PortBindings   map[string][]portBinding `json:"PortBindings"`
		CgroupParent   string                   `json:"CgroupParent"`
		Tmpfs          map[string]string        `json:"Tmpfs"`
		Binds          []string                 `json:"Binds"`
		CapAdd         []string                 `json:"CapAdd"`
		CapDrop        []string                 `json:"CapDrop"`
		Privileged     bool                     `json:"Privileged"`
		PidMode        string                   `json:"PidMode"`
		IpcMode        string                   `json:"IpcMode"`
		UTSMode        string                   `json:"UTSMode"`
		UsernsMode     string                   `json:"UsernsMode"`
		Memory         int64                    `json:"Memory"`
		MemorySwap     int64                    `json:"MemorySwap"`
		PidsLimit      int64                    `json:"PidsLimit"`
		Devices        []json.RawMessage        `json:"Devices"`
		Ulimits        []struct {
			Name string `json:"Name"`
			Soft int64  `json:"Soft"`
			Hard int64  `json:"Hard"`
		} `json:"Ulimits"`
	} `json:"HostConfig"`
}

// inspectedMount is a mount as `podman inspect` lists it.
type inspectedMount struct {
	Type        string   `json:"Type"`
	Source      string   `json:"Source"`
	Destination string   `json:"Destination"`
	RW          bool     `json:"RW"`
	Options     []string `json:"Options"`
}

// Verify implements Runtime.
func (p *Podman) Verify(ctx context.Context, c Container, s Start) error {
	out, err := p.podman(ctx, time.Minute, "inspect", "--type", "container", "--", c.Name)
	if err != nil {
		return err
	}
	var list []inspected
	if err := json.Unmarshal(out, &list); err != nil || len(list) != 1 {
		return fmt.Errorf("podman inspect: unreadable answer")
	}
	in := list[0]
	hc := in.HostConfig
	var nofile bool
	for _, u := range hc.Ulimits {
		if u.Name == "RLIMIT_NOFILE" && u.Soft == 65536 && u.Hard == 65536 {
			nofile = true
		}
	}
	checks := []struct {
		ok   bool
		what string
	}{
		{in.State.Running && in.State.Pid > 0, "it does not run"},
		{"sha256:"+strings.TrimPrefix(in.Image, "sha256:") == s.Image, "another image"},
		{hc.ReadonlyRootfs, "a writable root"},
		{sameSet(hc.SecurityOpt, []string{"no-new-privileges", "seccomp=" + p.seccomp}), "other security options"},
		{strings.HasPrefix(hc.NetworkMode, "slirp4netns"), "another network"},
		{portsOK(hc.PortBindings, s), "other ports"},
		{hc.CgroupParent == p.parent+"/"+s.Name, "another control group"},
		{len(hc.Tmpfs) == 1 && hc.Tmpfs["/tmp"] != "", "other memory file systems"},
		{mountsOK(in.Mounts, hc.Binds, s.mounts()), "mounts other than its data and socket folders"},
		{engineOK(in.Config.User, in.Config.Cmd, s), "another user or command than its database engine's or the one it asked for"},
		{len(hc.CapAdd) == 0 && !hc.Privileged && containsAll(hc.CapDrop, defaultCapabilities), "capabilities"},
		// Podman 4.3 calls a private IPC namespace "shareable": still the
		// container's own, never the server's or another container's.
		{hc.PidMode == "private" && (hc.IpcMode == "private" || hc.IpcMode == "shareable") && hc.UTSMode == "private" && hc.UsernsMode == "private", "shared namespaces"},
		{hc.Memory == s.Limits.MemoryBytes && hc.MemorySwap == s.Limits.MemoryBytes && hc.PidsLimit == int64(s.Limits.Processes), "other limits"},
		{len(hc.Devices) == 0, "devices"},
		{nofile, "another limit of open files"},
		{noHealthcheck(in.Config.Healthcheck), "a health check of its image"},
	}
	for _, c := range checks {
		if !c.ok {
			return errors.New("the container has " + c.what)
		}
	}
	// What the kernel says about its first process: no capabilities at
	// all, no way to gain privileges, and a system call filter.
	if err := checkProcess(in.State.Pid); err != nil {
		return err
	}
	// What the kernel mounted at its /data and its socket folders: the
	// app's own folders of the app disk, nothing else, with no set-user-ID,
	// devices or programs, the socket folders of databases it uses
	// read-only.
	if err := p.checkDataMount(in.State.Pid, s); err != nil {
		return err
	}
	if s.Public != nil && !sandbox.InDir(p.Work, s.Public.TLS) && (p.DataMount == "" || !sandbox.InDir(p.DataMount, s.Public.TLS)) {
		return errors.New("the TLS folder of the database is not on the app disk")
	}
	// Its user ids on the server: the app's own range.
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/uid_map", in.State.Pid))
	if err != nil {
		return err
	}
	want := fmt.Sprintf("0 %d %d", p.subStart+s.IDBase-1, IDsPerApp)
	if got := strings.Join(strings.Fields(string(data)), " "); p.subStart == 0 || got != want {
		return fmt.Errorf("the container runs with the user ids %q instead of %q", got, want)
	}
	return nil
}

// defaultCapabilities are those Podman gives a container unless told not
// to (containers.conf's default_capabilities); `--cap-drop all` drops them.
var defaultCapabilities = []string{"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_FOWNER", "CAP_FSETID", "CAP_KILL", "CAP_NET_BIND_SERVICE", "CAP_SETFCAP", "CAP_SETGID", "CAP_SETPCAP", "CAP_SETUID", "CAP_SYS_CHROOT"}

// checkProcess reads /proc/pid/status of a container's first process.
func checkProcess(pid int) error {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return err
	}
	return checkStatus(string(data))
}

// checkStatus checks a process's status: every capability set empty,
// no_new_privs set, a system call filter in place (mode 2).
func checkStatus(status string) error {
	want := map[string]string{
		"CapInh": "0000000000000000", "CapPrm": "0000000000000000", "CapEff": "0000000000000000",
		"CapBnd": "0000000000000000", "CapAmb": "0000000000000000",
		"NoNewPrivs": "1", "Seccomp": "2",
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(status, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if w, known := want[k]; ok && known {
			if strings.TrimSpace(v) != w {
				return fmt.Errorf("the container's process has %s %s instead of %s", k, strings.TrimSpace(v), w)
			}
			seen[k] = true
		}
	}
	if len(seen) != len(want) {
		return errors.New("the container's process does not show its capabilities, privileges and filter")
	}
	return nil
}

func sameSet(a, b []string) bool {
	return len(a) == len(b) && containsAll(a, b) && containsAll(b, a)
}

func containsAll(have, want []string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

// Ended implements Runtime.
func (p *Podman) Ended(ctx context.Context, name string) (Ended, error) {
	out, err := p.podman(ctx, time.Minute, "inspect", "--type", "container", "--format", "{{.State.OOMKilled}} {{.State.ExitCode}}", "--", name)
	if err != nil {
		return Ended{ExitCode: -1}, err
	}
	var e Ended
	var oom string
	if _, err := fmt.Sscan(string(out), &oom, &e.ExitCode); err != nil {
		return Ended{ExitCode: -1}, err
	}
	// Podman does not notice the kernel's OOM killer for a container that
	// runs detached; the version's control group does.
	var cg cgroupAnswer
	_ = p.cgroup(ctx, "oom", name, &cg)
	e.OutOfMemory = oom == "true" || cg.OOMKills > 0
	return e, nil
}

// Stop implements Runtime: the app gets SIGTERM and 10 seconds, then
// everything of it is killed, its container removed, and every process
// left in its control group killed at once (cgroup.kill).
func (p *Podman) Stop(ctx context.Context, name string) error {
	if _, err := p.podman(ctx, time.Minute, "stop", "--ignore", "--time", "10", "--", name); err != nil {
		p.Log.Warn("stopping an app", "container", name, "err", err)
	}
	if err := p.remove(name); err != nil {
		return err
	}
	return p.cgroup(ctx, "kill", name, nil)
}

// cgroup runs an operation on the control group of a version in the
// runtime (see agent.go).
func (p *Podman) cgroup(ctx context.Context, op, name string, out *cgroupAnswer) error {
	if p.client == nil {
		p.client = newAgentClient(p.Agent)
	}
	var ans cgroupAnswer
	if err := p.client.post(ctx, "/cgroup", cgroupRequest{Op: op, Name: name}, &ans); err != nil {
		return err
	}
	if out != nil {
		*out = ans
	}
	return nil
}

func (p *Podman) remove(name string) error {
	_, err := p.podman(context.Background(), time.Minute, "rm", "--force", "--ignore", "--volumes", "--time", "0", "--", name)
	return err
}

type imageEntry struct {
	ID      string `json:"Id"`
	Size    int64  `json:"Size"`
	Created int64  `json:"Created"`
}

// Images implements Runtime.
func (p *Podman) Images(ctx context.Context) ([]apps.Image, error) {
	out, err := p.podman(ctx, time.Minute, "images", "--format", "json")
	if err != nil {
		return nil, err
	}
	var list []imageEntry
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("podman images: unreadable answer: %v", err)
	}
	imgs := make([]apps.Image, 0, len(list))
	for _, e := range list {
		id := "sha256:" + strings.TrimPrefix(e.ID, "sha256:")
		if !apps.ValidImage(id) {
			continue
		}
		img := apps.Image{ID: id, Bytes: e.Size}
		if e.Created > 0 {
			img.CreatedAt = time.Unix(e.Created, 0).UTC().Format(time.RFC3339)
		}
		imgs = append(imgs, img)
	}
	return imgs, nil
}

// HasImage implements Runtime.
func (p *Podman) HasImage(ctx context.Context, id string) (bool, error) {
	if !apps.ValidImage(id) {
		return false, nil
	}
	_, err := p.podman(ctx, time.Minute, "image", "exists", "--", strings.TrimPrefix(id, "sha256:"))
	if err == nil {
		return true, nil
	}
	if agentExitCode(err) == 1 {
		return false, nil
	}
	return false, err
}

// RemoveImage implements Runtime. An image a container still uses stays.
func (p *Podman) RemoveImage(ctx context.Context, id string) error {
	if !apps.ValidImage(id) {
		return errors.New("not an image ID")
	}
	_, err := p.podman(ctx, 5*time.Minute, "rmi", "--", strings.TrimPrefix(id, "sha256:"))
	return err
}

// SetResolvers implements Runtime (the runtime writes the container's
// resolv.conf in place).
func (p *Podman) SetResolvers(ctx context.Context, name string, addrs []netip.Addr) error {
	if p.client == nil {
		p.client = newAgentClient(p.Agent)
	}
	list := make([]string, len(addrs))
	for i, a := range addrs {
		list[i] = a.String()
	}
	return p.client.post(ctx, "/resolv", resolvRequest{Name: name, Addrs: list}, nil)
}

// RemoveTree implements Runtime: inside the app user's namespace, where it
// is root over the files of every id its containers used.
func (p *Podman) RemoveTree(ctx context.Context, dir string) error {
	if !sandbox.InDir(p.Work, dir) {
		return fmt.Errorf("refusing to remove %s: not on the app disk", dir)
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if _, err := p.podman(ctx, 10*time.Minute, "unshare", "rm", "-rf", "--one-file-system", "--", dir); err != nil {
		if rerr := os.RemoveAll(dir); rerr != nil {
			return fmt.Errorf("%v; %v", err, rerr)
		}
	}
	return nil
}

// LoadImage loads an image archive (as `podman save` writes it) into the
// service's store and returns what Podman said. It is for tests and for
// administrators until images are built on the server (#142): it runs as
// the app user, through the runtime agent, and the panel cannot reach it.
func (p *Podman) LoadImage(ctx context.Context, file string) (string, error) {
	if _, err := os.Stat(filepath.Join(p.Work, dirImages)); err != nil {
		return "", fmt.Errorf("the app disk is not ready (%v): is the app service running?", err)
	}
	out, err := p.podman(ctx, 30*time.Minute, "load", "--quiet", "--input", file)
	p.tighten()
	return strings.TrimSpace(string(out)), err
}

// mountsOK: the container has exactly the mounts of want (its data folder
// at apps.DataPath, writable, and its socket folders), each a bind mount of
// its source with nosuid, nodev and noexec, writable or read-only as
// wanted.
func mountsOK(mounts []inspectedMount, binds []string, want []wantMount) bool {
	if len(mounts) != len(want) || len(binds) != len(want) {
		return false
	}
	for _, w := range want {
		if w.source == "" {
			return false
		}
		i := slices.IndexFunc(mounts, func(m inspectedMount) bool { return m.Destination == w.target })
		if i < 0 {
			return false
		}
		m := mounts[i]
		if m.Type != "bind" || m.Source != w.source || m.RW != w.write {
			return false
		}
		j := slices.IndexFunc(binds, func(b string) bool { return strings.HasPrefix(b, w.source+":"+w.target+":") })
		if j < 0 {
			return false
		}
		opts := strings.Split(strings.TrimPrefix(binds[j], w.source+":"+w.target+":"), ",")
		if !containsAll(opts, []string{"nosuid", "nodev", "noexec"}) || slices.Contains(opts, "ro") == w.write {
			return false
		}
	}
	return true
}

// engineOK: a database runs as its engine's user with its arguments; an
// app as the user it asked for (apps.Spec.User) or else as its image says
// (no user of the service's choosing).
func engineOK(user string, cmd []string, s Start) bool {
	public := s.Public != nil
	if s.Engine == "" {
		return !public && (s.User == "" || user == s.User)
	}
	e, ok := dbengine.Get(s.Engine)
	return ok && user == e.User && slices.Equal(cmd, e.ServerArgs(s.Limits.MemoryBytes, public))
}

// portBinding is a published port as `podman inspect` lists it.
type portBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

// portsOK: the container is published on exactly its port on the
// server's loopback and, for an exposed database, on its public port of
// every address of the server (#240), nothing else.
func portsOK(bindings map[string][]portBinding, s Start) bool {
	type pub struct{ container, ip, host string }
	want := []pub{{fmt.Sprintf("%d/tcp", s.Port), "127.0.0.1", strconv.Itoa(s.HostPort)}}
	if e, ok := dbengine.Get(s.Engine); ok && s.Public != nil {
		want = append(want, pub{fmt.Sprintf("%d/tcp", e.Port), "", strconv.Itoa(s.Public.Port)})
	} else if s.Public != nil {
		return false
	}
	var have []pub
	for port, list := range bindings {
		for _, b := range list {
			ip := b.HostIP
			if ip == "0.0.0.0" || ip == "::" {
				ip = ""
			}
			have = append(have, pub{port, ip, b.HostPort})
		}
	}
	if len(have) != len(want) {
		return false
	}
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

// checkDataMount reads the mounts of the container's first process: those
// at apps.DataPath, apps.SocketsPath and the targets of s's mounts must be
// exactly s's folders (their paths on the app disk, on the app disk's
// device), with nosuid, nodev and noexec, and nothing may be mounted below
// them.
func (p *Podman) checkDataMount(pid int, s Start) error {
	mnt := p.DataMount
	if mnt == "" {
		mnt = p.Work
	}
	var st syscall.Stat_t
	if err := syscall.Stat(p.Work, &st); err != nil {
		return err
	}
	var want []kernelMount
	for _, m := range s.mounts() {
		rel, err := filepath.Rel(mnt, m.source)
		if err != nil || !filepath.IsLocal(rel) {
			return errors.New("a folder mounted into the container is not on the app disk")
		}
		want = append(want, kernelMount{point: m.target, root: "/" + rel, write: m.write})
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/mountinfo", pid))
	if err != nil {
		return err
	}
	dev := fmt.Sprintf("%d:%d", unixMajor(uint64(st.Dev)), unixMinor(uint64(st.Dev)))
	return checkMountinfo(string(data), dev, want)
}

// kernelMount is a mount as the kernel must show it in a container.
type kernelMount struct {
	point, root string
	write       bool
}

func unixMajor(dev uint64) uint64 { return ((dev >> 8) & 0xfff) | ((dev >> 32) &^ 0xfff) }
func unixMinor(dev uint64) uint64 { return (dev & 0xff) | ((dev >> 12) &^ 0xff) }

// checkMountinfo checks the mounts of a container (mountinfo) at and below
// apps.DataPath, apps.SocketsPath and every wanted mount point: exactly one
// at each wanted point, of device dev, of the folder root of it, with
// nosuid, nodev, noexec and rw or ro as wanted; none anywhere else there.
func checkMountinfo(mountinfo, dev string, want []kernelMount) error {
	watched := []string{apps.DataPath, apps.SocketsPath}
	for _, w := range want {
		watched = append(watched, w.point)
	}
	under := func(point string) bool {
		return slices.ContainsFunc(watched, func(w string) bool { return point == w || strings.HasPrefix(point, w+"/") })
	}
	found := map[string]int{}
	for _, line := range strings.Split(mountinfo, "\n") {
		f := strings.Fields(line)
		if len(f) < 10 {
			continue
		}
		point := unescapeMountinfo(f[4])
		if !under(point) {
			continue
		}
		opts := strings.Split(f[5], ",")
		i := slices.IndexFunc(want, func(w kernelMount) bool { return w.point == point })
		ok := i >= 0
		if ok {
			w := want[i]
			mode := "ro"
			if w.write {
				mode = "rw"
			}
			ok = f[2] == dev && unescapeMountinfo(f[3]) == w.root && containsAll(opts, []string{mode, "nosuid", "nodev", "noexec"})
		}
		if !ok {
			return fmt.Errorf("the container has %s mounted from %s %s with %s", point, f[2], f[3], f[5])
		}
		found[point]++
	}
	for _, w := range want {
		if found[w.point] != 1 {
			return fmt.Errorf("the container has %d mounts at %s instead of one", found[w.point], w.point)
		}
	}
	return nil
}

// unescapeMountinfo undoes the octal escapes of mountinfo.
func unescapeMountinfo(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
