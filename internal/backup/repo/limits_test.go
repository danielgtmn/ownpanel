package repo

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtmn/depot"
)

// rawTar writes the headers (and bodies of regular files) as they are.
func rawTar(hdrs ...rawEntry) func(io.Writer) error {
	return func(w io.Writer) error {
		tw := tar.NewWriter(w)
		for _, h := range hdrs {
			hdr := h.hdr
			if hdr.Typeflag == tar.TypeReg {
				hdr.Size = int64(len(h.body))
			}
			if hdr.Format == tar.FormatUnknown {
				hdr.Format = tar.FormatPAX
			}
			if err := tw.WriteHeader(&hdr); err != nil {
				return err
			}
			if _, err := io.WriteString(tw, h.body); err != nil {
				return err
			}
		}
		return tw.Close()
	}
}

type rawEntry struct {
	hdr  tar.Header
	body string
}

func regular(name, body string) rawEntry {
	return rawEntry{hdr: tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, ModTime: oldTime}, body: body}
}

func skipped(name, reason string) rawEntry {
	return rawEntry{hdr: tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, PAXRecords: map[string]string{PAXSkipped: reason}}}
}

// Names are bytes: a name that is not UTF-8 (a release unpacked from a
// Windows zip) and a path far longer than 4096 bytes are stored and
// restored exactly; only names beyond what the format holds are skipped.
func TestRawByteNames(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	raw := "sites/B\x81cher.pdf"
	deep := "sites/deep"
	for len(deep) < 6000 {
		deep += "/" + strings.Repeat("d", 200)
	}
	deepFile := deep + "/f.txt"
	tooLong := "sites/x" + strings.Repeat("/x", maxPathLen/2)
	longSeg := "sites/" + strings.Repeat("s", maxSegmentLen+1)
	sum := mustBackup(t, r, Part{Name: "sites", Tar: tarOf(
		file{name: "sites", dir: true, mode: 0o755},
		file{name: raw, body: "pdf"},
		file{name: deepFile, body: "deep"},
		file{name: "sites/l", link: "B\x81cher.pdf"},
		file{name: longSeg, body: "seg"},
		file{name: tooLong, body: "long"},
	)})
	if sum.Files != 2 || sum.Links != 1 || sum.Skipped != 2 ||
		!slices.Equal(sum.SkippedFirst, []SkippedEntry{{longSeg, "its name is too long"}, {tooLong[:maxLinkLen] + "…", "its name is too long"}}) {
		t.Fatalf("%+v", sum)
	}
	var paths []string
	for _, e := range entriesOf(t, r, sum.SnapshotID) {
		paths = append(paths, e.Path)
		if e.Path == "sites/l" && e.Link != "B\x81cher.pdf" {
			t.Fatalf("link %q", e.Link)
		}
	}
	if !slices.Equal(paths, []string{"sites", raw, deepFile, "sites/l"}) {
		t.Fatalf("paths %q", paths)
	}
	// Stored in base64, as path_b64 and link_b64.
	snap, _ := r.Snapshot(ctx, sum.SnapshotID)
	page, err := r.readObject(ctx, snap.m.Parts[0].Pages[0])
	if err != nil {
		t.Fatal(err)
	}
	all := string(page)
	for _, p := range snap.m.Parts[0].Pages[1:] {
		pg, _ := r.readObject(ctx, p)
		all += string(pg)
	}
	if !strings.Contains(all, `"path_b64":"`+base64.StdEncoding.EncodeToString([]byte(raw))+`"`) ||
		!strings.Contains(all, `"link_b64":"`+base64.StdEncoding.EncodeToString([]byte("B\x81cher.pdf"))+`"`) ||
		!strings.Contains(all, `"path":"`+deepFile+`"`) {
		t.Fatalf("pages %s", all)
	}

	got := restoreTar(t, r, sum.SnapshotID, RestoreOptions{})
	if got[raw] != "pdf" || got[deepFile] != "deep" || got["sites/l"] != "-> B\x81cher.pdf" || len(got) != 4 {
		t.Fatalf("restored %q", got)
	}

	// The deep path restores below an os.Root, everywhere.
	dest := t.TempDir()
	root, err := os.OpenRoot(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := r.RestoreFiles(ctx, sum.SnapshotID, root, RestoreOptions{Filter: Under(deepFile)}); err != nil {
		t.Fatal(err)
	}
	if b, err := root.ReadFile(deepFile); err != nil || string(b) != "deep" {
		t.Fatalf("%q %v", b, err)
	}
	// macOS refuses names that are not UTF-8; Linux keeps them.
	if runtime.GOOS == "linux" {
		dest := t.TempDir()
		root, _ := os.OpenRoot(dest)
		defer root.Close()
		if _, err := r.RestoreFiles(ctx, sum.SnapshotID, root, RestoreOptions{}); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(filepath.Join(dest, raw)); err != nil || string(b) != "pdf" {
			t.Fatalf("%q %v", b, err)
		}
		if l, err := os.Readlink(filepath.Join(dest, "sites/l")); err != nil || l != "B\x81cher.pdf" {
			t.Fatalf("%q %v", l, err)
		}
	}
}

// writeRawPage stores a snapshot of part "sites" with one page of the given
// JSON, counting files, dirs and links as given.
func writeRawPage(t *testing.T, r *Repo, pageJSON string, files, dirs, links int64) string {
	t.Helper()
	data := []byte(pageJSON)
	id := r.objectID(data)
	if _, err := r.putObject(ctx, id, data); err != nil {
		t.Fatal(err)
	}
	pl := partList{Name: "sites", Files: files, Dirs: dirs, Links: links, Pages: []string{id}}
	r.now = func() time.Time { return oldTime.Add(time.Duration(len(pageJSON)) * time.Second) }
	now := r.now()
	sid := now.UTC().Format(snapshotTimeStyle) + "-" + randomHex(8)
	m := &manifest{Version: 1, ID: sid, Time: now.UTC().Format(time.RFC3339Nano), Host: "forged", ChunkSize: r.chunkSize, Parts: []partList{pl}}
	sealed, err := r.sealManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.store.PutNew(ctx, snapshotName(sid), bytes.NewReader(sealed), int64(len(sealed)), nil); err != nil {
		t.Fatal(err)
	}
	return sid
}

// A reader accepts only the one stored form of a name: exactly one of
// path and path_b64, base64 only for bytes that are not UTF-8.
func TestStoredNameForms(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	good := `{"entries":[{"path_b64":"` + b64("sites/\xff") + `","type":"dir","mode":493,"mtime":0}]}`
	id := writeRawPage(t, r, good, 0, 1, 0)
	es := entriesOf(t, r, id)
	if len(es) != 1 || es[0].Path != "sites/\xff" {
		t.Fatalf("%+v", es)
	}
	bad := map[string]string{
		"both":           `{"entries":[{"path":"sites/a","path_b64":"` + b64("sites/\xff") + `","type":"dir","mode":0,"mtime":0}]}`,
		"base64 of utf8": `{"entries":[{"path_b64":"` + b64("sites/a") + `","type":"dir","mode":0,"mtime":0}]}`,
		"bad base64":     `{"entries":[{"path_b64":"c2l0ZXMv/w","type":"dir","mode":0,"mtime":0}]}`,
		"no path":        `{"entries":[{"type":"dir","mode":0,"mtime":0}]}`,
		"both links":     `{"entries":[{"path":"sites","type":"link","mode":0,"mtime":0,"link":"a","link_b64":"` + b64("\xff") + `"}]}`,
		"chunk id":       `{"entries":[{"path":"sites","type":"file","mode":0,"mtime":0,"size":1,"chunks":["../../config"]}]}`,
		"type":           `{"entries":[{"path":"sites","type":"fifo","mode":0,"mtime":0}]}`,
		"unknown field":  `{"entries":[{"path":"sites","type":"dir","mode":0,"mtime":0,"uid":0}]}`,
		"nul":            `{"entries":[{"path":"sites/a\u0000b","type":"dir","mode":0,"mtime":0}]}`,
	}
	for name, page := range bad {
		id := writeRawPage(t, r, page, 0, 1, 0)
		if _, err := r.RestoreTar(ctx, id, io.Discard, RestoreOptions{}); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Entries that cannot be stored are skipped and reported; the backup goes
// on. A report right after a file withdraws it.
func TestSkippedEntries(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	sum := mustBackup(t, r, Part{Name: "mail", Tar: rawTar(
		rawEntry{hdr: tar.Header{Name: "mail/", Typeflag: tar.TypeDir, Mode: 0o700, ModTime: oldTime}},
		rawEntry{hdr: tar.Header{Name: "mail/fifo", Typeflag: tar.TypeFifo, ModTime: oldTime}},
		rawEntry{hdr: tar.Header{Name: "mail/hard", Typeflag: tar.TypeLink, Linkname: "mail/ok", ModTime: oldTime}},
		skipped("mail/locked", "it could not be read"),
		regular("mail/ok", "fine"),
		regular("mail/shrunk", "ab\x00\x00"),
		skipped("mail/shrunk", "it changed while it was read"),
		skipped("mail/weird", "\x1b[31mred"),
		rawEntry{hdr: tar.Header{Name: "mail/z", Typeflag: tar.TypeSymlink, Linkname: strings.Repeat("l", maxLinkLen+1), ModTime: oldTime}},
	)})
	want := []SkippedEntry{
		{"mail/fifo", "special file"},
		{"mail/hard", "special file"},
		{"mail/locked", "it could not be read"},
		{"mail/shrunk", "it changed while it was read"},
		{"mail/weird", "it could not be read"},
		{"mail/z", "its link target is too long"},
	}
	if sum.Skipped != 6 || !slices.Equal(sum.SkippedFirst, want) || sum.Files != 1 || sum.Dirs != 1 {
		t.Fatalf("%+v", sum)
	}
	if got := restoreTar(t, r, sum.SnapshotID, RestoreOptions{}); len(got) != 2 || got["mail/ok"] != "fine" {
		t.Fatalf("restored %q", got)
	}

	// Only the first maxSkippedReported are named.
	var many []rawEntry
	for i := range 150 {
		many = append(many, skipped(fmt.Sprintf("mail/%03d", i), "it could not be read"))
	}
	clockOf(r).add(time.Hour)
	sum = mustBackup(t, r, Part{Name: "mail", Tar: rawTar(many...)})
	if sum.Skipped != 150 || len(sum.SkippedFirst) != maxSkippedReported {
		t.Fatalf("%d %d", sum.Skipped, len(sum.SkippedFirst))
	}
}

// Times beyond what nanoseconds in an int64 hold are stored as the nearest
// end of the range, not wrapped around.
func TestTimesOutOfRange(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	sum := mustBackup(t, r, Part{Name: "sites", Tar: tarOf(
		file{name: "sites/future", body: "f", mod: time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC)},
		file{name: "sites/past", body: "p", mod: time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC)},
	)})
	es := entriesOf(t, r, sum.SnapshotID)
	if es[0].MTime != math.MaxInt64 || es[1].MTime != math.MinInt64 {
		t.Fatalf("%d %d", es[0].MTime, es[1].MTime)
	}
}

// A file with more chunks than one entry can name is skipped; a file part
// that large fails.
func TestFileTooLarge(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	r.fileChunks = 3
	sum := mustBackup(t, r, Part{Name: "sites", Tar: tarOf(
		file{name: "sites/big", body: big("big", 3*testChunk+1)},
		file{name: "sites/ok", body: big("ok", 3*testChunk)},
	)})
	if sum.Files != 1 || sum.Skipped != 1 || sum.SkippedFirst[0] != (SkippedEntry{"sites/big", "the file is too large"}) {
		t.Fatalf("%+v", sum)
	}
	if _, err := r.Backup(ctx, []Part{{Name: "ownpanel.db", File: fileOf(big("db", 3*testChunk+1))}}, BackupOptions{}); err == nil {
		t.Fatal("too large a file part accepted")
	}
}

// Entries in tree order go straight into pages: nothing is read back. Out
// of order, the pages so far are read back and the part is sorted, and it
// ends up with the same pages.
func TestStreamingPages(t *testing.T) {
	base, _ := newStore(t)
	store := &hookStore{Store: base}
	r, clock := testRepo(t, store, Options{})
	var files []file
	for i := range 300 {
		files = append(files, file{name: fmt.Sprintf("mail/messages/%03d.eml", i), body: fmt.Sprint(i)})
	}
	var reads atomic.Int64
	store.set(&store.get, func(name string) {
		if strings.HasPrefix(name, "objects/") {
			reads.Add(1)
		}
	})
	shuffled := slices.Clone(files)
	shuffled[250], shuffled[290] = shuffled[290], shuffled[250]
	unsorted := mustBackup(t, r, Part{Name: "mail", Tar: tarOf(shuffled...)})
	if reads.Load() == 0 {
		t.Fatal("an unsorted part was not read back")
	}
	reads.Store(0)
	clock.add(time.Hour)
	sorted := mustBackup(t, r, Part{Name: "mail", Tar: tarOf(files...)})
	if reads.Load() != 0 {
		t.Fatalf("%d objects read for a part in tree order", reads.Load())
	}
	s1, _ := r.Snapshot(ctx, unsorted.SnapshotID)
	s2, _ := r.Snapshot(ctx, sorted.SnapshotID)
	if len(s1.m.Parts[0].Pages) < 10 || !slices.Equal(s1.m.Parts[0].Pages, s2.m.Parts[0].Pages) || sorted.NewObjects != 0 {
		t.Fatalf("pages differ: %v %v, %+v", s1.m.Parts[0].Pages, s2.m.Parts[0].Pages, sorted)
	}
	if res, err := r.Check(ctx, CheckOptions{ReadData: true}); err != nil {
		t.Fatalf("%+v %v", res, err)
	}
	// An empty part has no pages ([] in the manifest).
	clock.add(time.Hour)
	empty := mustBackup(t, r, Part{Name: "mail-tls", Tar: tarOf()})
	if s, _ := r.Snapshot(ctx, empty.SnapshotID); s.m.Parts[0].Pages == nil || len(s.m.Parts[0].Pages) != 0 {
		t.Fatalf("%#v", s.m.Parts[0])
	}
}

// A restore that selects nothing fails instead of restoring nothing: Strip
// naming a link, a file or nothing at all, a Filter without a match.
func TestRestoreSelectsNothing(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	sum := mustBackup(t, r, serverParts("db", "x")...)
	for name, o := range map[string]RestoreOptions{
		"strip a link":    {Strip: "sites/blog/current"},
		"strip a file":    {Strip: "sites/blog/releases/r1/index.html"},
		"strip a missing": {Strip: "sites/nope"},
		"no match":        {Filter: Under("sites/nope")},
	} {
		if _, err := r.RestoreTar(ctx, sum.SnapshotID, io.Discard, o); !errors.Is(err, ErrNothingSelected) {
			t.Errorf("%s: tar: %v", name, err)
		}
		root, _ := os.OpenRoot(t.TempDir())
		if _, err := r.RestoreFiles(ctx, sum.SnapshotID, root, o); !errors.Is(err, ErrNothingSelected) {
			t.Errorf("%s: files: %v", name, err)
		}
		root.Close()
	}
	if _, err := r.RestoreTar(ctx, sum.SnapshotID, io.Discard, RestoreOptions{Strip: "sites/blog/current"}); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Fatalf("%v", err)
	}
}

