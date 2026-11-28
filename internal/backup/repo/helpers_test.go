package repo

import (
	"archive/tar"
	"bytes"
	"context"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/depot"
	"github.com/danielgtmn/depot/local"
)

const testChunk = 1024

// testKey is a fixed recovery key for tests.
var testKey = keyOfBytes(&[32]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32})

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
	r.pageBits, r.pageMin, r.pageMax = 2, 2, 4096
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
	// The producer's PAX records: ctime defaults to mod, ino to a hash of
	// the name; noID leaves them out.
	ctime time.Time
	ino   uint64
	noID  bool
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
			hdr := &tar.Header{Name: f.name, Mode: mode, ModTime: mod, Typeflag: tar.TypeReg, Size: int64(len(f.body)), Format: tar.FormatPAX}
			if !f.noID && !f.dir && f.link == "" {
				ctime, ino := f.ctime, f.ino
				if ctime.IsZero() {
					ctime = mod
				}
				if ino == 0 {
					h := fnv.New64a()
					io.WriteString(h, f.name)
					ino = h.Sum64()
				}
				hdr.PAXRecords = map[string]string{
					PAXChangeTime: strconv.FormatInt(ctime.UnixNano(), 10),
					PAXInode:      strconv.FormatUint(ino, 10),
				}
			}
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

func objectPath(dir string, k objKey) string {
	id := k.id()
	return filepath.Join(dir, "objects", id[:2], id)
}

// entriesOf walks a snapshot and returns its entries (copies).
func entriesOf(t *testing.T, r *Repo, id string) []entry {
	t.Helper()
	snap, err := r.Snapshot(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []entry
	if err := snap.walk(context.Background(), func(e *entry) error {
		out = append(out, *e)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// hookStore lets a test step in before store operations.
type hookStore struct {
	depot.Store
	mu     sync.Mutex
	put    func(name string)
	putNew func(name string)
	list   func(prefix string)
	del    func(name string)
	get    func(name string)
}

func (h *hookStore) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	h.hook(&h.get, name)
	return h.Store.Get(ctx, name)
}

func (h *hookStore) hook(f *func(string), name string) {
	h.mu.Lock()
	fn := *f
	h.mu.Unlock()
	if fn != nil {
		fn(name)
	}
}

func (h *hookStore) set(f *func(string), fn func(string)) {
	h.mu.Lock()
	*f = fn
	h.mu.Unlock()
}

func (h *hookStore) Put(ctx context.Context, name string, r io.Reader, size int64, o *depot.PutOptions) error {
	h.hook(&h.put, name)
	return h.Store.Put(ctx, name, r, size, o)
}

func (h *hookStore) PutNew(ctx context.Context, name string, r io.Reader, size int64, o *depot.PutOptions) error {
	h.hook(&h.putNew, name)
	return h.Store.PutNew(ctx, name, r, size, o)
}

func (h *hookStore) List(ctx context.Context, prefix string, fn func(depot.Info) error) error {
	h.hook(&h.list, prefix)
	return h.Store.List(ctx, prefix, fn)
}

func (h *hookStore) Delete(ctx context.Context, name string) error {
	h.hook(&h.del, name)
	return h.Store.Delete(ctx, name)
}

// chunkBlobs lists the objects on the target that are not pages of a
// snapshot.
func chunkBlobs(t *testing.T, r *Repo) []string {
	t.Helper()
	snaps, err := r.Snapshots(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	pages := map[string]bool{}
	for _, s := range snaps {
		snap, err := r.Snapshot(context.Background(), s.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range snap.m.Parts {
			for _, id := range p.Pages {
				pages[objectName(id)] = true
			}
		}
	}
	var out []string
	for _, n := range blobs(t, r.store, "objects/") {
		if !pages[n] {
			out = append(out, n)
		}
	}
	return out
}

// writeRaw stores a snapshot of one part with the given entries as they
// are, without the checks Backup makes: what a damaged or forged target
// could hold. Pages hold perPage entries.
func writeRaw(t *testing.T, r *Repo, part string, es []entry, perPage int) string {
	t.Helper()
	pl := partList{Name: part}
	for i := 0; i < len(es); i += perPage {
		data := pageOf(t, es[i:min(i+perPage, len(es))])
		id := r.objectID(data)
		if _, err := r.putObject(context.Background(), id, data); err != nil {
			t.Fatal(err)
		}
		pl.Pages = append(pl.Pages, id)
	}
	for _, e := range es {
		switch e.Type {
		case typeFile:
			pl.Files++
			pl.Bytes += e.Size
		case typeDir:
			pl.Dirs++
		case typeLink:
			pl.Links++
		}
	}
	now := r.now()
	id := now.UTC().Format(snapshotTimeStyle) + "-" + randomHex(8)
	m := &manifest{Version: 1, ID: id, Time: now.UTC().Format(time.RFC3339Nano), Host: "forged", ChunkSize: r.chunkSize, Parts: []partList{pl}}
	sealed, err := r.sealManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.store.PutNew(context.Background(), snapshotName(id), bytes.NewReader(sealed), int64(len(sealed)), nil); err != nil {
		t.Fatal(err)
	}
	return id
}

// fileEntry stores body as the content of a file entry.
func fileEntry(t *testing.T, r *Repo, p, body string) entry {
	t.Helper()
	e := entry{Path: p, Type: typeFile, Mode: 0o644, MTime: oldTime.UnixNano(), Size: int64(len(body))}
	for i := 0; i < len(body); i += r.chunkSize {
		c := []byte(body[i:min(i+r.chunkSize, len(body))])
		id := r.objectID(c)
		if _, err := r.putObject(context.Background(), id, c); err != nil {
			t.Fatal(err)
		}
		e.Chunks = append(e.Chunks, keyOf(id))
	}
	return e
}

// pageOf is the stored form of a page holding es.
func pageOf(t *testing.T, es []entry) []byte {
	t.Helper()
	data := []byte(pageStart)
	for i := range es {
		ej, err := es[i].marshal()
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			data = append(data, ',')
		}
		data = append(data, ej...)
	}
	return append(data, pageEnd...)
}
