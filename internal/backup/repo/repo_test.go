package repo

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var ctx = context.Background()

const storageID = "0123456789abcdef0123456789abcdef"

// serverParts is a small server: a database, sites with a multi-chunk file
// and the current link, and mail.
func serverParts(db, extra string) []Part {
	return []Part{
		{Name: "ownpanel.db", File: fileOf(db)},
		{Name: "sites", Tar: tarOf(
			file{name: "sites", dir: true, mode: 0o755},
			file{name: "sites/blog", dir: true, mode: 0o755},
			file{name: "sites/blog/releases/r1/index.html", body: "<h1>hello</h1>"},
			file{name: "sites/blog/releases/r1/big.bin", body: big("big", 3*testChunk+100)},
			file{name: "sites/blog/releases/r1/empty", body: ""},
			file{name: "sites/blog/current", link: "releases/r1"},
		)},
		{Name: "mail", Tar: tarOf(
			file{name: "mail", dir: true, mode: 0o700},
			file{name: "mail/mail.db", body: "index", mod: time.Now()},
			file{name: "mail/messages/" + storageID + "/1.eml", body: "Subject: one\r\n\r\nbody\r\n", mode: 0o600},
			file{name: "mail/messages/" + storageID + "/2.eml", body: "Subject: two\r\n\r\n" + extra, mode: 0o600},
			file{name: "mail/messages/ffffffffffffffffffffffffffffffff/1.eml", body: "other mailbox", mode: 0o600},
		)},
	}
}

func TestRoundTrip(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{Host: "srv1"})
	db := big("db", 2*testChunk+5)
	sum := mustBackup(t, r, serverParts(db, "x")...)
	if sum.Files != 8 || sum.Links != 1 || sum.Dirs != 3 || sum.NewObjects == 0 {
		t.Fatalf("summary %+v", sum)
	}

	// Another process opens the target with the key.
	r2, err := Open(ctx, store, testKey, Options{})
	if err != nil {
		t.Fatal(err)
	}
	snaps, err := r2.Snapshots(ctx)
	if err != nil || len(snaps) != 1 || snaps[0].ID != sum.SnapshotID {
		t.Fatalf("snapshots %v %v", snaps, err)
	}
	snap, err := r2.Snapshot(ctx, sum.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Host != "srv1" || !slices.Equal(snap.Parts, []string{"ownpanel.db", "sites", "mail"}) || snap.Files != 8 {
		t.Fatalf("snapshot %+v", snap)
	}

	got := restoreTar(t, r2, sum.SnapshotID, RestoreOptions{})
	want := map[string]string{
		"ownpanel.db":                           db,
		"sites/":                                "<dir>",
		"sites/blog/":                           "<dir>",
		"sites/blog/current":                    "-> releases/r1",
		"sites/blog/releases/r1/index.html":     "<h1>hello</h1>",
		"sites/blog/releases/r1/big.bin":        big("big", 3*testChunk+100),
		"sites/blog/releases/r1/empty":          "",
		"mail/":                                 "<dir>",
		"mail/mail.db":                          "index",
		"mail/messages/" + storageID + "/1.eml": "Subject: one\r\n\r\nbody\r\n",
		"mail/messages/" + storageID + "/2.eml": "Subject: two\r\n\r\nx",
		"mail/messages/ffffffffffffffffffffffffffffffff/1.eml": "other mailbox",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("restored\n%v\nwant\n%v", got, want)
	}

	// As files below a root, with modes, times and the link.
	dest := t.TempDir()
	root, err := os.OpenRoot(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	rs, err := r2.RestoreFiles(ctx, sum.SnapshotID, root, RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rs.Files != 8 || rs.Links != 1 || rs.Dirs != 3 {
		t.Fatalf("restore summary %+v", rs)
	}
	b, _ := os.ReadFile(filepath.Join(dest, "sites/blog/releases/r1/big.bin"))
	if string(b) != big("big", 3*testChunk+100) {
		t.Fatal("big file differs")
	}
	fi, _ := os.Stat(filepath.Join(dest, "mail/messages", storageID, "1.eml"))
	if fi.Mode().Perm() != 0o600 || !fi.ModTime().Equal(oldTime) {
		t.Fatalf("mode %v time %v", fi.Mode(), fi.ModTime())
	}
	fi, _ = os.Stat(filepath.Join(dest, "mail"))
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("folder mode %v", fi.Mode())
	}
	if l, _ := os.Readlink(filepath.Join(dest, "sites/blog/current")); l != "releases/r1" {
		t.Fatalf("link %q", l)
	}
	// It never overwrites.
	if _, err := r2.RestoreFiles(ctx, sum.SnapshotID, root, RestoreOptions{}); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second restore: %v", err)
	}
}

