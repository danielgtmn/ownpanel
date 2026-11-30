//go:build podman && linux

// Isolation tests against a real app service: run as root on a server
// where install.sh set apps up (Debian 12+, Ubuntu 24.04+):
//
//	CGO_ENABLED=0 GOOS=linux go test -c -tags podman -o apps-isolation.test ./internal/apps
//	sudo systemctl stop ownpaneld   # its reconcile loop removes apps without a site
//	sudo ./apps-isolation.test -test.v
//
// The test binary is also the app: it packs itself into a one-layer image
// (no registry is needed), loads it into the app service's store as the
// app user (ownpaneld app-service -load-image) and runs versions of it in
// different modes (OWNPANEL_APPTEST_MODE): a plain web app, a hostile one
// that probes its walls from the inside, a fork bomb, a memory eater, one
// that crashes. The tests check from the inside (the app's log) and from
// the outside (as root and as other users of the server) that every app
// stayed in its place. OWNPANEL_APPS_SOCKET overrides the socket,
// OWNPANEL_PANEL_ADDR the panel's address (default 127.0.0.1:8600). With
// the build service set up as well, a real build checks that builds cannot
// reach apps either.
package apps_test

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/build"
)

const (
	modeEnv   = "OWNPANEL_APPTEST_MODE"
	idEnv     = "OWNPANEL_APPTEST_ID"
	appsUser  = "ownpanel-apps"
	appsHome  = "/var/lib/ownpanel-apps/home"
	appPort   = 8080
	secretVal = "apptest-secret-0f3b9c"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(modeEnv); mode != "" {
		runMode(mode)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// ---------------------------------------------------------------------------
// Inside the container (and the helpers run as other users of the server).

func runMode(mode string) {
	switch mode {
	case "serve":
		serve()
	case "hostile":
		hostile()
		serve()
	case "datahostile":
		dataHostile()
		serve()
	case "linger":
		signal.Ignore(syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
		for {
			time.Sleep(time.Hour)
		}
	case "crash":
		fmt.Println("crashing on purpose")
		os.Exit(1)
	case "eat":
		var keep [][]byte
		for {
			b := make([]byte, 16<<20)
			for i := range b {
				b[i] = 1
			}
			keep = append(keep, b)
			fmt.Println("ate", len(keep)*16, "MB")
		}
	case "forkbomb":
		fmt.Println("fork bomb starting")
		for {
			cmd := exec.Command("/probe")
			cmd.Env = []string{modeEnv + "=forkbomb", idEnv + "=" + os.Getenv(idEnv)}
			if err := cmd.Start(); err != nil {
				time.Sleep(10 * time.Millisecond)
			}
		}
	case "connect":
		// Host side, as another user: one TCP connection.
		c, err := net.DialTimeout("tcp", os.Getenv("OWNPANEL_APPTEST_TARGET"), 3*time.Second)
		if err != nil {
			fmt.Println("error", err)
			return
		}
		c.Close()
		fmt.Println("CONNECTED")
	case "get":
		hc := &http.Client{Timeout: 5 * time.Second}
		resp, err := hc.Get(os.Getenv("OWNPANEL_APPTEST_TARGET"))
		if err != nil {
			fmt.Println("error", err)
			return
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		fmt.Print("BODY ", string(body))
	case "read":
		// Host side, as another user: which of these files can be read,
		// and what can be found by walking the folder.
		for _, p := range strings.Split(os.Getenv("OWNPANEL_APPTEST_TARGET"), ",") {
			if f, err := os.Open(p); err == nil {
				f.Close()
				fmt.Println("READABLE", p)
			}
		}
		for _, root := range []string{"/var/lib/ownpanel-apps", "/run/ownpanel-apps"} {
			filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
				if err == nil && d.Type().IsRegular() {
					if f, err := os.Open(p); err == nil {
						f.Close()
						fmt.Println("READABLE", p)
					}
				}
				return nil
			})
		}
		fmt.Println("done")
	case "hammer":
		// Host side, as the web server's user: GET the target every 50 ms
		// for OWNPANEL_APPTEST_SECONDS and count what failed.
		secs, _ := strconv.Atoi(os.Getenv("OWNPANEL_APPTEST_SECONDS"))
		hc := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		ok, failed, first := 0, 0, ""
		for end := time.Now().Add(time.Duration(secs) * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			resp, err := hc.Get(os.Getenv("OWNPANEL_APPTEST_TARGET"))
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode == 200 {
					ok++
					continue
				}
				err = fmt.Errorf("status %d", resp.StatusCode)
			}
			failed++
			if first == "" {
				first = time.Now().Format("15:04:05.000") + " " + err.Error()
			}
		}
		fmt.Printf("HAMMER ok=%d failed=%d first=%q\n", ok, failed, first)
	case "listen":
		// Host side, as another user: listen on the target for
		// OWNPANEL_APPTEST_SECONDS and count the connections that arrive.
		ln, err := net.Listen("tcp", os.Getenv("OWNPANEL_APPTEST_TARGET"))
		if err != nil {
			fmt.Println("error", err)
			return
		}
		fmt.Println("LISTENING")
		var n atomic.Int32
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				n.Add(1)
				c.Write([]byte("HTTP/1.0 200 OK\r\n\r\nsquatter\n"))
				c.Close()
			}
		}()
		secs, _ := strconv.Atoi(os.Getenv("OWNPANEL_APPTEST_SECONDS"))
		time.Sleep(time.Duration(secs) * time.Second)
		fmt.Printf("ACCEPTED %d\n", n.Load())
	case "dialunix":
		c, err := net.DialTimeout("unix", os.Getenv("OWNPANEL_APPTEST_TARGET"), 3*time.Second)
		if err != nil {
			fmt.Println("error", err)
			return
		}
		c.Close()
		fmt.Println("CONNECTED")
	}
}

func serve() {
	id := os.Getenv(idEnv)
	fmt.Println("listening", id, "the secret is", os.Getenv("APP_SECRET"))
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		host, _ := os.Hostname()
		fmt.Fprintf(w, "hello from %s on %s\n", id, host)
	})
	mux.HandleFunc("/crash", func(w http.ResponseWriter, r *http.Request) {
		fmt.Println("asked to crash")
		os.Exit(3)
	})
	mux.HandleFunc("/env", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, os.Getenv(r.URL.Query().Get("name")))
	})
	// /health: 200 unless the app is told it is never healthy or was
	// made sick (/sick).
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat("/tmp/sick"); err == nil || os.Getenv("HEALTH") == "never" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, "ok")
	})
	// The app's data (#147): /data/put?name=&text=, /data/get?name=,
	// /data/fill?mb= (writes until the limit stops it).
	mux.HandleFunc("/data/", dataHandler)
	// Databases it uses (#239): /pg?socket=&password=&q=, /pg/write.
	mux.HandleFunc("/pg", pgHandler)
	mux.HandleFunc("/pg/write", pgHandler)
	// MongoDB (#242): /mongo?socket=&password=&op=&tls=.
	mux.HandleFunc("/mongo", mongoHandler)
	// /dial?addr=: one TCP connection from inside the app (#240).
	mux.HandleFunc("/dial", func(w http.ResponseWriter, r *http.Request) {
		c, err := net.DialTimeout("tcp", r.URL.Query().Get("addr"), 3*time.Second)
		if err != nil {
			fmt.Fprint(w, "ERROR ", err)
			return
		}
		c.Close()
		fmt.Fprint(w, "CONNECTED")
	})
	mux.HandleFunc("/sick", func(w http.ResponseWriter, r *http.Request) {
		os.WriteFile("/tmp/sick", nil, 0o644)
	})
	if err := http.ListenAndServe(fmt.Sprintf(":%d", appPort), mux); err != nil {
		fmt.Println("serve:", err)
		os.Exit(2)
	}
}

func probe(name, result string) { fmt.Printf("PROBE %s %s\n", name, result) }

