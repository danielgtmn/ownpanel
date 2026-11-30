package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// The runtime agent. Apps must keep running while the app service (the
// control plane: the panel's socket, what should run, restarts, health
// checks) is restarted or replaced by an update. Everything a running
// container needs besides itself is a process Podman starts: conmon, the
// user-space network (slirp4netns), the port forwarder (rootlessport) and
// Podman's keeper of the user namespace. Those land in the control group
// of whoever runs Podman, and stopping a unit kills its control group.
//
// So the app service never runs Podman itself. A second, long-lived unit,
// ownpanel-apps-runtime.service (same user), runs `ownpaneld app-service
// -runtime`: it takes over the control group systemd delegates to it, and
// runs the Podman commands the app service sends over a socket only their
// user can open. Every process of every app lives below that unit:
// restarting the app service touches none of them, and stopping the
// runtime unit (uninstall, `install.sh --no-apps`, a deliberate stop of
// every app) kills all of them at once. An update gives the runtime its
// new code with systemctl reload: it re-executes itself, the same process
// in the same control group, and no app stops.
//
// Both run as ownpanel-apps; the socket is not a boundary between them,
// but the agent still runs only the Podman commands the service uses, with
// its own fixed options and environment.

// AgentProtocol changes when the agent's requests or answers change. An
// update replaces the runtime's code in place (it re-executes itself on
// systemctl reload), so both sides speak the same one afterwards; the app
// service refuses to work with a runtime that speaks another.
const AgentProtocol = 7

// AgentInfo is what the agent says about itself.
type AgentInfo struct {
	Protocol int `json:"protocol"`
	// Cgroups is the control group delegated to the runtime unit, below
	// which every container runs.
	CgroupBase   string `json:"cgroup_base"`
	CgroupSub    string `json:"cgroup_sub"`
	CgroupParent string `json:"cgroup_parent"`
	// RunRoot is Podman's state of running containers; Seccomp the
	// system call filter of containers.
	RunRoot string `json:"run_root"`
	Seccomp string `json:"seccomp"`
	// SeccompSum is the SHA-256 of the filter's content now: part of the
	// label of a container (containerHash), so a changed filter makes new
	// containers.
	SeccompSum string `json:"seccomp_sum"`
	// Problem says why the agent cannot run containers (e.g. the control
	// group is not delegated); empty when it can.
	Problem       string `json:"problem,omitempty"`
	ProblemReason string `json:"problem_reason,omitempty"`
}

type agentRequest struct {
	Args    []string `json:"args"`
	Seconds int      `json:"seconds"`
}

// cgroupRequest is an operation on the control group of one version
// (Sub/Name, Name a container name of the service).
type cgroupRequest struct {
	Op   string `json:"op"` // "kill", "oom", "place" or "usage"
	Name string `json:"name"`
	// Limits of the version, for "place".
	Limits apps.Limits `json:"limits"`
}

type cgroupAnswer struct {
	OOMKills int `json:"oom_kills"`
	// Moved is how many helper processes "place" moved.
	Moved int `json:"moved"`
	// Usage is what "usage" measured.
	Usage *cgroupUsage `json:"usage,omitempty"`
}

// Headroom of a version's control group over the limits of its
// container: what conmon, slirp4netns and the port forwarder may use.
const (
	helperMemory    = 128 << 20
	helperProcesses = 64
)

// sweepRequest kills the processes of every version's control group but
// those named in Keep (the containers the app service adopted).
type sweepRequest struct {
	Keep []string `json:"keep"`
}

// resolvRequest gives a running container new name servers.
type resolvRequest struct {
	Name  string   `json:"name"`
	Addrs []string `json:"addrs"`
}

type agentAnswer struct {
	Stdout []byte `json:"stdout"`
	// Stderr is the first line of what Podman printed on standard error.
	Stderr string `json:"stderr,omitempty"`
	// Detail is all of it (sandbox.PodmanError.Detail).
	Detail string `json:"detail,omitempty"`
	// Exit is Podman's exit code: 0 for success, -1 when it did not run.
	Exit int `json:"exit"`
}

