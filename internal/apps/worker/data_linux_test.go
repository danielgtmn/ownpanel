//go:build linux

package worker

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/apps/appdata"
)

// The data goes out as a stream and comes back over the socket: the app's
// versions stop for the swap and start again, and the restored data is
// what was copied.
func TestDataBackupAndRestore(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	ctx := context.Background()
	for _, v := range []string{"v1", "v2"} {
		if _, err := e.w.RunVersion(ctx, "shop", v, keyed("k")); err != nil {
			t.Fatal(err)
		}
	}
	files := e.w.dataFiles("shop")
	os.MkdirAll(filepath.Join(files, "db"), 0o755)
	os.WriteFile(filepath.Join(files, "db", "x"), []byte("before"), 0o600)
	os.Symlink("/etc/passwd", filepath.Join(files, "link"))

	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: e.w.Handler()}
	go srv.Serve(ln)
	defer srv.Close()
	c := apps.NewClient(sock)

	var copy bytes.Buffer
	if err := c.DataArchive(ctx, "shop", &copy); err != nil {
		t.Fatal(err)
	}
	if _, err := appdata.Check(bytes.NewReader(copy.Bytes()), tar.NewWriter(&bytes.Buffer{}), appdata.CheckOptions{From: "shop", To: "shop", KeepSkipped: true, Key: "k"}); err != nil {
		t.Fatalf("the copy: %v", err)
	}
	os.WriteFile(filepath.Join(files, "db", "x"), []byte("after"), 0o600)
	os.WriteFile(filepath.Join(files, "new"), []byte("new"), 0o600)
	starts := e.rt.startCount()

	d, err := c.RestoreData(ctx, "shop", bytes.NewReader(copy.Bytes()))
	if err != nil || d.State != apps.DataReady {
		t.Fatalf("%+v %v", d, err)
	}
	if data, _ := os.ReadFile(filepath.Join(files, "db", "x")); string(data) != "before" {
		t.Errorf("restored %q", data)
	}
	if _, err := os.Lstat(filepath.Join(files, "new")); err == nil {
		t.Error("data written after the copy is kept")
	}
	if l, _ := os.Readlink(filepath.Join(files, "link")); l != "/etc/passwd" {
		t.Errorf("link %q", l)
	}
	e.rt.mu.Lock()
	swaps := len(e.rt.swaps)
	e.rt.mu.Unlock()
	if swaps != 1 {
		t.Errorf("%d swaps", swaps)
	}
	// The replaced data goes afterwards, not during the swap (#147 review M2).
	waitFor(t, "the replaced data to be removed", func() bool {
		e.rt.mu.Lock()
		defer e.rt.mu.Unlock()
		return slices.Contains(e.rt.dropped, e.w.dataDir("shop"))
	})
	waitFor(t, "both versions to run again", func() bool {
		return e.rt.running(containerName("shop", "v1")) && e.rt.running(containerName("shop", "v2")) && e.rt.startCount() >= starts+2
	})

	// A broken stream changes nothing.
	bad := copy.Bytes()[:len(copy.Bytes())/2]
	if _, err := c.RestoreData(ctx, "shop", bytes.NewReader(bad)); err == nil {
		t.Error("a broken stream was restored")
	}
	if data, _ := os.ReadFile(filepath.Join(files, "db", "x")); string(data) != "before" {
		t.Errorf("after a failed restore %q", data)
	}
	d, _ = e.w.DataOf("shop")
	if d.State != apps.DataReady || !strings.Contains(d.Message, "restoring the data failed") {
		t.Errorf("%+v", d)
	}
	// Unknown apps.
	if err := c.DataArchive(ctx, "nope", &bytes.Buffer{}); !apps.IsNotFound(err) {
		t.Errorf("unknown app: %v", err)
	}
}

// Two restores back to back: the data the first one replaced goes while
// the second is already writing its restore/, and that must neither break
// the second nor swap in a part of it (#147 re-check M-a).
func TestTwoRestoresBackToBack(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "shop", "v1", keyed("k")); err != nil {
		t.Fatal(err)
	}
	files := e.w.dataFiles("shop")
	copyOf := func(content string) []byte {
		os.RemoveAll(filepath.Join(files, "db"))
		os.MkdirAll(filepath.Join(files, "db"), 0o755)
		for i := range 50 {
			os.WriteFile(filepath.Join(files, "db", "f"+strings.Repeat("x", i)), []byte(content), 0o600)
		}
		var b bytes.Buffer
		if err := e.w.PackData(ctx, "shop", &b); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	first, second := copyOf("first"), copyOf("second")
	os.WriteFile(filepath.Join(files, "now"), []byte("now"), 0o600)

	gate := make(chan struct{})
	e.rt.mu.Lock()
	e.rt.dropGate = gate
	e.rt.mu.Unlock()
	if _, err := e.w.RestoreData(ctx, "shop", bytes.NewReader(first)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first restore's versions", func() bool { return e.rt.running(containerName("shop", "v1")) })
	// The second restore lets the first one's removal run halfway through
	// its own stream, and goes on once it is done.
	var once sync.Once
	r := &midReader{r: bytes.NewReader(second), at: len(second) / 2, fn: func() {
		once.Do(func() {
			close(gate)
			waitFor(t, "the first removal", func() bool {
				e.rt.mu.Lock()
				defer e.rt.mu.Unlock()
				return len(e.rt.dropped) >= 1
			})
		})
	}}
	d, err := e.w.RestoreData(ctx, "shop", r)
	if err != nil || d.State != apps.DataReady {
		t.Fatalf("second restore: %+v %v", d, err)
	}
	for i := range 50 {
		if data, _ := os.ReadFile(filepath.Join(files, "db", "f"+strings.Repeat("x", i))); string(data) != "second" {
			t.Fatalf("file %d after the second restore: %q", i, data)
		}
	}
	waitFor(t, "both removals", func() bool {
		e.rt.mu.Lock()
		defer e.rt.mu.Unlock()
		return len(e.rt.dropped) == 2
	})
	left, _ := os.ReadDir(e.w.dataDir("shop"))
	if len(left) != 1 || left[0].Name() != "files" {
		t.Errorf("left in the app's folder: %v", left)
	}
}

// midReader calls fn once the reading reaches at.
type midReader struct {
	r  io.Reader
	at int
	n  int
	fn func()
}

func (m *midReader) Read(p []byte) (int, error) {
	if m.n < m.at && m.n+len(p) > m.at {
		p = p[:m.at-m.n]
	}
	if m.n == m.at {
		m.fn()
	}
	n, err := m.r.Read(p)
	m.n += n
	return n, err
}