// A kept snapshot that cannot be read stops Prune, which says how to go
// on: Forget removes that one snapshot.
func TestForget(t *testing.T) {
	store, dir := newStore(t)
	r, clock := testRepo(t, store, Options{})
	first := mustBackup(t, r, serverParts("db", "x")...)
	clock.add(time.Hour)
	second := mustBackup(t, r, serverParts("db", "y")...)
	writeFile(t, filepath.Join(dir, "snapshots", first.SnapshotID), []byte("damaged"))
	_, err := r.Prune(ctx, Policy{Last: 2}, PruneOptions{})
	if !errors.Is(err, ErrFormat) || !strings.Contains(err.Error(), first.SnapshotID) || !strings.Contains(err.Error(), "forget it") {
		t.Fatalf("prune: %v", err)
	}
	if err := r.Forget(ctx, "../config"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Fatal(err)
	}
	if err := r.Forget(ctx, "20200101T000000Z-0000000000000000"); !errors.Is(err, ErrSnapshotNotFound) {
		t.Fatal(err)
	}
	// It takes the lock.
	_, held, err := r.lock(ctx, lockOpBackup)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Forget(ctx, first.SnapshotID); !errors.Is(err, ErrLocked) {
		t.Fatalf("forget during a backup: %v", err)
	}
	held.unlock()
	if err := r.Forget(ctx, first.SnapshotID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Prune(ctx, Policy{Last: 2}, PruneOptions{}); err != nil {
		t.Fatal(err)
	}
	if res, err := r.Check(ctx, CheckOptions{ReadData: true}); err != nil || res.Snapshots != 1 || res.Unused != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	restoreTar(t, r, second.SnapshotID, RestoreOptions{})
}

// hookBatchStore is a store that deletes in batches and calls batch first.
type hookBatchStore struct {
	depot.Store
	batch func(names []string)
}

func (b *hookBatchStore) DeleteMany(ctx context.Context, names []string) error {
	b.batch(names)
	for _, n := range names {
		if err := b.Store.Delete(ctx, n); err != nil && !errors.Is(err, depot.ErrNotFound) {
			return err
		}
	}
	return nil
}

// Prune asks its own clock before every delete (one by one) and every
// batch whether the lock may have been called stale meanwhile, not only
// every lockCheckEvery: here the lock expires after 15 s.
func TestPruneChecksExpiryBeforeEachDelete(t *testing.T) {
	setup := func(t *testing.T, store depot.Store) (*Repo, *fakeClock) {
		r, clock := testRepo(t, store, Options{})
		r.lockStale, r.lockRefresh = 20*time.Second, 5*time.Second
		var files []file
		for i := range 20 {
			files = append(files, file{name: fmt.Sprintf("sites/f%02d", i), body: big(fmt.Sprint(i), 100)})
		}
		mustBackup(t, r, Part{Name: "sites", Tar: tarOf(files...)})
		clock.add(time.Hour)
		mustBackup(t, r, Part{Name: "sites", Tar: tarOf(file{name: "sites/x", body: "x"})})
		return r, clock
	}
	t.Run("one by one", func(t *testing.T) {
		base, _ := newStore(t)
		store := &hookStore{Store: base}
		r, clock := setup(t, store)
		deletes := 0
		store.set(&store.del, func(name string) {
			if strings.HasPrefix(name, "locks/") {
				return
			}
			deletes++
			if deletes == 1 {
				clock.add(16 * time.Second) // paused right after the first delete
			}
		})
		if _, err := r.Prune(ctx, Policy{Last: 1}, PruneOptions{}); !errors.Is(err, errLockLost) {
			t.Fatalf("prune: %v", err)
		}
		if deletes != 1 {
			t.Fatalf("%d deletes after the lock expired", deletes)
		}
	})
	t.Run("batches", func(t *testing.T) {
		base, _ := newStore(t)
		var r *Repo
		var clock *fakeClock
		batches := 0
		store := &hookBatchStore{Store: base, batch: func([]string) {
			batches++
			if batches == 1 {
				clock.add(16 * time.Second)
			}
		}}
		r, clock = setup(t, store)
		r.pruneBatch = 2
		if _, err := r.Prune(ctx, Policy{Last: 1}, PruneOptions{}); !errors.Is(err, errLockLost) {
			t.Fatalf("prune: %v", err)
		}
		if batches != 1 {
			t.Fatalf("%d batches", batches)
		}
	})
}
