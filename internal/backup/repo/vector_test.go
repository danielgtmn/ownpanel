package repo

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/depot/local"
	"github.com/danielgtmn/panzerschrank"
)

// testdata/v1 is a target written once by format version 1, with the
// recovery key 00 01 … 1f, vectorTune and vectorParts, plus one lock. It must always open and restore to exactly the
// same content: if this test fails, backups that exist can no longer be
// restored. Never regenerate it.
const (
	vectorKey      = "AAAQE-AYEAU-DAOCA-JBIFQ-YDIOB-4IBCE-QTCQK-RMFYY-DENBW-HA5DY-PWGDI"
	vectorSnapshot = "20261128T030000Z-9c13ba4dfedc1793"
	vectorLock     = "0f0e0d0c0b0a09080706050403020100"
)

var vectorObjects = []string{
	"objects/03/0332f762ed31c2e1230c14505a69c54ca012fb1aba8960205fc4c2b7f0b22b00",
	"objects/30/309ac807ee770e431128dca64cf6f1267f8fe98d5ae38c9dcabfbb4e9da3fb2f",
	"objects/32/32cc54cf54c8fd4e20480e96736cc440b002dda450413ec364bb89d86f8fcc9f",
	"objects/46/46eeb9726e270479d20d0d82146baa53d467284e98a4219ed79aadfbd8b6d0f1",
	"objects/4a/4a1ccd67b7b3004d0b92e619eb8468483e3f7b1af98bbec36af637cd6ce4cc51",
	"objects/80/80f9aca70a522f208076f1d3f87c2af84e38b6b6bfa4ae1f4c931090357733a2",
	"objects/a0/a0bbe15a7b783dbaa879514c61799c9b153f885900d016cb7abc7d924d2323cf",
	"objects/a4/a4b638d2272da5419b4016ed5931e2508683837bb5967ba9b32ead4566225a4e",
	"objects/ae/ae3df9e245383305b6923d5d6dfb58edef8b3dcf862a1fe8aec003acd33447cc",
	"objects/ba/ba093cb8192866aedd7accb75aaec01f764a26a9fe5a80550a25e6a21995f70c",
	"objects/ba/bad3c2b7b3ecf7c4bd5fc8a6728445f1c43ca7c3979efb1badd761d07c7210d9",
	"objects/d2/d287a44d2aafc08d3afff3d8eda1ef3bca7f0b89ef8cfce217be97146f5ee7c1",
	"objects/ee/ee80b0bb80256e6d6cce6ed770bda68fa12b9ab286bd3c479244172116debb60",
	"objects/ef/ef7aa51cb28a10a58b3d50e8175de0b4586e75059c88d669b1ea536cb3f4d7ef",
}

// vectorPages are the pages of each part, in order.
var vectorPages = map[string][]string{
	"ownpanel.db": {"bad3c2b7b3ecf7c4bd5fc8a6728445f1c43ca7c3979efb1badd761d07c7210d9"},
	"sites": {
		"d287a44d2aafc08d3afff3d8eda1ef3bca7f0b89ef8cfce217be97146f5ee7c1",
		"32cc54cf54c8fd4e20480e96736cc440b002dda450413ec364bb89d86f8fcc9f",
		"0332f762ed31c2e1230c14505a69c54ca012fb1aba8960205fc4c2b7f0b22b00",
	},
	"mail":     {"46eeb9726e270479d20d0d82146baa53d467284e98a4219ed79aadfbd8b6d0f1"},
	"mail-tls": {},
}