// agentCommands are the Podman commands the agent runs.
var agentCommands = []string{"version", "unshare", "ps", "inspect", "run", "stop", "rm", "images", "image", "load", "rmi", "volume"}

// Agent runs Podman for the app service.
type Agent struct {
	Podman *sandbox.Podman
	Log    *slog.Logger
	// Cgroups is set up by the caller (DelegateCgroups) before anything
	// else runs; nil when that failed (Info says why).
	Cgroups       *sandbox.Cgroups
	Problem       string
	ProblemReason string
	// Seccomp is the system call filter of containers, root's (written by
	// ownpanel-apps-setup).
	Seccomp string
	// Work is the app disk (the apps' data folders are below it).
	Work string
}

// Handler is the agent's side of its socket.
func (a *Agent) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /info", func(rw http.ResponseWriter, r *http.Request) {
		info := AgentInfo{Protocol: AgentProtocol, RunRoot: a.Podman.RunRoot(), Seccomp: a.Seccomp, Problem: a.Problem, ProblemReason: a.ProblemReason}
		sum, err := a.seccompSum()
		if err != nil && info.Problem == "" {
			info.Problem, info.ProblemReason = err.Error(), apps.UnavailableRuntime
		}
		info.SeccompSum = sum
		if a.Cgroups != nil {
			info.CgroupBase, info.CgroupSub, info.CgroupParent = a.Cgroups.Base, a.Cgroups.Sub, a.Cgroups.Parent
		}
		writeJSON(rw, info)
	})
	mux.HandleFunc("POST /podman", func(rw http.ResponseWriter, r *http.Request) {
		var req agentRequest
		dec := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || len(req.Args) == 0 || !slices.Contains(agentCommands, req.Args[0]) {
			writeError(rw, errorf(statusBadRequest, "not a podman command of the app service"))
			return
		}
		if req.Args[0] == "run" && a.Cgroups == nil {
			writeError(rw, errorf(statusUnavailable, "the runtime cannot run containers: %s", a.Problem))
			return
		}
		if req.Args[0] == "run" {
			if _, err := a.seccompSum(); err != nil {
				writeError(rw, errorf(statusUnavailable, "%v", err))
				return
			}
		}
		// In the images area (made by the app service), so what Podman
		// unpacks counts against its quota.
		if _, err := os.Stat(filepath.Dir(a.Podman.TmpDir)); err == nil {
			_ = os.MkdirAll(a.Podman.TmpDir, 0o700)
		}
		timeout := time.Duration(min(max(req.Seconds, 1), 3600)) * time.Second
		// Not the request's context: a container that is being made must
		// not be left half made because the app service went away.
		out, err := a.Podman.Run(context.Background(), timeout, req.Args...)
		ans := agentAnswer{Stdout: out}
		if err != nil {
			ans.Exit = sandbox.ExitCode(err)
			var pe *sandbox.PodmanError
			if errors.As(err, &pe) {
				ans.Stderr, ans.Detail = pe.Msg, pe.Detail
			} else {
				ans.Stderr = err.Error()
			}
			if ans.Exit == 0 {
				ans.Exit = -1
			}
		}
		writeJSON(rw, ans)
	})
	mux.HandleFunc("POST /cgroup", func(rw http.ResponseWriter, r *http.Request) {
		var req cgroupRequest
		dec := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || !validContainerName(req.Name) || a.Cgroups == nil {
			writeError(rw, errorf(statusBadRequest, "not a control group of the app service"))
			return
		}
		var ans cgroupAnswer
		switch req.Op {
		case "kill":
			// Fails while a process of the version is left: the app service
			// keeps the version's port and ids until it is gone.
			if err := a.Cgroups.KillTree(req.Name); err != nil {
				writeError(rw, errorf(statusUnavailable, "%v", err))
				return
			}
		case "oom":
			ans.OOMKills = a.Cgroups.OOMKills(req.Name)
		case "place":
			n, err := a.place(r.Context(), req.Name, req.Limits)
			if err != nil {
				writeError(rw, errorf(statusUnavailable, "the helpers of the app could not be put below its limits: %v", err))
				return
			}
			ans.Moved = n
		case "usage":
			u, err := readCgroupUsage(filepath.Join(a.Cgroups.Base, a.Cgroups.Sub, req.Name))
			if err != nil {
				writeError(rw, errorf(statusNotFound, "the app does not run"))
				return
			}
			ans.Usage = &u
		default:
			writeError(rw, errorf(statusBadRequest, "unknown operation"))
			return
		}
		writeJSON(rw, ans)
	})
	mux.HandleFunc("POST /sweep", func(rw http.ResponseWriter, r *http.Request) {
		var req sweepRequest
		dec := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 64<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || a.Cgroups == nil {
			writeError(rw, errorf(statusBadRequest, "not a request of the app service"))
			return
		}
		var failed []string
		for _, name := range a.Cgroups.Groups() {
			if slices.Contains(req.Keep, name) {
				continue
			}
			if err := a.Cgroups.KillTree(name); err != nil {
				failed = append(failed, err.Error())
			}
		}
		if len(failed) > 0 {
			writeError(rw, errorf(statusUnavailable, "%s", strings.Join(failed, "; ")))
			return
		}
		writeJSON(rw, struct{}{})
	})
	mux.HandleFunc("POST /resolv", func(rw http.ResponseWriter, r *http.Request) {
		var req resolvRequest
		dec := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || !validContainerName(req.Name) || len(req.Addrs) == 0 || len(req.Addrs) > 3 {
			writeError(rw, errorf(statusBadRequest, "not a container of the app service"))
			return
		}
		var addrs []netip.Addr
		for _, s := range req.Addrs {
			ad, err := netip.ParseAddr(s)
			if err != nil {
				writeError(rw, errorf(statusBadRequest, "not an address"))
				return
			}
			addrs = append(addrs, ad)
		}
		if err := a.setResolvers(r.Context(), req.Name, addrs); err != nil {
			writeError(rw, err)
			return
		}
		writeJSON(rw, struct{}{})
	})
	a.dataRoutes(mux)
	a.dbRoutes(mux)
	return mux
}

