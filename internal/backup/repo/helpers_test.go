package repo

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/depot"
	"github.com/danielgtmn/depot/local"
)

const testChunk = 1024

// testKey is a fixed recovery key for tests.
var testKey = RecoveryKey{k: [32]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32}}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// newStore returns an empty local store and its directory.
func newStore(t *testing.T) (*local.Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := local.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, dir
}

// testRepo sets up a target with small chunks and a fake clock.
func testRepo(t *testing.T, store depot.Store, opts Options) (*Repo, *fakeClock) {
	t.Helper()
	r, err := Init(context.Background(), store, testKey, opts)
	if err != nil {
		t.Fatal(err)
	}
	return tune(r), clockOf(r)
}

var clocks sync.Map

func tune(r *Repo) *Repo {
	c := &fakeClock{t: time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)}
	clocks.Store(r, c)
	r.chunkSize = testChunk
	r.now = c.now
	return r
}

func clockOf(r *Repo) *fakeClock {
	c, _ := clocks.Load(r)
	return c.(*fakeClock)
}

// file is one entry of a test tar stream.
type file struct {
	name string
	body string
	mode int64
	link string // a symlink if set
	dir  bool
	mod  time.Time
}

var oldTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// tarOf returns a function that writes the files as a tar stream.
func tarOf(files ...file) func(io.Writer) error {
	return func(w io.Writer) error {
		tw := tar.NewWriter(w)
		for _, f := range files {
			mod := f.mod
			if mod.IsZero() {
				mod = oldTime
			}
			mode := f.mode
			if mode == 0 {
				mode = 0o644
			}
			hdr := &tar.Header{Name: f.name, Mode: mode, ModTime: mod, Typeflag: tar.TypeReg, Size: int64(len(f.body))}
			switch {
			case f.dir:
				hdr.Typeflag, hdr.Size, hdr.Name = tar.TypeDir, 0, f.name+"/"
			case f.link != "":
				hdr.Typeflag, hdr.Size, hdr.Linkname = tar.TypeSymlink, 0, f.link
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if hdr.Typeflag == tar.TypeReg {
				if _, err := io.WriteString(tw, f.body); err != nil {
					return err
				}
			}
		}
		return tw.Close()
	}
}

func fileOf(body string) func(io.Writer) error {
	return func(w io.Writer) error {
		_, err := io.WriteString(w, body)
		return err
	}
}

// big returns n bytes that do not compress well and differ per seed.
func big(seed string, n int) string {
	var b strings.Builder
	x := uint32(2166136261)
	for _, c := range seed {
		x = (x ^ uint32(c)) * 16777619
	}
	for b.Len() < n {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		b.WriteByte(byte(x))
	}
	return b.String()
}

// restoreTar restores a snapshot as a tar stream and returns name → body
// ("<dir>" for folders, "-> target" for links).
func restoreTar(t *testing.T, r *Repo, id string, opts RestoreOptions) map[string]string {
	t.Helper()
	var buf bytes.Buffer
	if _, err := r.RestoreTar(context.Background(), id, &buf, opts); err != nil {
		t.Fatal(err)
	}
	return readTar(t, &buf)
}

func readTar(t *testing.T, r io.Reader) map[string]string {
	t.Helper()
	out := map[string]string{}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			out[hdr.Name] = "<dir>"
		case tar.TypeSymlink:
			out[hdr.Name] = "-> " + hdr.Linkname
		default:
			b, _ := io.ReadAll(tr)
			out[hdr.Name] = string(b)
		}
	}
}

// blobs lists every blob name below prefix in the store directory.
func blobs(t *testing.T, store depot.Store, prefix string) []string {
	t.Helper()
	var names []string
	if err := store.List(context.Background(), prefix, func(i depot.Info) error {
		names = append(names, i.Name)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	return names
}

func mustBackup(t *testing.T, r *Repo, parts ...Part) BackupSummary {
	t.Helper()
	sum, err := r.Backup(context.Background(), parts, BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func objectPath(dir, id string) string { return filepath.Join(dir, "objects", id[:2], id) }