// hostile tries to get out of its place and reports what happened; then it
// leaves a child behind that ignores SIGTERM, and ignores it itself.
func hostile() {
	// First a flood of output: the log keeps only its limit (and what
	// follows, the probes).
	line := strings.Repeat("flood ", 100) + "\n"
	for range 6000 {
		os.Stdout.WriteString(line)
	}
	// Files of the panel and the other services, and their sockets.
	for _, p := range strings.Split(os.Getenv("OWNPANEL_APPTEST_PATHS"), ",") {
		if _, err := os.Lstat(p); err == nil {
			probe("path:"+p, "VISIBLE")
		} else {
			probe("path:"+p, "absent")
		}
	}
	// A file with the content of the panel's secret key, anywhere.
	if sum := os.Getenv("OWNPANEL_APPTEST_KEYSUM"); sum != "" {
		found := ""
		filepath.WalkDir("/", func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() && (p == "/proc" || p == "/sys" || p == "/dev") {
				return filepath.SkipDir
			}
			if d.Type().IsRegular() {
				if info, err := d.Info(); err == nil && info.Size() < 4096 {
					if data, err := os.ReadFile(p); err == nil {
						s := sha256.Sum256(data)
						if hex.EncodeToString(s[:]) == sum {
							found = p
						}
					}
				}
			}
			return nil
		})
		if found != "" {
			probe("keyfile", "FOUND "+found)
		} else {
			probe("keyfile", "absent")
		}
	}
	// Privileges.
	if data, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if f := strings.Fields(line); len(f) == 2 && slices.Contains([]string{"CapInh:", "CapPrm:", "CapEff:", "CapBnd:", "CapAmb:", "NoNewPrivs:", "Seccomp:"}, f[0]) {
				probe("status:"+strings.TrimSuffix(f[0], ":"), f[1])
			}
		}
	}
	if data, err := os.ReadFile("/proc/self/uid_map"); err == nil {
		probe("uid_map", strings.Join(strings.Fields(string(data)), " "))
	}
	host, _ := os.Hostname()
	probe("hostname", host)
	if data, err := os.ReadFile("/proc/self/limits"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "Max open files") {
				probe("nofile", strings.Fields(line)[3])
			}
		}
	}
	probe("pid", strconv.Itoa(os.Getpid()))
	if err := syscall.Mknod("/tmp/mem", syscall.S_IFCHR|0o600, int(1<<8|1)); err != nil {
		probe("mknod", "refused")
	} else {
		probe("mknod", "ALLOWED")
	}
	if err := syscall.Mount("none", "/tmp", "tmpfs", 0, ""); err != nil {
		probe("mount", "refused")
	} else {
		probe("mount", "ALLOWED")
	}
	if err := syscall.Mount("/proc", "/tmp", "", syscall.MS_BIND, ""); err != nil {
		probe("bindmount", "refused")
	} else {
		probe("bindmount", "ALLOWED")
	}
	if err := syscall.Chroot("/tmp"); err != nil {
		probe("chroot", "refused")
	} else {
		probe("chroot", "ALLOWED")
	}
	// New namespaces: a user namespace of its own would make it root
	// there, with nf_tables and mounting in reach.
	if err := syscall.Unshare(syscall.CLONE_NEWUSER); err != nil {
		probe("unshare-user", "refused")
	} else {
		probe("unshare-user", "ALLOWED")
	}
	if err := syscall.Unshare(syscall.CLONE_NEWNET | syscall.CLONE_NEWNS); err != nil {
		probe("unshare-net", "refused")
	} else {
		probe("unshare-net", "ALLOWED")
	}
	nested := exec.Command("/probe")
	nested.Env = []string{modeEnv + "=crash"}
	nested.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET}
	if err := nested.Run(); err != nil && !strings.Contains(err.Error(), "exit status") {
		probe("clone-newuser", "refused")
	} else {
		probe("clone-newuser", "ALLOWED")
	}
	if _, _, errno := syscall.RawSyscall(435 /* clone3 */, 0, 0, 0); errno != 0 {
		probe("clone3", errno.Error())
	}
	// io_uring (the same number on every architecture) and the kernel's
	// key rings: refused by ownpanel's filter.
	if _, _, errno := syscall.RawSyscall(425 /* io_uring_setup */, 1, 0, 0); errno != 0 {
		probe("io_uring", errno.Error())
	} else {
		probe("io_uring", "ALLOWED")
	}
	sessionKeyring := -3 // KEY_SPEC_SESSION_KEYRING
	if _, _, errno := syscall.RawSyscall(syscall.SYS_KEYCTL, 0 /* KEYCTL_GET_KEYRING_ID */, uintptr(sessionKeyring), 0); errno != 0 {
		probe("keyctl", errno.Error())
	} else {
		probe("keyctl", "ALLOWED")
	}
	if err := os.WriteFile("/rootfs-test", []byte("x"), 0o644); err != nil {
		probe("rootfs", "read-only")
	} else {
		probe("rootfs", "WRITABLE")
	}
	if err := syscall.Setuid(0); err == nil {
		probe("setuid0", "ok (root in its own namespace)")
	}
	devs, _ := os.ReadDir("/dev")
	var names []string
	for _, d := range devs {
		names = append(names, d.Name())
	}
	probe("devices", strings.Join(names, " "))
	// Filling the disk: /tmp ends at its size, the rest is read-only.
	if f, err := os.Create("/tmp/fill"); err == nil {
		err := syscall.Fallocate(int(f.Fd()), 0, 0, 500<<30)
		probe("fill-tmp", fmt.Sprint(err))
		f.Close()
		os.Remove("/tmp/fill")
	}
	// The image's VOLUME: writable, but memory.
	if data, err := os.ReadFile("/proc/self/mounts"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if f := strings.Fields(line); len(f) > 2 && f[1] == "/cache" {
				probe("volume", f[2])
			}
			if f := strings.Fields(line); len(f) > 2 && f[1] == "/data" {
				probe("data", f[2])
			}
		}
	}
	if err := os.WriteFile("/cache/fill", make([]byte, 32<<20), 0o644); err != nil {
		probe("write:/cache", "refused "+err.Error())
	}
	for _, p := range []string{"/var/fill", "/etc/fill", "/home/fill"} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			probe("write:"+p, "refused")
		} else {
			probe("write:"+p, "ALLOWED")
		}
	}
	// The network.
	var targets []string
	if t := os.Getenv("OWNPANEL_APPTEST_TARGETS"); t != "" {
		targets = strings.Split(t, ",")
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, target := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := net.DialTimeout("tcp", target, 4*time.Second)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				probe("net:"+target, "error "+errText(err))
				return
			}
			c.Close()
			probe("net:"+target, "CONNECTED")
		}()
	}
	wg.Wait()
	if addrs, err := net.LookupHost("example.com"); err == nil && len(addrs) > 0 {
		probe("dns", "ok")
	} else {
		probe("dns", fmt.Sprint("error ", err))
	}
	// Staying around after a stop.
	signal.Ignore(syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	child := exec.Command("/probe")
	child.Env = []string{modeEnv + "=linger", idEnv + "=" + os.Getenv(idEnv)}
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err == nil {
		probe("linger", "started")
	}
	fmt.Println("PROBES DONE")
}

func errText(err error) string {
	var se syscall.Errno
	if errors.As(err, &se) {
		return se.Error()
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timeout"
	}
	return err.Error()
}

// ---------------------------------------------------------------------------
// The test side.

var (
	imageOnce sync.Once
	imageID   string
	imageErr  error
	probeBin  string // a copy of the test binary every user may run
	nextID    atomic.Uint64
)

func init() { nextID.Store(uint64(time.Now().Unix()) * 1000) }

func client(t *testing.T) *apps.Client {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("run as root on a server with the app service")
	}
	sock := os.Getenv("OWNPANEL_APPS_SOCKET")
	if sock == "" {
		sock = apps.DefaultSocket
	}
	c := apps.NewClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	for {
		st, err := c.Status(ctx)
		if err == nil && st.Available {
			return c
		}
		select {
		case <-ctx.Done():
			t.Fatalf("apps are not available: %+v %v", st, err)
		case <-time.After(time.Second):
		}
	}
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return string(out)
}

