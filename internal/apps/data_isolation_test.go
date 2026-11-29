//go:build podman && linux

package apps_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// The data of apps (#147), checked on a real server.

const dataRoot = "/var/lib/ownpanel-apps/work/data"

func dataHandler(w http.ResponseWriter, r *http.Request) {
	name := filepath.Join(apps.DataPath, r.URL.Query().Get("name"))
	switch r.URL.Path {
	case "/data/put":
		os.MkdirAll(filepath.Dir(name), 0o755)
		if err := os.WriteFile(name, []byte(r.URL.Query().Get("text")), 0o644); err != nil {
			http.Error(w, err.Error(), 500)
		}
	case "/data/get":
		data, err := os.ReadFile(name)
		if err != nil {
			http.Error(w, err.Error(), 404)
			return
		}
		w.Write(data)
	case "/data/fill":
		mb, _ := strconv.Atoi(r.URL.Query().Get("mb"))
		f, err := os.Create(name)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer f.Close()
		chunk := bytes.Repeat([]byte("x"), 1<<20)
		n := 0
		for ; n < mb; n++ {
			if _, err := f.Write(chunk); err != nil {
				fmt.Fprintf(w, "STOPPED %d %s", n, errText(err))
				return
			}
		}
		if err := f.Sync(); err != nil {
			fmt.Fprintf(w, "STOPPED %d %s", n, errText(err))
			return
		}
		fmt.Fprintf(w, "WROTE %d", n)
	}
}

// fsxattr is struct fsxattr (FS_IOC_FSSETXATTR sets a file's project).
type fsxattr struct {
	xflags, extsize, nextents, projid, cowextsize uint32
	pad                                           [8]byte
}

// dataHostile tries to get out of /data or around its limit, and leaves
// links and special files there for whoever reads the data later.
func dataHostile() {
	d := apps.DataPath
	// Another project would escape the limit.
	if f, err := os.Open(d); err == nil {
		var x fsxattr
		_, _, e1 := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 0x801c581f, uintptr(unsafe.Pointer(&x)))
		x.projid = 1
		_, _, e2 := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 0x401c5820, uintptr(unsafe.Pointer(&x)))
		f.Close()
		probe("data:setproject", fmt.Sprintf("get=%d set=%d", e1, e2))
	}
	// A hard link to a file of the image: the image's files are on the
	// same disk.
	probe("data:hardlink-image", errText(os.Link("/probe", d+"/probe-link")))
	probe("data:mknod", errText(syscall.Mknod(d+"/null", syscall.S_IFCHR|0o666, 1<<8|3)))
	os.WriteFile(d+"/run", []byte("#!/probe\n"), 0o755)
	probe("data:exec", errText(exec.Command(d+"/run").Run()))
	// Links pointing out, a pipe and a socket, for the backup and the
	// restore to trip over.
	for name, target := range map[string]string{"shadow": "/etc/shadow", "panel": "/var/lib/ownpanel/ownpanel.db", "up": "../../../../../..", "self": "."} {
		os.Remove(d + "/" + name)
		os.Symlink(target, d+"/"+name)
	}
	syscall.Mkfifo(d+"/fifo", 0o600)
	// Things that would make a copy huge: a sparse file of 1 TB and a
	// thousand names of one file.
	if f, err := os.Create(d + "/sparse"); err == nil {
		probe("data:sparse", fmt.Sprint(f.Truncate(1 << 40)))
		f.Close()
	}
	os.WriteFile(d+"/one", bytes.Repeat([]byte("x"), 1<<20), 0o644)
	for i := range 1000 {
		os.Link(d+"/one", d+"/one-"+strconv.Itoa(i))
	}
	if ln, err := netListenUnix(d + "/sock"); err == nil {
		defer ln.Close()
	}
	probe("data:done", "ok")
}

func netListenUnix(p string) (io.Closer, error) {
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: p}); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), p), nil
}