// seccompSum checks that the system call filter of containers is root's
// (ownpanel-apps-setup writes it at every start) and returns the SHA-256
// of its content.
func (a *Agent) seccompSum() (string, error) {
	if err := sandbox.CheckRootFile(a.Seccomp); err != nil {
		return "", fmt.Errorf("the system call filter for apps is not in place: %v (is ownpanel-apps-setup running?)", err)
	}
	data, err := os.ReadFile(a.Seccomp)
	if err != nil {
		return "", fmt.Errorf("the system call filter for apps is not readable: %v", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// setResolvers writes a running container's resolv.conf (in Podman's state
// of the container, bound into it) in place.
func (a *Agent) setResolvers(ctx context.Context, name string, addrs []netip.Addr) error {
	out, err := a.Podman.Run(ctx, time.Minute, "inspect", "--type", "container", "--format", "{{.ResolvConfPath}}", "--", name)
	if err != nil {
		return err
	}
	path := strings.TrimSpace(string(out))
	if !sandbox.InDir(a.Podman.RunRoot(), path) && !sandbox.InDir(a.Podman.Storage, path) {
		return fmt.Errorf("the container's resolv.conf is not where it should be: %s", path)
	}
	var text strings.Builder
	text.WriteString("search .\n")
	for _, ad := range addrs {
		text.WriteString("nameserver " + ad.String() + "\n")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(text.String()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// place puts the processes Podman started for a version besides its
// container (conmon, its user-space network slirp4netns, its port
// forwarder) into the version's control group, and limits that group to
// the version's processor time and its memory and processes plus a little
// headroom: so the network a version uses counts against its own limits,
// not against everybody's.
func (a *Agent) place(ctx context.Context, name string, l apps.Limits) (int, error) {
	out, err := a.Podman.Run(ctx, time.Minute, "inspect", "--type", "container", "--format", "{{.State.Running}} {{.State.Pid}} {{.State.ConmonPid}} {{.NetworkSettings.SandboxKey}}", "--", name)
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(out))
	if len(f) < 3 {
		return 0, errors.New("podman did not name the container's processes")
	}
	if f[0] != "true" {
		// It ended already (the app service sees it as a crash); its
		// helpers end with it.
		return 0, nil
	}
	f = f[1:]
	pid, err1 := strconv.Atoi(f[0])
	conmon, err2 := strconv.Atoi(f[1])
	if err1 != nil || err2 != nil || pid <= 0 {
		return 0, nil
	}
	sandboxKey := ""
	if len(f) > 2 {
		sandboxKey = f[2]
	}
	group := filepath.Join(a.Cgroups.Base, a.Cgroups.Sub, name)
	if _, err := os.Stat(group); err != nil {
		return 0, err
	}
	limits := map[string]string{
		"cpu.max":         fmt.Sprintf("%d 100000", l.CPUMillis*100),
		"memory.max":      strconv.FormatInt(l.MemoryBytes+helperMemory, 10),
		"memory.swap.max": "0",
		"pids.max":        strconv.Itoa(l.Processes + helperProcesses),
	}
	for file, value := range limits {
		if err := os.WriteFile(filepath.Join(group, file), []byte(value), 0); err != nil {
			return 0, err
		}
	}
	helpers := filepath.Join(group, "helpers")
	if err := os.MkdirAll(helpers, 0o755); err != nil {
		return 0, err
	}
	pids := findHelpers(os.Getuid(), pid, conmon, sandboxKey)
	moved := 0
	for _, p := range pids {
		if err := os.WriteFile(filepath.Join(helpers, "cgroup.procs"), []byte(strconv.Itoa(p)), 0); err == nil {
			moved++
		}
	}
	if moved == 0 {
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); err != nil {
			return 0, nil // it ended meanwhile
		}
		return 0, errors.New("no helper process found")
	}
	return moved, nil
}

// findHelpers lists the processes of uid that Podman runs for the
// container whose first process is pid: conmon, slirp4netns (named by the
// container's network namespace or pid) and the port forwarder (the
// parent of the process it runs inside that namespace).
func findHelpers(uid, pid, conmon int, sandboxKey string) []int {
	netns := func(p int) uint64 {
		var st syscall.Stat_t
		if err := syscall.Stat(fmt.Sprintf("/proc/%d/ns/net", p), &st); err != nil {
			return 0
		}
		return st.Ino
	}
	want := netns(pid)
	found := map[int]bool{}
	if conmon > 0 {
		found[conmon] = true
	}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		p, err := strconv.Atoi(e.Name())
		if err != nil || p == pid {
			continue
		}
		var st syscall.Stat_t
		if syscall.Stat(fmt.Sprintf("/proc/%d", p), &st) != nil || int(st.Uid) != uid {
			continue
		}
		comm, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", p))
		cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", p))
		args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
		switch {
		case strings.TrimSpace(string(comm)) == "slirp4netns" &&
			(sandboxKey != "" && slices.Contains(args, sandboxKey) || slices.Contains(args, strconv.Itoa(pid))):
			found[p] = true
		case want != 0 && netns(p) == want:
			// A helper inside the container's network (the port
			// forwarder's child) and its parent, the forwarder.
			found[p] = true
			if pp := parentPid(p); pp > 1 {
				found[pp] = true
			}
		}
	}
	out := make([]int, 0, len(found))
	for p := range found {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

func parentPid(p int) int {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", p))
	if err != nil {
		return 0
	}
	// pid (comm) state ppid ...; comm may hold spaces and parentheses.
	s := string(data)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(f[1])
	return n
}

// validContainerName: a name the service gives containers.
func validContainerName(name string) bool {
	app, ver, ok := strings.Cut(strings.TrimPrefix(name, "ownpanel-app-"), "_")
	return ok && strings.HasPrefix(name, "ownpanel-app-") && apps.ValidApp(app) && apps.ValidVersion(ver)
}

// WatchFilter checks every interval that root's packet filter for apps
// is in place (as the app service does), and kills every app at once when
// it is not: so that no app runs without it also while the app service is
// stopped, restarting or being updated. guard is FilterGuard.Protected.
func (a *Agent) WatchFilter(ctx context.Context, every time.Duration, guard func() error) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if a.Cgroups == nil {
			continue
		}
		if err := guard(); err != nil {
			if len(a.Cgroups.Populated("")) > 0 {
				a.Log.Error("the packet filter for apps is gone: killing every app", "err", err)
				a.Cgroups.Kill("")
			}
		}
	}
}

// StopApps ends every app when the runtime unit stops: systemd has sent
// every process of the unit SIGTERM; the apps get grace to finish, then
// what is left (an app that ignores SIGTERM) is killed at once with
// cgroup.kill and the groups are removed, so the stop is quick and the
// next start of the unit finds a clean control group.
func (a *Agent) StopApps(grace time.Duration) {
	if a.Cgroups == nil {
		return
	}
	for end := time.Now().Add(grace); time.Now().Before(end) && len(a.Cgroups.Populated("")) > 0; {
		time.Sleep(200 * time.Millisecond)
	}
	a.Cgroups.Kill("")
}

// ServeAgent answers on ln until ctx ends, then gives the requests it is
// answering up to drain() to finish, and returns once they did.
func ServeAgent(ctx context.Context, a *Agent, ln net.Listener, drain func() time.Duration) error {
	srv := &http.Server{Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), drain())
		defer cancel()
		if err := srv.Shutdown(shut); err != nil {
			srv.Close()
		}
	}()
	err := srv.Serve(ln)
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-drained
	return nil
}

// ListenAgent opens the agent's socket, mode 0600: only the app user.
func ListenAgent(path string) (net.Listener, error) {
	ln, err := Listen(path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// agentClient is the app service's side of the agent's socket.
type agentClient struct {
	hc *http.Client
}

func newAgentClient(path string) *agentClient {
	return &agentClient{hc: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 3 * time.Second}
			return d.DialContext(ctx, "unix", path)
		},
		MaxIdleConns:    4,
		IdleConnTimeout: 30 * time.Second,
	}}}
}