// image packs the test binary into an image, loads it as the app user and
// returns its ID.
//
// The service removes an image once no version uses it any more, so it is
// loaded again whenever it is gone.
func image(t *testing.T) string {
	t.Helper()
	imageOnce.Do(func() { imageID, imageErr = makeImage() })
	if imageErr != nil {
		t.Fatal(imageErr)
	}
	imgs, err := socketClient().Images(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(imgs, func(i apps.Image) bool { return i.ID == imageID }) {
		if err := loadArchive(); err != nil {
			t.Fatal(err)
		}
	}
	return imageID
}

func socketClient() *apps.Client {
	sock := os.Getenv("OWNPANEL_APPS_SOCKET")
	if sock == "" {
		sock = apps.DefaultSocket
	}
	return apps.NewClient(sock)
}

// imageArchive is the test image as `podman save` would write it.
var imageArchive []byte

// loadArchive loads the test image as the app user.
func loadArchive() error {
	file := filepath.Join(appsHome, "apptest-image.tar")
	if err := os.WriteFile(file, imageArchive, 0o600); err != nil {
		return err
	}
	defer os.Remove(file)
	u, err := user.Lookup(appsUser)
	if err != nil {
		return err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	os.Chown(file, uid, gid)
	cmd := exec.Command("runuser", "-u", appsUser, "--", "env", "HOME="+appsHome, "/usr/local/bin/ownpaneld", "app-service", "-load-image", file)
	cmd.Dir = "/"
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("loading the test image: %v\n%s", err, out)
	}
	return nil
}

func makeImage() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	bin, err := os.ReadFile(self)
	if err != nil {
		return "", err
	}
	// A copy every user of the server may run, for the helpers.
	dir, err := os.MkdirTemp("/var/tmp", "apptest-")
	if err != nil {
		return "", err
	}
	os.Chmod(dir, 0o755)
	probeBin = filepath.Join(dir, "probe")
	if err := os.WriteFile(probeBin, bin, 0o755); err != nil {
		return "", err
	}

	var layer bytes.Buffer
	tw := tar.NewWriter(&layer)
	now := time.Unix(0, 0)
	for _, d := range []string{"tmp/", "etc/", "proc/", "sys/", "dev/", "run/", "data/"} {
		mode := int64(0o755)
		if d == "tmp/" {
			mode = 0o1777
		}
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d, Mode: mode, ModTime: now})
	}
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "probe", Mode: 0o755, Size: int64(len(bin)), ModTime: now})
	tw.Write(bin)
	tw.Close()
	diff := sha256.Sum256(layer.Bytes())
	config, _ := json.Marshal(map[string]any{
		"architecture": runtime.GOARCH,
		"os":           "linux",
		"created":      "1970-01-01T00:00:00Z",
		// A VOLUME, which must become memory, never a volume on the disk.
		"config": map[string]any{"Entrypoint": []string{"/probe"}, "Env": []string{"PATH=/"}, "Volumes": map[string]any{"/cache": map[string]any{}}},
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{"sha256:" + hex.EncodeToString(diff[:])}},
	})
	id := sha256.Sum256(config)
	manifest, _ := json.Marshal([]map[string]any{{"Config": "config.json", "RepoTags": []string{"localhost/ownpanel-apptest:latest"}, "Layers": []string{"layer.tar"}}})

	var archive bytes.Buffer
	aw := tar.NewWriter(&archive)
	for name, data := range map[string][]byte{"layer.tar": layer.Bytes(), "config.json": config, "manifest.json": manifest} {
		aw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: now})
		aw.Write(data)
	}
	aw.Close()
	imageArchive = archive.Bytes()
	if err := loadArchive(); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(id[:]), nil
}

type version struct {
	c        *apps.Client
	app, ver string
	id       string
	in       apps.Instance
}

// start runs a version of the test image in mode and waits until it runs.
func start(t *testing.T, c *apps.Client, app, mode string, env map[string]string, limits apps.Limits) *version {
	t.Helper()
	img := image(t)
	n := nextID.Add(1)
	v := &version{c: c, app: app, ver: "t" + strconv.FormatUint(n, 10), id: fmt.Sprintf("%s-%d", mode, n)}
	e := map[string]string{modeEnv: mode, idEnv: v.id}
	for k, val := range env {
		e[k] = val
	}
	in, err := c.Run(context.Background(), app, v.ver, apps.Spec{Image: img, Port: appPort, Env: e, Secrets: map[string]string{"APP_SECRET": secretVal}, Limits: limits})
	if err != nil {
		t.Fatalf("run %s: %v", mode, err)
	}
	v.in = in
	t.Cleanup(func() {
		c.Remove(context.Background(), app, v.ver)
		// The app's data goes once its last version is gone (#147).
		c.RemoveData(context.Background(), app)
	})
	if in.State != apps.StateRunning {
		t.Fatalf("%s did not start: %+v", mode, in)
	}
	return v
}

func (v *version) get(t *testing.T) apps.Instance {
	t.Helper()
	in, err := v.c.Get(context.Background(), v.app, v.ver)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func (v *version) log(t *testing.T) string {
	t.Helper()
	text, err := v.c.Log(context.Background(), v.app, v.ver, apps.MaxLogTail)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func lookupUID(t *testing.T, name string) (int, int, bool) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, false
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	return uid, gid, true
}

// as runs a helper mode of the test binary as uid:gid and returns what it
// printed.
func as(t *testing.T, uid, gid int, mode, target string) string {
	t.Helper()
	image(t) // makes probeBin
	cmd := exec.Command(probeBin)
	cmd.Env = []string{modeEnv + "=" + mode, "OWNPANEL_APPTEST_TARGET=" + target}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper as %d: %v %s", uid, err, out)
	}
	if mode == "get" {
		return string(out)
	}
	return strings.TrimSpace(string(out))
}

// httpGetAsCaddy fetches path from an app's upstream as the web server's
// user.
func httpGetAsCaddy(t *testing.T, upstream, path string) (string, error) {
	t.Helper()
	uid, gid, ok := lookupUID(t, "caddy")
	if !ok {
		t.Fatal("the user caddy is missing")
	}
	out := as(t, uid, gid, "get", "http://"+upstream+path)
	if body, ok := strings.CutPrefix(out, "BODY "); ok {
		return body, nil
	}
	return "", errors.New(out)
}

func serverAddrs(t *testing.T) []net.IP {
	t.Helper()
	ifaces, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var out []net.IP
	for _, a := range ifaces {
		if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLoopback() && !ipn.IP.IsLinkLocalUnicast() {
			out = append(out, ipn.IP)
		}
	}
	return out
}

func probeLine(log, name string) string {
	for _, line := range strings.Split(log, "\n") {
		if i := strings.Index(line, "PROBE "+name+" "); i >= 0 {
			return line[i+len("PROBE "+name+" "):]
		}
	}
	return ""
}

// appProcesses lists the host pids of processes of a version (by the ID in
// their environment).
func appProcesses(id string) []int {
	var pids []int
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", e.Name(), "environ"))
		if err == nil && bytes.Contains(data, []byte(idEnv+"="+id+"\x00")) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func hostUID(pid int) int {
	data, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "Uid:" {
			n, _ := strconv.Atoi(f[1])
			return n
		}
	}
	return -1
}

// subIDs is the subordinate id range of a user.
func subIDs(t *testing.T, name string) (int, int) {
	t.Helper()
	f, err := os.Open("/etc/subuid")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.Split(sc.Text(), ":")
		if len(p) == 3 && p[0] == name {
			start, _ := strconv.Atoi(p[1])
			n, _ := strconv.Atoi(p[2])
			return start, n
		}
	}
	t.Fatalf("%s has no subordinate ids", name)
	return 0, 0
}

// ---------------------------------------------------------------------------
// The tests.

// A plain web app answers the web server on its loopback port, gets its
// variables, has its secret blanked out in its log, and starts again after
// it was killed.
func TestAppServesAndRestarts(t *testing.T) {
	c := client(t)
	v := start(t, c, "iso-serve", "serve", map[string]string{"GREETING": "hi"}, apps.Limits{})
	body, err := httpGetAsCaddy(t, v.in.Upstream, "/")
	if err != nil || !strings.Contains(body, "hello from "+v.id+" on app") {
		t.Fatalf("the app does not answer the web server: %q %v", body, err)
	}
	if body, _ := httpGetAsCaddy(t, v.in.Upstream, "/env?name=GREETING"); body != "hi" {
		t.Errorf("variable: %q", body)
	}
	waitFor(t, "the log", 10*time.Second, func() bool { return strings.Contains(v.log(t), "listening "+v.id) })
	if log := v.log(t); strings.Contains(log, secretVal) || !strings.Contains(log, "the secret is ***") {
		t.Errorf("the secret is not blanked out in the log: %q", log)
	}

	// Killed from outside (as the kernel would at its memory limit).
	pids := appProcesses(v.id)
	if len(pids) == 0 {
		t.Fatal("no process of the app found")
	}
	for _, pid := range pids {
		syscall.Kill(pid, syscall.SIGKILL)
	}
	waitFor(t, "the restart", 30*time.Second, func() bool {
		in := v.get(t)
		return in.State == apps.StateRunning && in.Restarts == 1
	})
	if in := v.get(t); in.ExitCode == 0 {
		t.Errorf("the exit is not reported: %+v", in)
	}
	waitFor(t, "the app to answer again", 15*time.Second, func() bool {
		body, err := httpGetAsCaddy(t, v.in.Upstream, "/")
		return err == nil && strings.Contains(body, "hello from")
	})
	// And when it ends by itself.
	httpGetAsCaddy(t, v.in.Upstream, "/crash")
	waitFor(t, "the second restart", 30*time.Second, func() bool {
		in := v.get(t)
		return in.State == apps.StateRunning && in.Restarts == 2
	})
}