func TestKnownVector(t *testing.T) {
	key, err := ParseRecoveryKey(vectorKey)
	if err != nil {
		t.Fatal(err)
	}
	for i, b := range key.bytes() {
		if b != byte(i) {
			t.Fatalf("recovery key decodes to %x", key.bytes())
		}
	}
	if key.Reveal() != vectorKey {
		t.Fatalf("printed as %s", key.Reveal())
	}

	store, err := local.New("testdata/v1")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if got := blobs(t, store, "objects/"); !slices.Equal(got, vectorObjects) {
		t.Fatalf("objects %v", got)
	}
	r, err := Open(ctx, store, key, Options{})
	if err != nil {
		t.Fatal(err)
	}
	snaps, err := r.Snapshots(ctx)
	if err != nil || len(snaps) != 1 || snaps[0].ID != vectorSnapshot {
		t.Fatalf("%v %v", snaps, err)
	}
	snap, err := r.Snapshot(ctx, vectorSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Host != "vector" || !snap.Time.Equal(vectorTime) || !slices.Equal(snap.Parts, []string{"ownpanel.db", "sites", "mail", "mail-tls"}) ||
		snap.Files != 8 || snap.Dirs != 2 || snap.Links != 1 || snap.Bytes != 38+4+256+600+300+600+30 {
		t.Fatalf("snapshot %+v", snap)
	}
	for _, p := range snap.m.Parts {
		if !slices.Equal(p.Pages, vectorPages[p.Name]) {
			t.Fatalf("pages of %s: %v", p.Name, p.Pages)
		}
	}
	var entries []string
	for e, err := range snap.Entries(ctx) {
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, fmt.Sprintf("%s %v %d %s %s", e.Path, e.Mode, e.Size, e.ModTime.UTC().Format("2006-01-02T15:04:05.000Z"), e.Link))
	}
	wantEntries := []string{
		"ownpanel.db -rw------- 38 2026-11-28T03:00:00.123Z ",
		"sites drwxr-xr-x 0 2026-01-02T03:04:05.000Z ",
		"sites/blog/current Lrw-r--r-- 0 2026-01-02T03:04:05.000Z releases/r2",
		"sites/blog/releases/r1 drwxr-xr-x 0 2026-01-02T03:04:05.000Z ",
		"sites/blog/releases/r1/B\x81cher.pdf -rw-r--r-- 4 2026-01-02T03:04:05.000Z ",
		"sites/blog/releases/r1/empty -rw-r--r-- 0 2026-01-02T03:04:05.000Z ",
		"sites/blog/releases/r1/exact.bin -rw-r--r-- 256 2026-01-02T03:04:05.000Z ",
		"sites/blog/releases/r1/index.html -rw-r--r-- 600 2026-01-02T03:04:05.000Z ",
		"sites/blog/releases/r1/noise.bin -rw-r--r-- 300 2026-01-02T03:04:05.000Z ",
		"sites/blog/releases/r2/index.html -rw-r--r-- 600 2026-01-02T03:04:05.000Z ",
		"mail/messages/" + storageID + "/1.eml -rw------- 30 2026-01-02T03:04:05.000Z ",
	}
	if !slices.Equal(entries, wantEntries) {
		t.Fatalf("entries\n%s\nwant\n%s", strings.Join(entries, "\n"), strings.Join(wantEntries, "\n"))
	}

	// The chunks: an empty file has none, exact.bin exactly one, the two
	// copies of index.html share theirs.
	byPath := map[string]entry{}
	for _, e := range entriesOf(t, r, vectorSnapshot) {
		byPath[e.Path] = e
	}
	if len(byPath["sites/blog/releases/r1/empty"].Chunks) != 0 || len(byPath["sites/blog/releases/r1/exact.bin"].Chunks) != 1 ||
		len(byPath["sites/blog/releases/r1/index.html"].Chunks) != 3 ||
		!slices.Equal(byPath["sites/blog/releases/r1/index.html"].Chunks, byPath["sites/blog/releases/r2/index.html"].Chunks) {
		t.Fatalf("chunks %+v", byPath)
	}

	got := restoreTar(t, r, vectorSnapshot, RestoreOptions{})
	want := map[string]string{}
	var db strings.Builder
	vectorParts()[0].File(&db)
	page := strings.Repeat("<p>compressible</p>\n", 30)
	want["ownpanel.db"] = db.String()
	want["sites/"] = "<dir>"
	want["sites/blog/current"] = "-> releases/r2"
	want["sites/blog/releases/r1/"] = "<dir>"
	want["sites/blog/releases/r1/B\x81cher.pdf"] = "%PDF"
	want["sites/blog/releases/r1/empty"] = ""
	want["sites/blog/releases/r1/exact.bin"] = big("exact", 256)
	want["sites/blog/releases/r1/index.html"] = page
	want["sites/blog/releases/r1/noise.bin"] = big("noise", 300)
	want["sites/blog/releases/r2/index.html"] = page
	want["mail/messages/"+storageID+"/1.eml"] = "Subject: pinned\r\n\r\nformat v1\r\n"
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("restored\n%q\nwant\n%q", got, want)
	}
	if res, err := r.Check(ctx, CheckOptions{ReadData: true}); err != nil || res.Objects != int64(len(vectorObjects)) || res.Unused != 0 {
		t.Fatalf("%+v %v", res, err)
	}

	// Both kinds of objects are in the vector: stored plain and deflated.
	flags := map[byte]bool{}
	for _, name := range vectorObjects {
		sealed, _ := os.ReadFile(filepath.Join("testdata/v1", name))
		plain, err := r.box.Open(sealed, name)
		if err != nil {
			t.Fatal(err)
		}
		flags[plain[0]] = true
	}
	if !flags[flagPlain] || !flags[flagDeflate] {
		t.Fatalf("flags %v", flags)
	}

	// The lock opens and says who holds it.
	locks, err := r.Locks(ctx)
	if err != nil || len(locks) != 1 {
		t.Fatalf("locks %+v %v", locks, err)
	}
	l := locks[0]
	if l.ID != vectorLock || l.Unreadable || l.Host != "vector" || l.PID != 4242 || l.Op != "backup" ||
		!l.Time.Equal(time.Date(2026, 11, 28, 3, 0, 0, 123456789, time.UTC)) {
		t.Fatalf("lock %+v", l)
	}
	sealed, _ := os.ReadFile(filepath.Join("testdata/v1", "locks", vectorLock))
	plain, err := r.box.Open(sealed, "locks/"+vectorLock)
	if err != nil {
		t.Fatal(err)
	}
	var rec lockRecord
	if err := json.Unmarshal(plain, &rec); err != nil || rec.Install != "00112233445566778899aabbccddeeff" || rec.Boot != "6a3f0f8e-1c2d-4b5a-9e8f-7d6c5b4a3921" ||
		rec.PIDNS != "pid:[4026531836]" {
		t.Fatalf("lock record %s %v", plain, err)
	}
}