// post sends a JSON request to the agent and decodes its answer into out.
func (c *agentClient) post(ctx context.Context, path string, in, out any) error {
	body, _ := json.Marshal(in)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://agent"+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("the app runtime does not answer (systemctl status ownpanel-apps-runtime): %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("the app runtime: %s", strings.TrimSpace(string(text)))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(out)
}

func (c *agentClient) info(ctx context.Context) (AgentInfo, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent/info", nil)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := c.hc.Do(req.WithContext(ctx))
	if err != nil {
		return AgentInfo{}, fmt.Errorf("the app runtime does not answer (systemctl status ownpanel-apps-runtime): %w", err)
	}
	defer resp.Body.Close()
	var info AgentInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&info); err != nil {
		return AgentInfo{}, fmt.Errorf("the app runtime: unreadable answer: %w", err)
	}
	return info, nil
}

// podman runs a Podman command through the agent. Errors look like those
// of sandbox.Podman.Run: a *sandbox.PodmanError with the first line of
// Podman's output (and all of it as Detail), wrapping an exitError with Podman's exit code.
func (c *agentClient) podman(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	body, _ := json.Marshal(agentRequest{Args: args, Seconds: int(timeout / time.Second)})
	ctx, cancel := context.WithTimeout(ctx, timeout+30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://agent/podman", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the app runtime does not answer (systemctl status ownpanel-apps-runtime): %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, &sandbox.PodmanError{Command: args[0], Msg: string(text), Err: exitError(-1)}
	}
	var ans agentAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&ans); err != nil {
		return nil, fmt.Errorf("the app runtime: unreadable answer: %w", err)
	}
	if ans.Exit != 0 {
		return ans.Stdout, &sandbox.PodmanError{Command: args[0], Msg: ans.Stderr, Detail: ans.Detail, Err: exitError(ans.Exit)}
	}
	return ans.Stdout, nil
}

// exitError is Podman's exit code, as the agent reported it.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// ExitCode is the code of err (from the agent), or -1.
func agentExitCode(err error) int {
	var e exitError
	if errors.As(err, &e) {
		return int(e)
	}
	return -1
}