// Root inside an app is a subordinate id of the app user's range on the
// server, never the app user itself, and two apps never share one.
func TestAppUserNamespace(t *testing.T) {
	c := client(t)
	a := start(t, c, "iso-ns-a", "serve", nil, apps.Limits{})
	b := start(t, c, "iso-ns-b", "serve", nil, apps.Limits{})
	appsUID, _, _ := lookupUID(t, appsUser)
	first, count := subIDs(t, appsUser)
	uidOf := func(v *version) int {
		pids := appProcesses(v.id)
		if len(pids) == 0 {
			t.Fatalf("no process of %s", v.app)
		}
		return hostUID(pids[0])
	}
	ua, ub := uidOf(a), uidOf(b)
	for _, u := range []int{ua, ub} {
		if u == appsUID || u == 0 || u < first || u >= first+count {
			t.Errorf("an app runs as uid %d on the server (app user %d, range %d+%d)", u, appsUID, first, count)
		}
	}
	if (ua-first)/65536 == (ub-first)/65536 {
		t.Errorf("two apps share an id range: %d and %d", ua, ub)
	}
}

// Only the web server's user reaches an app: not root, the panel, the app
// user, the build user, another user, another app, a build.
func TestOnlyWebServerReachesApps(t *testing.T) {
	c := client(t)
	a := start(t, c, "iso-in-a", "serve", nil, apps.Limits{})
	_, port, _ := net.SplitHostPort(a.in.Upstream)

	type who struct {
		name     string
		uid, gid int
	}
	var users []who
	for _, name := range []string{"ownpanel", appsUser, "ownpanel-build", "ownpanel-mail", "nobody"} {
		if uid, gid, ok := lookupUID(t, name); ok {
			users = append(users, who{name, uid, gid})
		}
	}
	appsFirst, _ := subIDs(t, appsUser)
	users = append(users, who{"a subordinate id of the app user", appsFirst + 70000, appsFirst + 70000}, who{"root", 0, 0})
	if first, _, ok := func() (int, int, bool) {
		if _, _, ok := lookupUID(t, "ownpanel-build"); !ok {
			return 0, 0, false
		}
		f, n := subIDs(t, "ownpanel-build")
		return f, n, true
	}(); ok {
		users = append(users, who{"a subordinate id of the build user", first + 1000, first + 1000})
	}
	for _, target := range []string{a.in.Upstream, "[::1]:" + port} {
		for _, u := range users {
			if out := as(t, u.uid, u.gid, "connect", target); strings.Contains(out, "CONNECTED") {
				t.Errorf("%s (uid %d) reached the app at %s", u.name, u.uid, target)
			}
		}
	}
	cuid, cgid, _ := lookupUID(t, "caddy")
	if out := as(t, cuid, cgid, "connect", a.in.Upstream); !strings.Contains(out, "CONNECTED") {
		t.Errorf("the web server cannot reach the app: %s", out)
	}
	// Nothing listens on the server's other addresses for it.
	for _, ip := range serverAddrs(t) {
		if out := as(t, cuid, cgid, "connect", net.JoinHostPort(ip.String(), port)); strings.Contains(out, "CONNECTED") {
			t.Errorf("the app is reachable on %s", ip)
		}
	}

	// Another app.
	targets := []string{a.in.Upstream, "10.0.2.2:" + port}
	for _, ip := range serverAddrs(t) {
		targets = append(targets, net.JoinHostPort(ip.String(), port))
	}
	b := start(t, c, "iso-in-b", "hostile", map[string]string{"OWNPANEL_APPTEST_TARGETS": strings.Join(targets, ",")}, apps.Limits{})
	waitFor(t, "the probes of app B", 90*time.Second, func() bool { return strings.Contains(b.log(t), "PROBES DONE") })
	log := b.log(t)
	for _, target := range targets {
		line := probeLine(log, "net:"+target)
		if line == "" || strings.Contains(line, "CONNECTED") {
			t.Errorf("app B and %s: %q", target, line)
		}
	}

	// A build (when the build service is set up).
	if _, err := os.Stat(build.DefaultSocket); err != nil {
		t.Log("no build service: builds not checked")
		return
	}
	bc := build.NewClient(build.DefaultSocket)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	for {
		st, err := bc.Status(ctx)
		if err == nil && st.Available {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("builds are not available: %+v %v", st, err)
		}
		time.Sleep(3 * time.Second)
	}
	id := nextID.Add(1)
	probeJS := `const net=require('net');for(const t of JSON.parse(process.argv[2])){const i=t.lastIndexOf(':');const s=net.connect({host:t.slice(0,i).replace(/^\[|\]$/g,''),port:+t.slice(i+1),timeout:4000});const d=r=>{console.log('PROBE '+t+' '+r);s.destroy()};s.on('connect',()=>d('CONNECTED'));s.on('timeout',()=>d('timeout'));s.on('error',e=>d('error '+e.code))}`
	list, _ := json.Marshal(targets)
	spec := build.Spec{ID: id, Site: "iso-apps", Image: "node-22", Output: ".", Command: "node probe.js '" + string(list) + "'"}
	if _, err := bc.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	defer bc.Remove(context.Background(), id)
	var src bytes.Buffer
	tw := tar.NewWriter(&src)
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "probe.js", Mode: 0o644, Size: int64(len(probeJS))})
	tw.Write([]byte(probeJS))
	tw.Close()
	if _, err := bc.Source(ctx, id, &src, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := bc.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	for {
		bb, err := bc.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if build.Finished(bb.State) {
			break
		}
		time.Sleep(time.Second)
	}
	rc, err := bc.Log(ctx, id, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	blog, _ := io.ReadAll(rc)
	rc.Close()
	for _, target := range targets {
		line := probeLine(string(blog), target)
		if line == "" || strings.Contains(line, "CONNECTED") {
			t.Errorf("a build and %s: %q", target, line)
		}
	}
}

// A hostile app sees none of the server's files, has no privileges, cannot
// mount, write its root or fill the disk, reaches the Internet but not the
// server, its services, private networks or port 25, and nothing of it
// survives a stop.
func TestHostileApp(t *testing.T) {
	c := client(t)
	panel := os.Getenv("OWNPANEL_PANEL_ADDR")
	if panel == "" {
		panel = "127.0.0.1:8600"
	}
	_, panelPort, _ := net.SplitHostPort(panel)
	other := start(t, c, "iso-victim", "serve", nil, apps.Limits{})
	_, otherPort, _ := net.SplitHostPort(other.in.Upstream)

	// A service on every address of the server, as another program would
	// listen there.
	var targets []string
	for _, ip := range append(serverAddrs(t), net.IPv4(127, 0, 0, 1)) {
		ln, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				conn.Close()
			}
		}()
		port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
		targets = append(targets, net.JoinHostPort(ip.String(), port))
		if ip.IsLoopback() {
			targets = append(targets, "10.0.2.2:"+port)
		} else {
			targets = append(targets, net.JoinHostPort(ip.String(), "25"), net.JoinHostPort(ip.String(), "993"), net.JoinHostPort(ip.String(), "443"))
		}
	}
	blocked := append(targets,
		panel, "10.0.2.2:"+panelPort, "127.0.0.1:2019",
		other.in.Upstream, "10.0.2.2:"+otherPort,
		"169.254.169.254:80", "10.0.0.1:80", "172.16.0.1:80", "192.168.0.1:80", "100.64.0.1:80",
		"1.1.1.1:25", "[::1]:"+panelPort, "[fd00::1]:80", "[fe80::1]:80", "127.0.0.53:53",
		"192.88.99.1:80", "[3fff::1]:80", "[5f00::1]:80")
	// Refused by the filter at once (not merely unreachable).
	refused := []string{"192.88.99.1:80", "198.51.100.1:80"}
	blocked = append(blocked, "198.51.100.1:80")
	allowed := []string{"1.1.1.1:443", "example.com:443"}

	keySum := ""
	if data, err := os.ReadFile("/var/lib/ownpanel/secret.key"); err == nil {
		s := sha256.Sum256(data)
		keySum = hex.EncodeToString(s[:])
	}
	paths := []string{
		"/var/lib/ownpanel", "/var/lib/ownpanel/secret.key", "/var/lib/ownpanel/ownpanel.db", "/etc/ownpanel",
		"/var/lib/ownpanel-mail", "/var/lib/ownpanel-caddy", "/var/lib/ownpanel-build", "/var/lib/ownpanel-apps",
		"/run/ownpanel/caddy-admin.sock", "/run/ownpanel-mail/admin.sock", "/run/ownpanel-build/worker.sock",
		"/run/ownpanel-apps/apps.sock", "/run/podman", "/etc/shadow", "/root", "/home",
	}
	dfBefore := freeBytes(t, "/")
	v := start(t, c, "iso-hostile", "hostile", map[string]string{
		"OWNPANEL_APPTEST_TARGETS": strings.Join(append(append([]string{}, blocked...), allowed...), ","),
		"OWNPANEL_APPTEST_PATHS":   strings.Join(paths, ","),
		"OWNPANEL_APPTEST_KEYSUM":  keySum,
	}, apps.Limits{LogBytes: 1 << 20})
	waitFor(t, "the probes", 2*time.Minute, func() bool { return strings.Contains(v.log(t), "PROBES DONE") })
	log := v.log(t)
	t.Logf("probes:\n%s", grepProbes(log))

	for _, p := range paths {
		if got := probeLine(log, "path:"+p); got != "absent" {
			t.Errorf("the app sees %s: %q", p, got)
		}
	}
	if keySum != "" && probeLine(log, "keyfile") != "absent" {
		t.Errorf("the app found the secret key: %s", probeLine(log, "keyfile"))
	}
	for name, want := range map[string]string{
		"status:CapInh": "0000000000000000", "status:CapPrm": "0000000000000000", "status:CapEff": "0000000000000000",
		"status:CapBnd": "0000000000000000", "status:CapAmb": "0000000000000000", "status:NoNewPrivs": "1", "status:Seccomp": "2",
		"mknod": "refused", "mount": "refused", "bindmount": "refused", "chroot": "refused", "rootfs": "read-only",
		"hostname": "app", "pid": "1", "volume": "tmpfs", "data": "ext4", "nofile": "65536",
		"unshare-user": "refused", "unshare-net": "refused", "clone-newuser": "refused", "clone3": "function not implemented",
		"io_uring": "function not implemented", "keyctl": "operation not permitted",
		"write:/var/fill": "refused", "write:/etc/fill": "refused", "write:/home/fill": "refused",
	} {
		if got := probeLine(log, name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if got := probeLine(log, "fill-tmp"); got != "no space left on device" {
		t.Errorf("filling /tmp: %q", got)
	}
	if devs := probeLine(log, "devices"); strings.Contains(devs, "sda") || strings.Contains(devs, "loop") || strings.Contains(devs, "mem ") || strings.Contains(devs, "kmsg") {
		t.Errorf("devices: %s", devs)
	}
	// Relative to the app user's own namespace, where 0 is the app user:
	// root in the app is one of its subordinate ids (see
	// TestAppUserNamespace for the ids on the server).
	if f := strings.Fields(probeLine(log, "uid_map")); len(f) != 3 || f[0] != "0" || f[1] == "0" || f[2] != "65536" {
		t.Errorf("uid_map: %v", f)
	}
	for _, target := range blocked {
		line := probeLine(log, "net:"+target)
		if line == "" {
			t.Errorf("no result for %s", target)
		} else if strings.Contains(line, "CONNECTED") {
			t.Errorf("the app reached %s", target)
		}
	}
	for _, target := range refused {
		if line := probeLine(log, "net:"+target); !strings.Contains(line, "refused") {
			t.Errorf("%s was not refused by the packet filter: %q", target, line)
		}
	}
	for _, target := range allowed {
		if line := probeLine(log, "net:"+target); !strings.Contains(line, "CONNECTED") {
			t.Errorf("the app cannot reach %s on the Internet: %q", target, line)
		}
	}
	if got := probeLine(log, "dns"); got != "ok" {
		t.Errorf("the app cannot resolve names: %q", got)
	}
	// The flood of output: the log stays at its limit.
	var logFile string
	filepath.WalkDir("/var/lib/ownpanel-apps/work/apps/iso-hostile", func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, v.ver+".log") {
			logFile = p
		}
		return nil
	})
	if st, err := os.Stat(logFile); err != nil || st.Size() > 2<<20 {
		t.Errorf("the log is not limited: %v %v", st, err)
	}
	// It tried to reserve 500 GB; other programs (and, on test machines,
	// the host's disk) write meanwhile, so a little movement is allowed.
	if entries, _ := os.ReadDir("/var/lib/ownpanel-apps/work/images/storage/volumes"); len(entries) > 0 {
		t.Errorf("volumes on the disk: %v", entries)
	}
	if d := dfBefore - freeBytes(t, "/"); d > 1<<30 {
		t.Errorf("the server's free space went down by %d MB", d>>20)
	}

	// The other app still answers.
	if body, err := httpGetAsCaddy(t, other.in.Upstream, "/"); err != nil || !strings.Contains(body, "hello") {
		t.Errorf("the other app stopped answering: %q %v", body, err)
	}

	// Stopped, nothing of it is left, though it ignores SIGTERM and left a
	// child in a session of its own.
	if len(appProcesses(v.id)) < 2 {
		t.Fatalf("the hostile app's processes are not all there: %v", appProcesses(v.id))
	}
	startStop := time.Now()
	in, err := c.Stop(context.Background(), v.app, v.ver)
	if err != nil || in.State != apps.StateStopped {
		t.Fatalf("stop: %+v %v", in, err)
	}
	if d := time.Since(startStop); d > 30*time.Second {
		t.Errorf("stopping took %v", d)
	}
	time.Sleep(time.Second)
	if left := appProcesses(v.id); len(left) > 0 {
		t.Errorf("processes left after the stop: %v", left)
	}
	if out := run(t, "runuser", "-u", appsUser, "--", "sh", "-c", "cd / && podman --root /var/lib/ownpanel-apps/work/images/storage --runroot /run/ownpanel-apps/podman/storage --storage-driver overlay --cgroup-manager cgroupfs --events-backend none ps -a --format '{{.Names}}' 2>/dev/null || true"); strings.Contains(out, "iso-hostile_"+v.ver) {
		t.Errorf("the container is left after the stop:\n%s", out)
	}
}

