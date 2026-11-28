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
// recovery key 00 01 … 1f, chunks of 256 bytes, short pages and
// vectorParts, plus one lock. It must always open and restore to exactly the
// same content: if this test fails, backups that exist can no longer be
// restored. Never regenerate it.
const (
	vectorKey      = "AAAQE-AYEAU-DAOCA-JBIFQ-YDIOB-4IBCE-QTCQK-RMFYY-DENBW-HA5DY-PWGDI"
	vectorSnapshot = "20261128T030000Z-4c930cc522443207"
	vectorLock     = "0f0e0d0c0b0a09080706050403020100"
)

var vectorObjects = []string{
	"objects/04/04637c624a7b81a0c12e62eb370fd3b129b7163810b2054ad9ea0d338db69262",
	"objects/1e/1e5192a075517c7c9f5acb83d944da28834a64719fcb5ebea2a1435342b24d82",
	"objects/49/49b906b41b5d8258afe961ee45ff38cbd15bb0032787d2af745caeb27e560f2e",
	"objects/82/82027038b1278da6c2d29b3dda78240a56afb0a005d1d05dd3e860ecbc8b333c",
	"objects/8e/8e9998e530ce7e84ad63f492e5aa509023cf09fef7fa453d563b8b75b192fdaa",
	"objects/91/9116297eea6188bd4ceaad08cd0e72e8404c5b0589cc07450b423df5cd006154",
	"objects/a1/a1903bd82b225548c506e55c84f91aa81597f3a807601afb63d1fe798f9bd89b",
	"objects/a5/a54c2df01bb5b3ddebc5485000a44c385a5bc69b91f117a6e55d0a318ac9036b",
	"objects/b0/b0b1d83a5bf0673e88625746c6ac1949078b10f05f08674a742519e57cb5e8cf",
	"objects/b6/b65ef8339a263d3b9ad345f11687f9408ef6216b091347e1929815961afb031b",
	"objects/b9/b9f1f25a6711da456a6259be54907122b07e9be395c399d44dbeb57f986dff62",
	"objects/bf/bf5832c1f5e030acc04e1cf429530f2c66384bb7b28b7e7506ba73d25f5574bc",
	"objects/d0/d07bff7ff94c1c28a362513596ed882e345ca23bf6703612e8d3b831e35bd837",
	"objects/f3/f32caefb00a56ad52d58b8a68429868182860f67fd0d94e56a2c126757e8f391",
}

// vectorPages are the pages of each part, in order.
var vectorPages = map[string][]string{
	"ownpanel.db": {"04637c624a7b81a0c12e62eb370fd3b129b7163810b2054ad9ea0d338db69262"},
	"sites": {
		"b65ef8339a263d3b9ad345f11687f9408ef6216b091347e1929815961afb031b",
		"a1903bd82b225548c506e55c84f91aa81597f3a807601afb63d1fe798f9bd89b",
		"f32caefb00a56ad52d58b8a68429868182860f67fd0d94e56a2c126757e8f391",
		"49b906b41b5d8258afe961ee45ff38cbd15bb0032787d2af745caeb27e560f2e",
	},
	"mail": {"b9f1f25a6711da456a6259be54907122b07e9be395c399d44dbeb57f986dff62"},
}

func TestKnownVector(t *testing.T) {
	key, err := ParseRecoveryKey(vectorKey)
	if err != nil {
		t.Fatal(err)
	}
	for i, b := range key.k {
		if b != byte(i) {
			t.Fatalf("recovery key decodes to %x", key.k)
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
	if snap.Host != "vector" || snap.Time.Nanosecond() != 123456789 || !slices.Equal(snap.Parts, []string{"ownpanel.db", "sites", "mail"}) ||
		snap.Files != 7 || snap.Dirs != 2 || snap.Links != 1 || snap.Bytes != 38+600+300+256+600+30 {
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
	if err := json.Unmarshal(plain, &rec); err != nil || rec.Install != "00112233445566778899aabbccddeeff" || rec.Boot != "6a3f0f8e-1c2d-4b5a-9e8f-7d6c5b4a3921" {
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
	if err := json.NewDecoder(gz).Decode(&man); err != nil || man.Version != 1 || man.ID != vectorSnapshot || man.ChunkSize != 256 ||
		len(man.Parts) != 3 || man.Parts[1].Name != "sites" || man.Parts[1].Files != 5 {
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
}