// The documented derivation, done here with the standard library and
// panzerschrank only, names the objects in the vector.
func TestKnownVectorDerivation(t *testing.T) {
	data, err := os.ReadFile("testdata/v1/config")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct{ Format, ID, Key string }
	if err := json.Unmarshal(data, &cfg); err != nil || cfg.Format != "ownpanel-backup" {
		t.Fatalf("%s %v", data, err)
	}
	recovery := make([]byte, 32)
	for i := range recovery {
		recovery[i] = byte(i)
	}
	rbox, _ := panzerschrank.New(recovery)
	sealed, _ := base64.StdEncoding.DecodeString(cfg.Key)
	dataKey, err := rbox.Open(sealed, "ownpanel-backup/v1/config/"+cfg.ID)
	if err != nil {
		t.Fatal(err)
	}
	nameKey, _ := hkdf.Key(sha256.New, dataKey, nil, "ownpanel-backup/v1/object-names", 32)
	m := hmac.New(sha256.New, nameKey)
	m.Write([]byte("Subject: pinned\r\n\r\nformat v1\r\n"))
	id := hex.EncodeToString(m.Sum(nil))
	if !slices.Contains(vectorObjects, "objects/"+id[:2]+"/"+id) {
		t.Fatalf("message would be object %s", id)
	}
	sealKey, _ := hkdf.Key(sha256.New, dataKey, nil, "ownpanel-backup/v1/seal", 32)
	box, _ := panzerschrank.New(sealKey)
	name := "objects/" + id[:2] + "/" + id
	obj, _ := os.ReadFile(filepath.Join("testdata/v1", name))
	plain, err := box.Open(obj, name)
	if err != nil || string(plain) != "\x00Subject: pinned\r\n\r\nformat v1\r\n" {
		t.Fatalf("%q %v", plain, err)
	}

	// The manifest: gzip JSON naming the parts and their pages; a page:
	// an object holding {"entries":[…]}.
	sname := "snapshots/" + vectorSnapshot
	msealed, _ := os.ReadFile(filepath.Join("testdata/v1", sname))
	mplain, err := box.Open(msealed, sname)
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(mplain))
	if err != nil {
		t.Fatal(err)
	}
	mjson, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	// A part without entries lists no pages as [].
	if !bytes.Contains(mjson, []byte(`{"name":"mail-tls","files":0,"dirs":0,"links":0,"bytes":0,"pages":[]}`)) {
		t.Fatalf("manifest %s", mjson)
	}
	var man struct {
		Version   int    `json:"version"`
		ID        string `json:"id"`
		ChunkSize int    `json:"chunk_size"`
		Parts     []struct {
			Name  string   `json:"name"`
			Files int64    `json:"files"`
			Pages []string `json:"pages"`
		} `json:"parts"`
	}
	if err := json.Unmarshal(mjson, &man); err != nil || man.Version != 1 || man.ID != vectorSnapshot || man.ChunkSize != 256 ||
		len(man.Parts) != 4 || man.Parts[1].Name != "sites" || man.Parts[1].Files != 6 {
		t.Fatalf("manifest %+v %v", man, err)
	}
	pid := man.Parts[1].Pages[0]
	pname := "objects/" + pid[:2] + "/" + pid
	psealed, _ := os.ReadFile(filepath.Join("testdata/v1", pname))
	pplain, err := box.Open(psealed, pname)
	if err != nil {
		t.Fatal(err)
	}
	body := pplain[1:]
	if pplain[0] == 1 {
		body, err = io.ReadAll(flate.NewReader(bytes.NewReader(body)))
		if err != nil {
			t.Fatal(err)
		}
	}
	var pg struct {
		Entries []struct {
			Path, Type string
		} `json:"entries"`
	}
	if err := json.Unmarshal(body, &pg); err != nil || len(pg.Entries) == 0 || pg.Entries[0].Path != "sites" || pg.Entries[0].Type != "dir" {
		t.Fatalf("page %s %v", body, err)
	}
	pm := hmac.New(sha256.New, nameKey)
	pm.Write(body)
	if hex.EncodeToString(pm.Sum(nil)) != pid {
		t.Fatal("page id is not the keyed hash of its content")
	}

	// The name that is not UTF-8 is stored in base64, as path_b64.
	var pages []byte
	for _, pid := range man.Parts[1].Pages {
		pname := "objects/" + pid[:2] + "/" + pid
		psealed, _ := os.ReadFile(filepath.Join("testdata/v1", pname))
		pplain, err := box.Open(psealed, pname)
		if err != nil {
			t.Fatal(err)
		}
		body := pplain[1:]
		if pplain[0] == 1 {
			body, _ = io.ReadAll(flate.NewReader(bytes.NewReader(body)))
		}
		pages = append(pages, body...)
	}
	b64 := base64.StdEncoding.EncodeToString([]byte("sites/blog/releases/r1/B\x81cher.pdf"))
	if !bytes.Contains(pages, []byte(`{"path_b64":"`+b64+`","type":"file","mode":420,"mtime":1767323045000000000,"size":4,"chunks":["`)) {
		t.Fatalf("pages %s", pages)
	}
}

// The writer is pinned too: backing up the vector's parts again with the
// same settings gives the same pages and chunks, so nothing is new. This
// fails if how pages are cut or entries are encoded changes.
func TestKnownVectorWriter(t *testing.T) {
	dir := t.TempDir()
	err := filepath.WalkDir("testdata/v1", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel("testdata/v1", p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dir, rel), 0o755)
		}
		if strings.HasPrefix(rel, "locks"+string(filepath.Separator)) {
			return nil // the vector's lock would block the backup
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := local.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	key, _ := ParseRecoveryKey(vectorKey)
	r, err := Open(ctx, store, key, Options{Host: "vector"})
	if err != nil {
		t.Fatal(err)
	}
	vectorTune(r)
	sum, err := r.Backup(ctx, vectorParts(), BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.NewObjects != 0 || !slices.Equal(blobs(t, store, "objects/"), vectorObjects) {
		t.Fatalf("%+v", sum)
	}
	snap, err := r.Snapshot(ctx, sum.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range snap.m.Parts {
		if !slices.Equal(p.Pages, vectorPages[p.Name]) {
			t.Fatalf("pages of %s: %v", p.Name, p.Pages)
		}
	}
}