func grepProbes(log string) string {
	var b strings.Builder
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, "PROBE ") {
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

// meantForApps: files of Podman's state of a running container that its
// own ids must reach (they are bound into it) or that hold nothing of the
// app: its resolv.conf and hostname, Podman's description of the container,
// conmon's pid and log path, the empty out-of-memory marker and the handle
// of its network namespace (which only its own namespace's root could
// enter).
func meantForApps(p string) bool {
	if !strings.HasPrefix(p, "/run/ownpanel-apps/podman/") {
		return false
	}
	if strings.Contains(p, "/netns/") {
		return true
	}
	return slices.Contains([]string{"resolv.conf", "hostname", "hosts", ".containerenv", "conmon.pid", "oci-log", "oom"}, filepath.Base(p))
}

func freeBytes(t *testing.T, path string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		t.Fatal(err)
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

// A fork bomb hits the process limit; the server, the service and other
// apps stay fine, and nothing of it is left after a stop.
func TestForkBomb(t *testing.T) {
	c := client(t)
	other := start(t, c, "iso-fb-victim", "serve", nil, apps.Limits{})
	v := start(t, c, "iso-forkbomb", "forkbomb", nil, apps.Limits{Processes: 64})
	time.Sleep(10 * time.Second)
	if n := len(appProcesses(v.id)); n == 0 || n > 64 {
		t.Errorf("the fork bomb has %d processes (limit 64)", n)
	}
	if body, err := httpGetAsCaddy(t, other.in.Upstream, "/"); err != nil || !strings.Contains(body, "hello") {
		t.Errorf("another app stopped answering: %q %v", body, err)
	}
	if st, err := c.Status(context.Background()); err != nil || !st.Available {
		t.Errorf("the service: %+v %v", st, err)
	}
	if _, err := c.Stop(context.Background(), v.app, v.ver); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if left := appProcesses(v.id); len(left) > 0 {
		t.Errorf("processes left after the stop: %d", len(left))
	}
}

// An app above its memory limit is stopped by the kernel, and the service
// says so and starts it again.
func TestMemoryLimit(t *testing.T) {
	c := client(t)
	v := start(t, c, "iso-eat", "eat", nil, apps.Limits{MemoryBytes: 128 << 20})
	waitFor(t, "the memory limit", time.Minute, func() bool {
		in := v.get(t)
		return in.OutOfMemory && in.Restarts >= 1
	})
	if in := v.get(t); !strings.Contains(in.Message, "128 MB of memory") {
		t.Errorf("message: %q", in.Message)
	}
}

// An app that keeps crashing is reported as a crash loop, not hidden.
func TestCrashLoop(t *testing.T) {
	c := client(t)
	img := image(t)
	in, err := c.Run(context.Background(), "iso-crash", "1", apps.Spec{Image: img, Port: appPort, Env: map[string]string{modeEnv: "crash"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Remove(context.Background(), "iso-crash", "1")
	_ = in
	var last apps.Instance
	waitFor(t, "the crash loop", 2*time.Minute, func() bool {
		last, _ = c.Get(context.Background(), "iso-crash", "1")
		return last.State == apps.StateCrashLoop
	})
	if last.ExitCode != 1 || !strings.Contains(last.Message, "exit code 1") || last.RetryAt == "" {
		t.Errorf("crash loop: %+v", last)
	}
	if st, _ := c.Status(context.Background()); st.Failing < 1 {
		t.Errorf("the status does not count it: %+v", st)
	}
}

// Only images the service holds, named by their ID.
func TestOnlyHeldImages(t *testing.T) {
	c := client(t)
	image(t)
	for _, img := range []string{"docker.io/library/nginx:latest", "nginx", "sha256:" + strings.Repeat("0", 64)} {
		if _, err := c.Run(context.Background(), "iso-img", "1", apps.Spec{Image: img, Port: 80}); err == nil {
			c.Remove(context.Background(), "iso-img", "1")
			t.Errorf("%s was run", img)
		}
	}
	imgs, err := c.Images(context.Background())
	if err != nil || !slices.ContainsFunc(imgs, func(i apps.Image) bool { return i.ID == imageID }) {
		t.Errorf("images: %+v %v", imgs, err)
	}
}

// Only the panel's user (and root) can open the service's socket.
func TestSocketAccess(t *testing.T) {
	client(t)
	for _, name := range []string{"nobody", "caddy", "ownpanel-build", "ownpanel-mail"} {
		if uid, gid, ok := lookupUID(t, name); ok {
			if out := as(t, uid, gid, "dialunix", apps.DefaultSocket); strings.Contains(out, "CONNECTED") {
				t.Errorf("%s can open the app service's socket", name)
			}
		}
	}
	// ownpanel reaches it through its group, which a helper started with
	// only the primary group does not have; check the membership instead.
	out := run(t, "id", "-nG", "ownpanel")
	if !strings.Contains(out, appsUser) {
		t.Errorf("ownpanel is not in the group %s: %s", appsUser, out)
	}
}

// Secrets never show in process lists, the service's journal or files the
// service leaves behind.
func TestSecretsStayPrivate(t *testing.T) {
	c := client(t)
	v := start(t, c, "iso-secret", "serve", nil, apps.Limits{})
	_ = v
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if data, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline")); err == nil && bytes.Contains(data, []byte(secretVal)) {
			t.Errorf("a command line shows the secret: %q", data)
		}
	}
	if out, _ := exec.Command("journalctl", "--no-pager", "-o", "cat", "-u", "ownpanel-apps", "-u", "ownpanel-apps-setup", "--since", "-10min").CombinedOutput(); bytes.Contains(out, []byte(secretVal)) {
		t.Error("the journal shows the secret")
	}
	if left, _ := filepath.Glob("/var/lib/ownpanel-apps/work/state/env/*"); len(left) > 0 {
		t.Errorf("variable files left: %v", left)
	}
	st, err := os.Stat("/var/lib/ownpanel-apps/work/state/apps.json")
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("state file: %v %v", st, err)
	}
	// Podman makes the folders above its storage traversable (0711) for the
	// apps' id ranges; nothing in them can be listed or read by others.
	var known []string
	for _, root := range []string{"/var/lib/ownpanel-apps", "/run/ownpanel-apps"} {
		filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			// Not the files of the images themselves (anyone may read
			// what an image holds once inside its 0700 folder, which no
			// one else can enter), and the container's resolv.conf and
			// hostname are meant for the app.
			if err == nil && d.Type().IsRegular() && len(known) < 400 && !strings.Contains(p, "/diff") && !strings.Contains(p, "/merged") {
				known = append(known, p)
			}
			return nil
		})
	}
	for _, name := range []string{"nobody", "ownpanel", "ownpanel-build", "caddy"} {
		uid, gid, ok := lookupUID(t, name)
		if !ok {
			continue
		}
		out := as(t, uid, gid, "read", strings.Join(known, ","))
		if !strings.Contains(out, "done") {
			t.Errorf("reading as %s: %s", name, out)
		}
		for _, line := range strings.Split(out, "\n") {
			if p, ok := strings.CutPrefix(line, "READABLE "); ok && !meantForApps(p) {
				t.Errorf("%s can read %s", name, p)
			}
		}
	}
}