// One mailbox or one site version, moved to where it belongs.
func TestRestorePart(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	sum := mustBackup(t, r, serverParts("db", "x")...)

	got := restoreTar(t, r, sum.SnapshotID, RestoreOptions{Filter: Under("mail/messages/" + storageID + "/"), Strip: "mail"})
	if len(got) != 2 || got["messages/"+storageID+"/1.eml"] == "" || got["messages/"+storageID+"/2.eml"] == "" {
		t.Fatalf("mailbox restore: %v", got)
	}

	dest := t.TempDir()
	root, _ := os.OpenRoot(dest)
	defer root.Close()
	rs, err := r.RestoreFiles(ctx, sum.SnapshotID, root, RestoreOptions{Filter: Under("sites/blog/releases/r1"), Strip: "sites/blog/releases"})
	if err != nil || rs.Files != 3 {
		t.Fatalf("%+v %v", rs, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "r1/index.html")); string(b) != "<h1>hello</h1>" {
		t.Fatalf("got %q", b)
	}
	if _, err := os.Lstat(filepath.Join(dest, "current")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("restored more than asked for")
	}
	// Under is segment-aware.
	if Under("sites/blog")("sites/blogger/x") || !Under("sites/blog/")("sites/blog") {
		t.Fatal("Under")
	}
}

// A second run of unchanged data uploads nothing but the manifest; the
// cache spares hashing; a changed file is found.
func TestDedupAndCache(t *testing.T) {
	store, _ := newStore(t)
	cache := t.TempDir()
	r, clock := testRepo(t, store, Options{CacheDir: cache})
	first := mustBackup(t, r, serverParts("db", "x")...)
	objects := len(blobs(t, store, "objects/"))
	if first.CachedFiles != 0 || int64(objects) != first.NewObjects {
		t.Fatalf("first %+v, %d objects", first, objects)
	}

	clock.add(time.Hour)
	second := mustBackup(t, r, serverParts("db", "x")...)
	if second.NewObjects != 0 || second.NewBytes != 0 || len(blobs(t, store, "objects/")) != objects {
		t.Fatalf("second run uploaded objects: %+v", second)
	}
	// Every file with an old time came from the cache: not the database
	// (File part) and not mail.db (changed just now).
	if second.CachedFiles != 5 {
		t.Fatalf("cached %d files", second.CachedFiles)
	}
	if second.Uploaded > 4096 {
		t.Fatalf("uploaded %d bytes for an unchanged backup", second.Uploaded)
	}

	// A changed message with a new size is read again.
	clock.add(time.Hour)
	third := mustBackup(t, r, serverParts("db", "changed")...)
	if third.NewObjects != 1 {
		t.Fatalf("third %+v", third)
	}
	got := restoreTar(t, r, third.SnapshotID, RestoreOptions{Filter: Under("mail/messages/" + storageID + "/2.eml")})
	if got["mail/messages/"+storageID+"/2.eml"] != "Subject: two\r\n\r\nchanged" {
		t.Fatalf("got %v", got)
	}
}