func get(t *testing.T, v *version, path string) string {
	t.Helper()
	body, err := httpGetAsCaddy(t, v.in.Upstream, path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return body
}

// The data belongs to the app: every version sees it, it outlives them,
// and nothing outside the app can read it.
func TestAppDataStaysWithTheApp(t *testing.T) {
	c := client(t)
	v1 := start(t, c, "iso-data", "serve", nil, apps.Limits{})
	get(t, v1, "/data/put?name=dir/marker&text=kept")
	v2 := start(t, c, "iso-data", "serve", nil, apps.Limits{})
	if got := get(t, v2, "/data/get?name=dir/marker"); got != "kept" {
		t.Fatalf("the second version reads %q", got)
	}
	d, err := c.Data(context.Background(), "iso-data")
	if err != nil || d.State != apps.DataReady || d.LimitBytes < apps.MinDataBytes || d.UsedBytes == 0 {
		t.Fatalf("%+v %v", d, err)
	}
	// Only the app's own ids reach it: not the app user outside its
	// namespace, not the panel, Caddy, builds, or another app's root.
	other := start(t, c, "iso-data-other", "serve", nil, apps.Limits{})
	get(t, other, "/data/put?name=x&text=y")
	var ownRoot, otherRoot syscall.Stat_t
	syscall.Stat(filepath.Join(dataRoot, "iso-data"), &ownRoot)
	syscall.Stat(filepath.Join(dataRoot, "iso-data-other"), &otherRoot)
	if ownRoot.Uid == otherRoot.Uid {
		t.Fatal("two apps share the owner of their data")
	}
	marker := filepath.Join(dataRoot, "iso-data", "files", "dir", "marker")
	for _, who := range []string{"ownpanel-apps", "ownpanel", "caddy", "ownpanel-build", "nobody"} {
		if uid, gid, ok := lookupUID(t, who); ok {
			if out := as(t, uid, gid, "read", marker); strings.Contains(out, "READABLE "+marker) || strings.Contains(out, "/data/iso-data/") {
				t.Errorf("%s reaches the data: %s", who, out)
			}
		}
	}
	if out := as(t, int(otherRoot.Uid), int(otherRoot.Gid), "read", marker); strings.Contains(out, "READABLE "+marker) {
		t.Errorf("another app's root reads the data: %s", out)
	}
	// The data cannot go while a version is there.
	if err := c.RemoveData(context.Background(), "iso-data"); err == nil {
		t.Error("the data of an app with versions was removed")
	}
}

// The limit holds: writing stops at it, also for a version that started
// before the limit was lowered.
func TestAppDataLimit(t *testing.T) {
	c := client(t)
	v := start(t, c, "iso-data-limit", "serve", nil, apps.Limits{})
	if _, err := c.SetDataLimit(context.Background(), "iso-data-limit", 32<<20); err != nil {
		t.Fatal(err)
	}
	out := get(t, v, "/data/fill?name=big&mb=100")
	if !strings.HasPrefix(out, "STOPPED") || !strings.Contains(out, "quota") {
		t.Fatalf("writing 100 MB into 32 MB: %s", out)
	}
	d, err := c.Data(context.Background(), "iso-data-limit")
	if err != nil || d.UsedBytes > 32<<20 {
		t.Fatalf("%+v %v", d, err)
	}
	// Lower than what it holds: refused.
	if _, err := c.SetDataLimit(context.Background(), "iso-data-limit", 16<<20); err == nil {
		t.Error("a limit below what the app holds was taken")
	}
}

// What the app leaves in its data cannot lead the service, the backup or
// a restore outside it, and the app cannot change its project, link
// files of its image in, make devices or run anything from it.
func TestHostileAppData(t *testing.T) {
	c := client(t)
	v := start(t, c, "iso-data-hostile", "datahostile", nil, apps.Limits{})
	waitFor(t, "the probes", time.Minute, func() bool { return probeLine(v.log(t), "data:done") != "" })
	log := v.log(t)
	if got := probeLine(log, "data:setproject"); !strings.HasPrefix(got, "get=0 set=") || strings.HasSuffix(got, "set=0") {
		t.Errorf("setting another project: %s", got)
	}
	for _, p := range []string{"data:hardlink-image", "data:mknod", "data:exec"} {
		if got := probeLine(log, p); got == "" || got == "ok" {
			t.Errorf("%s: %q", p, got)
		}
	}
	files := filepath.Join(dataRoot, "iso-data-hostile", "files")
	out, _ := exec.Command("lsattr", "-pd", files).CombinedOutput()
	if !strings.HasPrefix(strings.TrimSpace(string(out)), "20") {
		t.Errorf("project of the data: %s", out)
	}
	// The copy holds the links as links and nothing of what they point at.
	var copy bytes.Buffer
	if err := c.DataArchive(context.Background(), "iso-data-hostile", &copy); err != nil {
		t.Fatal(err)
	}
	shadow, _ := os.ReadFile("/etc/shadow")
	if len(shadow) > 16 && bytes.Contains(copy.Bytes(), shadow[:16]) {
		t.Fatal("the copy holds the server's /etc/shadow")
	}
	// The sparse file and the further names of the hard-linked file are
	// left out: the copy stays small (#147 review H1).
	if copy.Len() > 8<<20 {
		t.Errorf("the copy is %d bytes", copy.Len())
	}
	if !strings.Contains(copy.String(), "sparse file") || !strings.Contains(copy.String(), "another name of a file already copied") {
		t.Error("what was left out is not reported")
	}
	links := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(copy.Bytes()))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeSymlink {
			links[strings.TrimPrefix(h.Name, "app-data/iso-data-hostile/files/")] = h.Linkname
		}
		if strings.HasSuffix(h.Name, "/fifo") && h.PAXRecords["OWNPANEL.skipped"] == "" {
			t.Error("the pipe was read")
		}
	}
	if links["shadow"] != "/etc/shadow" || links["up"] != "../../../../../.." {
		t.Errorf("links in the copy: %v", links)
	}
	// Restored, the links come back as links; nothing outside changed.
	before, _ := os.ReadFile("/etc/shadow")
	if _, err := c.RestoreData(context.Background(), "iso-data-hostile", bytes.NewReader(copy.Bytes())); err != nil {
		t.Fatal(err)
	}
	if l, err := os.Readlink(filepath.Join(files, "shadow")); err != nil || l != "/etc/shadow" {
		t.Errorf("restored link: %q %v", l, err)
	}
	if after, _ := os.ReadFile("/etc/shadow"); !bytes.Equal(before, after) {
		t.Fatal("/etc/shadow changed")
	}
	// A stream that puts a file below a link is refused, and the data
	// stays as it was.
	var bad bytes.Buffer
	tw := tar.NewWriter(&bad)
	tw.WriteHeader(&tar.Header{Name: "app-data/iso-data-hostile/", Typeflag: tar.TypeDir, Mode: 0o700})
	tw.WriteHeader(&tar.Header{Name: "app-data/iso-data-hostile/files/", Typeflag: tar.TypeDir, Mode: 0o777})
	tw.WriteHeader(&tar.Header{Name: "app-data/iso-data-hostile/files/l", Typeflag: tar.TypeSymlink, Linkname: "/etc"})
	tw.WriteHeader(&tar.Header{Name: "app-data/iso-data-hostile/files/l/ownpanel-evil", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
	tw.Write([]byte("x"))
	tw.WriteHeader(&tar.Header{Name: "app-data/iso-data-hostile/format-1", Typeflag: tar.TypeReg, Mode: 0o600})
	tw.WriteHeader(&tar.Header{Name: "app-data/iso-data-hostile/owners", Typeflag: tar.TypeReg, Mode: 0o600})
	tw.Close()
	if _, err := c.RestoreData(context.Background(), "iso-data-hostile", &bad); err == nil {
		t.Error("a file below a link was restored")
	}
	if _, err := os.Lstat("/etc/ownpanel-evil"); err == nil {
		t.Fatal("a restore wrote into /etc")
	}
	if _, err := os.Readlink(filepath.Join(files, "shadow")); err != nil {
		t.Error("a refused restore changed the data")
	}
}

// Root reads the limits the app service asks for without following a
// link the app user placed.
func TestDataQuotasFileIsNotFollowed(t *testing.T) {
	client(t)
	uid, gid, ok := lookupUID(t, "ownpanel-apps")
	if !ok {
		t.Skip("no app user")
	}
	work := t.TempDir()
	os.Mkdir(filepath.Join(work, "state"), 0o700)
	os.Symlink("/etc/shadow", filepath.Join(work, "state", "data-quotas"))
	os.Lchown(work, uid, gid)
	os.Lchown(filepath.Join(work, "state"), uid, gid)
	os.Lchown(filepath.Join(work, "state", "data-quotas"), uid, gid)
	out, err := exec.Command("/usr/local/bin/ownpaneld", "apps-data-quotas", "-work", work, "-max-apps", "2", "-data-size", "1G").CombinedOutput()
	if err == nil {
		t.Fatalf("a linked limits file was read: %s", out)
	}
}