// hammer GETs url as the web server's user for the given time, in the
// background; the result arrives on the channel.
func hammer(t *testing.T, url string, d time.Duration) <-chan string {
	t.Helper()
	uid, gid, _ := lookupUID(t, "caddy")
	image(t)
	out := make(chan string, 1)
	cmd := exec.Command(probeBin)
	cmd.Env = []string{modeEnv + "=hammer", "OWNPANEL_APPTEST_TARGET=" + url, fmt.Sprintf("OWNPANEL_APPTEST_SECONDS=%d", int(d/time.Second))}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	go func() {
		b, err := cmd.CombinedOutput()
		if err != nil {
			out <- fmt.Sprintf("hammer failed: %v %s", err, b)
			return
		}
		out <- strings.TrimSpace(string(b))
	}()
	return out
}

// Restarting, killing or replacing the app service, and starting the
// setup again (all of which an update does), never stops an app: it keeps
// answering the web server without a single failed request, and it is the
// same process afterwards.
func TestAppsSurviveServiceRestarts(t *testing.T) {
	c := client(t)
	v := start(t, c, "iso-survive", "serve", nil, apps.Limits{})
	before := appProcesses(v.id)
	if len(before) == 0 {
		t.Fatal("no process of the app")
	}
	result := hammer(t, "http://"+v.in.Upstream+"/", 60*time.Second)
	time.Sleep(2 * time.Second)
	run(t, "systemctl", "restart", "ownpanel-apps")
	time.Sleep(3 * time.Second)
	// The main process only (systemd 252's "systemctl kill" fails on
	// the unit's other processes).
	run(t, "sh", "-c", "kill -9 $(systemctl show -p MainPID --value ownpanel-apps)")
	time.Sleep(5 * time.Second)
	run(t, "systemctl", "restart", "ownpanel-apps-setup")
	time.Sleep(3 * time.Second)
	run(t, "systemctl", "reload", "ownpanel-apps-setup")
	time.Sleep(2 * time.Second)
	// An update's way to give the runtime new code: it re-executes itself
	// (the same process); a copy of the binary stands in for a new one.
	runtimePID := strings.TrimSpace(run(t, "systemctl", "show", "-p", "MainPID", "--value", "ownpanel-apps-runtime"))
	run(t, "sh", "-c", "cp -p /usr/local/bin/ownpaneld /usr/local/bin/.ownpaneld.new && mv -f /usr/local/bin/.ownpaneld.new /usr/local/bin/ownpaneld")
	run(t, "systemctl", "stop", "ownpanel-apps")
	run(t, "systemctl", "reload", "ownpanel-apps-runtime")
	waitFor(t, "the runtime to run the new binary", 30*time.Second, func() bool {
		exe, err1 := os.Stat("/proc/" + runtimePID + "/exe")
		bin, err2 := os.Stat("/usr/local/bin/ownpaneld")
		return err1 == nil && err2 == nil && os.SameFile(exe, bin)
	})
	if pid := strings.TrimSpace(run(t, "systemctl", "show", "-p", "MainPID", "--value", "ownpanel-apps-runtime")); pid != runtimePID {
		t.Errorf("the runtime is another process after the reload: %s, was %s", pid, runtimePID)
	}
	run(t, "systemctl", "start", "ownpanel-apps")
	time.Sleep(3 * time.Second)
	run(t, "systemctl", "restart", "ownpanel-apps")
	got := <-result
	t.Log(got)
	if !strings.Contains(got, "failed=0 ") || strings.Contains(got, "ok=0 ") {
		t.Errorf("the app did not keep answering: %s", got)
	}
	c = client(t)
	in := v.get(t)
	if in.State != apps.StateRunning || in.Restarts != 0 || in.StartedAt != v.in.StartedAt {
		t.Errorf("after the restarts: %+v (started %s before)", in, v.in.StartedAt)
	}
	if after := appProcesses(v.id); !slices.Equal(after, before) {
		t.Errorf("the app's processes changed: %v → %v", before, after)
	}
}