// A cache that names objects the target no longer has, belongs to another
// target, or was changed, is not trusted.
func TestCacheNeverMakesAWrongSnapshot(t *testing.T) {
	store, dir := newStore(t)
	cache := t.TempDir()
	r, clock := testRepo(t, store, Options{CacheDir: cache})
	first := mustBackup(t, r, serverParts("db", "x")...)

	// Objects gone from the target (pruned elsewhere, lost): the cache must
	// not point at them.
	snap, _ := r.Snapshot(ctx, first.SnapshotID)
	var msg *entry
	for i := range snap.m.Entries {
		if strings.HasSuffix(snap.m.Entries[i].Path, storageID+"/1.eml") {
			msg = &snap.m.Entries[i]
		}
	}
	os.Remove(objectPath(dir, msg.Chunks[0]))
	clock.add(time.Hour)
	second := mustBackup(t, r, serverParts("db", "x")...)
	if second.NewObjects != 1 {
		t.Fatalf("second %+v", second)
	}
	// The object was uploaded again, which also heals the first snapshot.
	if res, err := r.Check(ctx, CheckOptions{ReadData: true}); err != nil {
		t.Fatalf("check: %+v %v", res, err)
	}
	got := restoreTar(t, r, second.SnapshotID, RestoreOptions{Filter: Under("mail/messages/" + storageID + "/1.eml")})
	if len(got) != 1 {
		t.Fatalf("got %v", got)
	}

	// A changed cache file is ignored: everything is hashed again.
	files, _ := filepath.Glob(filepath.Join(cache, "*.cache"))
	if len(files) != 1 {
		t.Fatalf("cache files %v", files)
	}
	data, _ := os.ReadFile(files[0])
	data[len(data)/2] ^= 1
	writeFile(t, files[0], data)
	clock.add(time.Hour)
	if third := mustBackup(t, r, serverParts("db", "x")...); third.CachedFiles != 0 {
		t.Fatalf("used a damaged cache: %+v", third)
	}

	// The cache of one target is not used for another one.
	store2, _ := newStore(t)
	r2, _ := testRepo(t, store2, Options{CacheDir: cache})
	if s := mustBackup(t, r2, serverParts("db", "x")...); s.CachedFiles != 0 {
		t.Fatalf("used another target's cache: %+v", s)
	}
	if _, err := r2.Check(ctx, CheckOptions{ReadData: true}); err != nil {
		t.Fatal(err)
	}
}