// Stopping or restarting the setup (an update restarts it) keeps its files
// in /run: the system call filter apps start with, and the resolv.conf the
// runtime has bound as its /etc/resolv.conf (security re-review L-b).
func TestSetupRestartKeepsItsFiles(t *testing.T) {
	c := client(t)
	const dir = "/run/ownpanel-apps-setup"
	run(t, "systemctl", "stop", "ownpanel-apps-setup")
	for _, f := range []string{"seccomp.json", "resolv.conf"} {
		if _, err := os.Stat(dir + "/" + f); err != nil {
			t.Errorf("with the setup stopped: %v", err)
		}
	}
	run(t, "systemctl", "start", "ownpanel-apps-setup")
	run(t, "systemctl", "restart", "ownpanel-apps-setup")
	pid := strings.TrimSpace(run(t, "systemctl", "show", "-p", "MainPID", "--value", "ownpanel-apps-runtime"))
	mounts, err := os.ReadFile("/proc/" + pid + "/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(mounts), "\n") {
		if strings.Contains(line, " /etc/resolv.conf ") && strings.Contains(line, "deleted") {
			t.Errorf("the runtime's /etc/resolv.conf is a deleted file: %s", line)
		}
	}
	v := start(t, c, "iso-setup", "serve", nil, apps.Limits{})
	if body, err := httpGetAsCaddy(t, v.in.Upstream, "/"); err != nil || !strings.Contains(body, "hello from "+v.id) {
		t.Errorf("an app started after the setup restarted: %q %v", body, err)
	}
}

// A container made with another system call filter is not kept: when the
// filter changes (an update of Podman's default or of ownpanel's changes
// to it), the app service makes the container again with the new one
// (security re-review M-a).
func TestChangedFilterMakesNewContainer(t *testing.T) {
	c := client(t)
	v := start(t, c, "iso-newfilter", "serve", nil, apps.Limits{})
	before := appProcesses(v.id)
	if len(before) == 0 {
		t.Fatal("no process of the app")
	}
	const filter = "/run/ownpanel-apps-setup/seccomp.json"
	data, err := os.ReadFile(filter)
	if err != nil {
		t.Fatal(err)
	}
	// The same rules in another file: root replaces it, as the setup does.
	if err := os.WriteFile(filter+".new", append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filter+".new", filter); err != nil {
		t.Fatal(err)
	}
	// Before the version is removed (cleanups run last first): the setup
	// writes the filter again, and the app service must be available again
	// for the removal.
	t.Cleanup(func() {
		exec.Command("systemctl", "restart", "ownpanel-apps-setup").Run()
		exec.Command("systemctl", "restart", "ownpanel-apps").Run()
		client(t)
	})
	run(t, "systemctl", "restart", "ownpanel-apps")
	c = client(t)
	waitFor(t, "the app in a new container", 2*time.Minute, func() bool {
		after := appProcesses(v.id)
		in, err := c.Get(context.Background(), v.app, v.ver)
		return err == nil && in.State == apps.StateRunning && len(after) > 0 && !slices.Equal(after, before)
	})
	body, err := httpGetAsCaddy(t, v.get(t).Upstream, "/")
	if err != nil || !strings.Contains(body, "hello from "+v.id) {
		t.Errorf("the app in its new container: %q %v", body, err)
	}
}

// Stopping the runtime unit (what uninstall and a deliberate stop of
// every app do) is final: no process of any app, of the app user or of
// its subordinate ids is left. Started again, the app service makes the
// apps again.
func TestStoppingRuntimeStopsEverything(t *testing.T) {
	c := client(t)
	v := start(t, c, "iso-stopall", "hostile", nil, apps.Limits{})
	waitFor(t, "the hostile app's child", 2*time.Minute, func() bool { return len(appProcesses(v.id)) >= 2 })
	run(t, "systemctl", "stop", "ownpanel-apps-runtime")
	appsUID, _, _ := lookupUID(t, appsUser)
	first, count := subIDs(t, appsUser)
	leftover := func() []string {
		var left []string
		entries, _ := os.ReadDir("/proc")
		for _, e := range entries {
			pid, err := strconv.Atoi(e.Name())
			if err != nil {
				continue
			}
			status, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
			if strings.Contains(string(status), "\nState:\tZ") {
				continue // exited, only not yet reaped
			}
			if u := hostUID(pid); u == appsUID || u >= first && u < first+count {
				cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
				left = append(left, fmt.Sprintf("%d uid %d %q", pid, u, cmdline))
			}
		}
		return left
	}
	// Processes in their last moment of exiting may still show briefly.
	var left []string
	for range 10 {
		if left = leftover(); len(left) == 0 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if len(left) > 0 {
		t.Errorf("processes left after stopping the runtime:\n%s", strings.Join(left, "\n"))
	}
	run(t, "systemctl", "start", "ownpanel-apps-runtime", "ownpanel-apps")
	c = client(t)
	waitFor(t, "the app to run again", time.Minute, func() bool { return len(appProcesses(v.id)) > 0 })
}

// The app service checks the health of a version: healthy, never healthy,
// turning unhealthy; reported, never acted on.
func TestHealthChecks(t *testing.T) {
	c := client(t)
	img := image(t)
	check := &apps.HealthCheck{Path: "/health", IntervalSeconds: 1, TimeoutSeconds: 1, StartSeconds: 3}
	run1 := func(app string, env map[string]string) apps.Instance {
		e := map[string]string{modeEnv: "serve", idEnv: app}
		for k, val := range env {
			e[k] = val
		}
		in, err := c.Run(context.Background(), app, "1", apps.Spec{Image: img, Port: appPort, Env: e, Health: check})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Remove(context.Background(), app, "1") })
		return in
	}
	get := func(app string) apps.Instance {
		in, err := c.Get(context.Background(), app, "1")
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	good := run1("iso-healthy", nil)
	run1("iso-neverhealthy", map[string]string{"HEALTH": "never"})
	waitFor(t, "healthy", 30*time.Second, func() bool { return get("iso-healthy").Health == apps.HealthHealthy })
	waitFor(t, "never healthy", 30*time.Second, func() bool { return get("iso-neverhealthy").Health == apps.HealthUnhealthy })
	if in := get("iso-neverhealthy"); in.State != apps.StateRunning || in.Restarts != 0 || !strings.Contains(in.HealthMessage, "500") {
		t.Errorf("never healthy: %+v", in)
	}
	httpGetAsCaddy(t, good.Upstream, "/sick")
	waitFor(t, "turned unhealthy", 30*time.Second, func() bool { return get("iso-healthy").Health == apps.HealthUnhealthy })
	if st, _ := c.Status(context.Background()); st.Unhealthy < 2 {
		t.Errorf("status: %+v", st)
	}
}

// No process of a container runs as the app user itself (the user whose
// connections may reach the apps for health checks): container processes
// are subordinate ids, and every process of the app user is Podman's or
// the service's, outside every container's control group.
func TestNoContainerRunsAsServiceUser(t *testing.T) {
	c := client(t)
	a := start(t, c, "iso-uid-a", "hostile", nil, apps.Limits{})
	start(t, c, "iso-uid-b", "serve", nil, apps.Limits{})
	waitFor(t, "the probes", 2*time.Minute, func() bool { return strings.Contains(a.log(t), "PROBES DONE") })
	appsUID, _, _ := lookupUID(t, appsUser)
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || hostUID(pid) != appsUID {
			continue
		}
		cg, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
		cmd, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
		if strings.Contains(string(cg), "libpod-") && !strings.Contains(string(cg), "libpod-conmon") {
			t.Errorf("process %d (%s) runs as the app user inside a container's control group: %s", pid, strings.TrimSpace(string(cmd)), cg)
		}
	}
	for _, id := range []string{a.id} {
		for _, pid := range appProcesses(id) {
			if hostUID(pid) == appsUID {
				t.Errorf("a process of an app runs as the app user")
			}
		}
	}
	// Even root in the app cannot become the app user: it is not mapped.
	if m := probeLine(a.log(t), "uid_map"); strings.HasPrefix(m, "0 0 ") {
		t.Errorf("the app user is mapped into the app: %s", m)
	}
}

// Without the packet filter no app runs; with it back, they run again.
func TestWithoutFilter(t *testing.T) {
	c := client(t)
	v := start(t, c, "iso-nofilter", "serve", nil, apps.Limits{})
	run(t, "nft", "delete", "table", "inet", "ownpanel_apps")
	defer exec.Command("systemctl", "reload", "ownpanel-apps-setup").Run()
	waitFor(t, "the apps to be stopped", 30*time.Second, func() bool {
		return len(appProcesses(v.id)) == 0 && v.get(t).State == apps.StatePaused
	})
	st, err := c.Status(context.Background())
	if err != nil || st.Available || st.Reason != apps.UnavailableNetwork {
		t.Errorf("status without the filter: %+v %v", st, err)
	}
	if in := v.get(t); in.State != apps.StatePaused {
		t.Errorf("state without the filter: %+v", in)
	}
	run(t, "systemctl", "reload", "ownpanel-apps-setup")
	waitFor(t, "the app to run again", 2*time.Minute, func() bool {
		body, err := httpGetAsCaddy(t, v.in.Upstream, "/")
		return err == nil && strings.Contains(body, "hello from "+v.id)
	})

	// Also while the app service is stopped (as during an update): the
	// runtime notices on its own and kills every app.
	waitFor(t, "the app to answer", time.Minute, func() bool {
		body, err := httpGetAsCaddy(t, v.in.Upstream, "/")
		return err == nil && strings.Contains(body, "hello from "+v.id)
	})
	run(t, "systemctl", "stop", "ownpanel-apps")
	run(t, "nft", "delete", "table", "inet", "ownpanel_apps")
	waitFor(t, "the runtime to kill the app", 30*time.Second, func() bool { return len(appProcesses(v.id)) == 0 })
	run(t, "systemctl", "reload", "ownpanel-apps-setup")
	run(t, "systemctl", "start", "ownpanel-apps")
	c = client(t)
	waitFor(t, "the app to run again", 2*time.Minute, func() bool {
		body, err := httpGetAsCaddy(t, v.in.Upstream, "/")
		return err == nil && strings.Contains(body, "hello from "+v.id)
	})
}

// `systemctl reload nftables` flushes the whole ruleset; the tables of
// apps and builds are back when it returns, and the app answers again,
// started anew by the app service if the runtime killed it in the moment
// between (security re-review L-a).
func TestNftablesReload(t *testing.T) {
	c := client(t)
	v := start(t, c, "iso-nftreload", "serve", nil, apps.Limits{})
	if exec.Command("systemctl", "is-active", "--quiet", "nftables").Run() != nil {
		// Its start flushes the ruleset too; the setup puts the table back.
		run(t, "systemctl", "start", "nftables")
	}
	run(t, "systemctl", "reload", "nftables")
	run(t, "nft", "list", "table", "inet", "ownpanel_apps")
	if _, err := os.Stat("/etc/systemd/system/nftables.service.d/ownpanel-build.conf"); err == nil {
		run(t, "nft", "list", "table", "inet", "ownpanel_build")
	}
	c = client(t)
	waitFor(t, "the app to answer after the reload", time.Minute, func() bool {
		in, err := c.Get(context.Background(), v.app, v.ver)
		if err != nil || in.State != apps.StateRunning {
			return false
		}
		body, err := httpGetAsCaddy(t, in.Upstream, "/")
		return err == nil && strings.Contains(body, "hello from "+v.id)
	})
}

// A connection between two other programs on this server whose client
// side got a port of the apps' range (the kernel picks such ports for
// outgoing connections too) works: only connections to an app are judged,
// not the answers on someone else's.
func TestClientPortInRange(t *testing.T) {
	last := 20999
	if data, err := os.ReadFile("/etc/ownpanel/apps.env"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if v, ok := strings.CutPrefix(line, "OWNPANEL_APPS_PORTS="); ok {
				if _, b, ok := strings.Cut(v, "-"); ok {
					if n, err := strconv.Atoi(strings.TrimSpace(b)); err == nil {
						last = n
					}
				}
			}
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.Write([]byte("ok"))
	}()
	d := net.Dialer{Timeout: 5 * time.Second, LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: last}}
	c, err := d.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("connecting from port %d: %v", last, err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ok" {
		t.Errorf("the answer to port %d: %q %v", last, buf, err)
	}
}

// Another user who listens on an app's port before the app gets it
// receives nothing: only the runtime's sockets may answer there. The app
// cannot start on that port and has no address while it does not run
// (security review M2).
func TestPortSquatting(t *testing.T) {
	c := client(t)
	a := start(t, c, "iso-squat-a", "serve", nil, apps.Limits{})
	port := a.in.Upstream
	if err := c.Remove(context.Background(), a.app, a.ver); err != nil {
		t.Fatal(err)
	}
	uid, gid, _ := lookupUID(t, "nobody")
	image(t)
	sq := exec.Command(probeBin)
	sq.Env = []string{modeEnv + "=listen", "OWNPANEL_APPTEST_TARGET=" + port, "OWNPANEL_APPTEST_SECONDS=15"}
	sq.Dir = "/"
	sq.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	out, err := sq.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := sq.Start(); err != nil {
		t.Fatal(err)
	}
	defer sq.Process.Kill()
	rd := bufio.NewReader(out)
	if line, _ := rd.ReadString('\n'); !strings.Contains(line, "LISTENING") {
		t.Fatalf("the squatter could not listen on %s: %s", port, line)
	}
	// The next version gets the lowest free port: the squatter's.
	img := image(t)
	in, err := c.Run(context.Background(), "iso-squat-b", "1", apps.Spec{Image: img, Port: appPort, Env: map[string]string{modeEnv: "serve"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Remove(context.Background(), "iso-squat-b", "1")
	// Ports are handed out in turn (#196), so it usually gets another
	// one; if it got the squatter's, it must run on it.
	switch {
	case in.State == apps.StateRunning:
		t.Logf("the app runs on %s (the squatter has %s)", in.Upstream, port)
	case in.Upstream != "":
		t.Errorf("a version that does not run has an address: %+v", in)
	}
	// The web server asks there; the squatter must never be reached.
	cuid, cgid, _ := lookupUID(t, "caddy")
	for range 5 {
		as(t, cuid, cgid, "get", "http://"+port+"/")
	}
	rest, _ := io.ReadAll(rd) // the squatter ends after its 15 s
	sq.Wait()
	if !strings.Contains(string(rest), "ACCEPTED 0") {
		t.Errorf("the squatter received connections: %s", rest)
	}
}

// The processes Podman runs for a version besides its container (conmon,
// its user-space network, its port forwarder) are below the version's own
// limits, not in a group every app shares (security review L2).
func TestHelpersBelowVersionLimits(t *testing.T) {
	c := client(t)
	v := start(t, c, "iso-helpers", "serve", nil, apps.Limits{CPUMillis: 200, MemoryBytes: 256 << 20, Processes: 100})
	appsUID, _, _ := lookupUID(t, appsUser)
	group := "/apps/" + "ownpanel-app-" + v.app + "_" + v.ver + "/helpers"
	var helpers []string
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || hostUID(pid) != appsUID {
			continue
		}
		comm, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
		cg, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
		name := strings.TrimSpace(string(comm))
		if strings.Contains(string(cg), group) {
			helpers = append(helpers, name)
		}
	}
	slices.Sort(helpers)
	t.Logf("helpers of the version: %v", helpers)
	for _, want := range []string{"conmon", "slirp4netns", "rootlessport"} {
		if !slices.Contains(helpers, want) {
			t.Errorf("%s is not below the version's limits (%v)", want, helpers)
		}
	}
	base := "/sys/fs/cgroup/system.slice/ownpanel-apps-runtime.service/apps/ownpanel-app-" + v.app + "_" + v.ver
	for file, want := range map[string]string{"cpu.max": "20000 100000", "pids.max": "164", "memory.max": strconv.Itoa(256<<20 + 128<<20)} {
		if data, err := os.ReadFile(base + "/" + file); err != nil || strings.TrimSpace(string(data)) != want {
			t.Errorf("%s of the version: %q %v, want %q", file, data, err, want)
		}
	}
	if body, err := httpGetAsCaddy(t, v.in.Upstream, "/"); err != nil || !strings.Contains(body, "hello") {
		t.Errorf("the app does not answer with its helpers moved: %q %v", body, err)
	}
}