// A backup that dies leaves no snapshot, only objects that prune removes.
func TestInterruptedBackup(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	boom := errors.New("boom")
	parts := serverParts("db", "x")
	parts = append(parts, Part{Name: "caddy", Tar: func(w io.Writer) error {
		tarOf(file{name: "caddy/cert.pem", body: big("cert", 2000)})(w)
		return boom
	}})
	if _, err := r.Backup(ctx, parts, BackupOptions{}); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	if s := blobs(t, store, "snapshots/"); len(s) != 0 {
		t.Fatalf("snapshot after a failed run: %v", s)
	}
	if l := blobs(t, store, "locks/"); len(l) != 0 {
		t.Fatalf("lock left: %v", l)
	}
	res, err := r.Check(ctx, CheckOptions{})
	if err != nil || res.Unused == 0 {
		t.Fatalf("%+v %v", res, err)
	}

	// The next run works and prune removes the leftovers.
	sum := mustBackup(t, r, serverParts("db", "x")...)
	ps, err := r.Prune(ctx, Policy{Last: 1}, PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ps.DeletedObjects == 0 || len(ps.Removed) != 0 {
		t.Fatalf("prune %+v", ps)
	}
	res, err = r.Check(ctx, CheckOptions{ReadData: true})
	if err != nil || res.Unused != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	restoreTar(t, r, sum.SnapshotID, RestoreOptions{})
}

// A cancelled context stops the backup without a snapshot.
func TestCancelledBackup(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	c, cancel := context.WithCancel(ctx)
	parts := []Part{{Name: "sites", Tar: func(w io.Writer) error {
		cancel()
		return tarOf(file{name: "sites/a", body: big("a", 10*testChunk)})(w)
	}}}
	if _, err := r.Backup(c, parts, BackupOptions{}); err == nil {
		t.Fatal("backup went on after cancel")
	}
	if s := blobs(t, store, "snapshots/"); len(s) != 0 {
		t.Fatalf("snapshot: %v", s)
	}
}

func TestPruneKeepsExactlyTheUsedObjects(t *testing.T) {
	store, _ := newStore(t)
	r, clock := testRepo(t, store, Options{})
	var ids []string
	for i := range 4 {
		sum := mustBackup(t, r,
			Part{Name: "sites", Tar: tarOf(
				file{name: "sites/shared", body: big("shared", 1500)},
				file{name: "sites/own", body: big(fmt.Sprint("own", i), 1500)},
			)})
		ids = append(ids, sum.SnapshotID)
		clock.add(24 * time.Hour)
	}
	before := blobs(t, store, "objects/")
	// shared: 2 chunks; own: 2 chunks per snapshot.
	if len(before) != 2+4*2 {
		t.Fatalf("%d objects", len(before))
	}
	ps, err := r.Prune(ctx, Policy{Last: 2}, PruneOptions{DryRun: true})
	if err != nil || ps.DeletedObjects != 4 || len(ps.Removed) != 2 {
		t.Fatalf("dry run %+v %v", ps, err)
	}
	if len(blobs(t, store, "objects/")) != len(before) || len(blobs(t, store, "snapshots/")) != 4 {
		t.Fatal("dry run deleted something")
	}
	ps, err = r.Prune(ctx, Policy{Last: 2}, PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ps.Kept) != 2 || ps.Kept[0].ID != ids[3] || ps.Kept[1].ID != ids[2] || ps.DeletedObjects != 4 {
		t.Fatalf("prune %+v", ps)
	}
	after := blobs(t, store, "objects/")
	used := map[string]bool{}
	for _, id := range ids[2:] {
		snap, err := r.Snapshot(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range snap.m.Entries {
			for _, c := range e.Chunks {
				used[objectName(c)] = true
			}
		}
		restoreTar(t, r, id, RestoreOptions{})
	}
	if len(after) != len(used) {
		t.Fatalf("%d objects left, %d used", len(after), len(used))
	}
	for _, n := range after {
		if !used[n] {
			t.Fatalf("unused object %s kept", n)
		}
	}
	if _, err := r.Check(ctx, CheckOptions{ReadData: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Prune(ctx, Policy{}, PruneOptions{}); err == nil {
		t.Fatal("a policy that keeps nothing was accepted")
	}
}

// Prune deletes nothing when a snapshot it keeps cannot be read.
func TestPruneStopsOnUnreadableSnapshot(t *testing.T) {
	store, dir := newStore(t)
	r, clock := testRepo(t, store, Options{})
	mustBackup(t, r, Part{Name: "sites", Tar: tarOf(file{name: "sites/a", body: "a"})})
	clock.add(time.Hour)
	s2 := mustBackup(t, r, Part{Name: "sites", Tar: tarOf(file{name: "sites/b", body: "b"})})
	writeFile(t, filepath.Join(dir, "snapshots", s2.SnapshotID), []byte("garbage"))
	before := blobs(t, store, "")
	if _, err := r.Prune(ctx, Policy{Last: 1}, PruneOptions{}); !errors.Is(err, ErrFormat) {
		t.Fatalf("got %v", err)
	}
	if after := blobs(t, store, ""); !slices.Equal(before, after) {
		t.Fatalf("deleted: %v → %v", before, after)
	}
}

func TestPolicyKeep(t *testing.T) {
	var snaps []SnapshotInfo
	start := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	// Two backups a day for 400 days.
	for d := range 400 {
		for h := range 2 {
			ts := start.AddDate(0, 0, d).Add(time.Duration(h) * 12 * time.Hour)
			snaps = append(snaps, SnapshotInfo{ID: ts.Format(snapshotTimeStyle) + "-0000000000000000", Time: ts})
		}
	}
	keep, remove := Policy{Daily: 7, Weekly: 4, Monthly: 6}.Keep(snaps)
	if len(keep)+len(remove) != len(snaps) {
		t.Fatal("lost snapshots")
	}
	var got []string
	for _, s := range keep {
		got = append(got, s.Time.Format("2006-01-02T15"))
	}
	// Newest of each of the last 7 days, of 4 ISO weeks, of 6 months.
	want := []string{
		"2027-02-04T15", "2027-02-03T15", "2027-02-02T15", "2027-02-01T15", "2027-01-31T15",
		"2027-01-30T15", "2027-01-29T15", "2027-01-24T15", "2027-01-17T15", "2026-12-31T15",
		"2026-11-30T15", "2026-10-31T15", "2026-09-30T15",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("kept\n%v\nwant\n%v", got, want)
	}
	keep, _ = Policy{Last: 3}.Keep(snaps)
	if len(keep) != 3 {
		t.Fatal(keep)
	}
}

func TestInitAndOpen(t *testing.T) {
	store, _ := newStore(t)
	if _, err := Open(ctx, store, testKey, Options{}); !errors.Is(err, ErrNoRepository) {
		t.Fatalf("open empty: %v", err)
	}
	r, _ := testRepo(t, store, Options{})
	if _, err := Init(ctx, store, NewRecoveryKey(), Options{}); !errors.Is(err, ErrExists) {
		t.Fatalf("init twice: %v", err)
	}
	other := NewRecoveryKey()
	_, err := Open(ctx, store, other, Options{})
	if !errors.Is(err, ErrWrongKey) {
		t.Fatalf("wrong key: %v", err)
	}
	if strings.Contains(err.Error(), other.Reveal()) || strings.Contains(err.Error(), testKey.Reveal()) {
		t.Fatal("key in error")
	}
	r2, err := Open(ctx, store, testKey, Options{})
	if err != nil || r2.ID() != r.ID() {
		t.Fatalf("%v %v", r2, err)
	}
	if _, err := Init(ctx, store, RecoveryKey{}, Options{}); err == nil {
		t.Fatal("zero key accepted")
	}
}

func TestRecoveryKey(t *testing.T) {
	k := NewRecoveryKey()
	s := k.Reveal()
	if len(s) != 55+10 || strings.Count(s, "-") != 10 {
		t.Fatalf("printed form %q", s)
	}
	p, err := ParseRecoveryKey(strings.ToLower(strings.ReplaceAll(s, "-", " ")))
	if err != nil || p != k {
		t.Fatalf("parse: %v", err)
	}
	// One mistyped character is caught.
	typo := []byte(s)
	if typo[3] == 'A' {
		typo[3] = 'B'
	} else {
		typo[3] = 'A'
	}
	if _, err := ParseRecoveryKey(string(typo)); !errors.Is(err, ErrRecoveryKeyFormat) {
		t.Fatalf("typo: %v", err)
	}
	if _, err := ParseRecoveryKey(s[:20]); !errors.Is(err, ErrRecoveryKeyFormat) {
		t.Fatalf("short: %v", err)
	}
	for _, out := range []string{fmt.Sprint(k), fmt.Sprintf("%v %+v %#v %s", k, k, k, k), fmt.Sprint(struct{ K RecoveryKey }{k})} {
		if strings.Contains(out, s[:10]) || strings.Contains(out, fmt.Sprint(k.k[0], " ", k.k[1])) {
			t.Fatalf("key leaked: %q", out)
		}
	}
}

// Objects that were changed, swapped or removed are found; a restore does
// not hand out wrong data.
func TestTamperedObjects(t *testing.T) {
	store, dir := newStore(t)
	r, _ := testRepo(t, store, Options{})
	sum := mustBackup(t, r, Part{Name: "sites", Tar: tarOf(
		file{name: "sites/a", body: big("a", 500)},
		file{name: "sites/b", body: big("b", 500)},
	)})
	snap, _ := r.Snapshot(ctx, sum.SnapshotID)
	a, b := snap.m.Entries[0].Chunks[0], snap.m.Entries[1].Chunks[0]

	// b's blob under a's name: does not open (the name is authenticated).
	orig, _ := os.ReadFile(objectPath(dir, a))
	bb, _ := os.ReadFile(objectPath(dir, b))
	writeFile(t, objectPath(dir, a), bb)
	var buf bytes.Buffer
	if _, err := r.RestoreTar(ctx, sum.SnapshotID, &buf, RestoreOptions{}); !errors.Is(err, ErrFormat) {
		t.Fatalf("swapped object: %v", err)
	}
	if res, err := r.Check(ctx, CheckOptions{}); err != nil {
		t.Fatalf("check without reading should pass: %+v %v", res, err)
	}
	if res, err := r.Check(ctx, CheckOptions{ReadData: true}); !errors.Is(err, ErrCheckFailed) || len(res.Problems) != 1 {
		t.Fatalf("check: %+v %v", res, err)
	}

	// One flipped bit.
	orig[len(orig)-1] ^= 1
	writeFile(t, objectPath(dir, a), orig)
	if _, err := r.RestoreTar(ctx, sum.SnapshotID, io.Discard, RestoreOptions{}); !errors.Is(err, ErrFormat) {
		t.Fatalf("flipped bit: %v", err)
	}

	// Missing.
	os.Remove(objectPath(dir, a))
	res, err := r.Check(ctx, CheckOptions{})
	if !errors.Is(err, ErrCheckFailed) || len(res.Problems) != 1 || !strings.Contains(res.Problems[0], "missing") {
		t.Fatalf("check: %+v %v", res, err)
	}

	// A manifest renamed to another snapshot's name does not open.
	clockOf(r).add(time.Hour)
	sum2 := mustBackup(t, r, Part{Name: "sites", Tar: tarOf(file{name: "sites/c", body: "c"})})
	m1, _ := os.ReadFile(filepath.Join(dir, "snapshots", sum.SnapshotID))
	writeFile(t, filepath.Join(dir, "snapshots", sum2.SnapshotID), m1)
	if _, err := r.Snapshot(ctx, sum2.SnapshotID); !errors.Is(err, ErrFormat) {
		t.Fatalf("renamed manifest: %v", err)
	}
}

// Streams from the data owners are untrusted: nothing outside the part,
// no special files, no duplicates.
func TestHostileStreams(t *testing.T) {
	cases := map[string][]Part{
		"dotdot":       {{Name: "mail", Tar: tarOf(file{name: "mail/../etc/passwd", body: "x"})}},
		"absolute":     {{Name: "mail", Tar: tarOf(file{name: "/mail/x", body: "x"})}},
		"other part":   {{Name: "mail", Tar: tarOf(file{name: "sites/x", body: "x"})}},
		"prefix only":  {{Name: "mail", Tar: tarOf(file{name: "mailbox/x", body: "x"})}},
		"duplicate":    {{Name: "mail", Tar: tarOf(file{name: "mail/x", body: "x"}, file{name: "mail//x", body: "y"})}},
		"bad utf8":     {{Name: "mail", Tar: tarOf(file{name: "mail/\xff", body: "x"})}},
		"hard link":    {{Name: "mail", Tar: hardLink}},
		"garbage":      {{Name: "mail", Tar: fileOf(strings.Repeat("x", 2000))}},
		"two parts":    {{Name: "mail", Tar: tarOf()}, {Name: "mail", Tar: tarOf()}},
		"bad name":     {{Name: "../x", Tar: tarOf()}},
		"no writer":    {{Name: "mail"}},
		"long trailer": {{Name: "mail", Tar: longTrailer}},
	}
	for name, parts := range cases {
		t.Run(name, func(t *testing.T) {
			store, _ := newStore(t)
			r, _ := testRepo(t, store, Options{})
			if _, err := r.Backup(ctx, parts, BackupOptions{}); err == nil {
				t.Fatal("accepted")
			}
			if s := blobs(t, store, "snapshots/"); len(s) != 0 {
				t.Fatal("snapshot written")
			}
		})
	}
}

func hardLink(w io.Writer) error {
	tw := tar.NewWriter(w)
	tw.WriteHeader(&tar.Header{Name: "mail/x", Typeflag: tar.TypeLink, Linkname: "mail/y"})
	return tw.Close()
}

func longTrailer(w io.Writer) error {
	if err := tarOf(file{name: "mail/x", body: "x"})(w); err != nil {
		return err
	}
	_, err := w.Write(make([]byte, maxTarTrailer+1024))
	return err
}

func TestManifestValidation(t *testing.T) {
	good := func() *manifest {
		return &manifest{Version: 1, ID: "x", Time: "2026-11-28T03:00:00Z", Host: "h", Parts: []string{"mail"}, ChunkSize: 4,
			Entries: []entry{
				{Path: "mail", Type: typeDir, Mode: 0o700},
				{Path: "mail/a", Type: typeFile, Mode: 0o600, Size: 5, Chunks: []string{strings.Repeat("a", 64), strings.Repeat("b", 64)}},
				{Path: "mail/l", Type: typeLink, Link: "a"},
			}}
	}
	if err := good().validate(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(m *manifest){
		"version":     func(m *manifest) { m.Version = 2 },
		"order":       func(m *manifest) { m.Entries[0], m.Entries[1] = m.Entries[1], m.Entries[0] },
		"dotdot":      func(m *manifest) { m.Entries[1].Path = "mail/../a" },
		"outside":     func(m *manifest) { m.Entries[2].Path = "other" },
		"setuid":      func(m *manifest) { m.Entries[1].Mode = 0o4755 },
		"chunk count": func(m *manifest) { m.Entries[1].Size = 9 },
		"chunk id":    func(m *manifest) { m.Entries[1].Chunks[0] = "../../config" },
		"type":        func(m *manifest) { m.Entries[0].Type = "fifo" },
		"empty link":  func(m *manifest) { m.Entries[2].Link = "" },
		"chunk size":  func(m *manifest) { m.ChunkSize = maxChunkSize + 1 },
		"no parts":    func(m *manifest) { m.Parts = nil },
		"host":        func(m *manifest) { m.Host = "a\nb" },
		"dup":         func(m *manifest) { m.Entries[2].Path = "mail/a" },
	}
	for name, f := range bad {
		m := good()
		f(m)
		if m.validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestProgress(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	var last BackupProgress
	calls := 0
	sum, err := r.Backup(ctx, serverParts("db", "x"), BackupOptions{Progress: func(p BackupProgress) { last = p; calls++ }})
	if err != nil {
		t.Fatal(err)
	}
	if calls != int(sum.Files) || last.Files != sum.Files || last.Bytes != sum.Bytes {
		t.Fatalf("%d calls, last %+v, sum %+v", calls, last, sum)
	}
	var rp RestoreProgress
	if _, err := r.RestoreTar(ctx, sum.SnapshotID, io.Discard, RestoreOptions{Progress: func(p RestoreProgress) { rp = p }}); err != nil {
		t.Fatal(err)
	}
	if rp.Files != sum.Files || rp.Bytes != sum.Bytes {
		t.Fatalf("restore progress %+v", rp)
	}
}
