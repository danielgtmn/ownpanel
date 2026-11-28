package repo

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtmn/depot/local"
	"github.com/danielgtmn/panzerschrank"
)

// testdata/v1 is a target written once by format version 1, with the
// recovery key 00 01 … 1f, chunks of 256 bytes and vectorParts. It must
// always open and restore to exactly the same content: if this test fails,
// backups that exist can no longer be restored. Never regenerate it.
const (
	vectorKey      = "AAAQE-AYEAU-DAOCA-JBIFQ-YDIOB-4IBCE-QTCQK-RMFYY-DENBW-HA5DY-PWGDI"
	vectorSnapshot = "20261128T030000Z-b358da6d19d49f8b"
)

var vectorObjects = []string{
	"objects/01/01b6bc5b1a8a043e8c2508e24e3b4e78e8736ca660c635cb4efa2243ab536886",
	"objects/90/908f884bd54079862107275b6f7d7b499a9e651d3be9bfef82f3b4d343772ff7",
	"objects/98/9816abceeef4b7112f4b61933bea1d7cb6f77353dcf306527b614d9da239fc47",
	"objects/c6/c6a89a1974ce4b7e9e39ba6bd61019551a74ac51d07e09c03d5290d961ec5877",
	"objects/c7/c7d05010c514bb6a13d6727592459210877e8ef02cae76f4def20a1cd3104404",
	"objects/e3/e3c9b733cb6060509c3599f29b58c7234403e6df421d9dc5732b1c76c418979a",
	"objects/fa/fa98ba77aa12f8ab331565454c90669ec4609d6a51000bfa57ca36a0a9ad2851",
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
	if snap.Host != "vector" || snap.Time.Nanosecond() != 123456789 || !slices.Equal(snap.Parts, []string{"ownpanel.db", "sites", "mail"}) {
		t.Fatalf("snapshot %+v", snap)
	}
	var entries []string
	for e := range snap.Entries() {
		entries = append(entries, fmt.Sprintf("%s %v %d %s %s", e.Path, e.Mode, e.Size, e.ModTime.UTC().Format("2006-01-02T15:04:05.000Z"), e.Link))
	}
	wantEntries := []string{
		"mail/messages/" + storageID + "/1.eml -rw------- 30 2026-01-02T03:04:05.000Z ",
		"ownpanel.db -rw------- 38 2026-11-28T03:00:00.123Z ",
		"sites drwxr-xr-x 0 2026-01-02T03:04:05.000Z ",
		"sites/blog/current Lrw-r--r-- 0 2026-01-02T03:04:05.000Z releases/r1",
		"sites/blog/releases/r1/index.html -rw-r--r-- 600 2026-01-02T03:04:05.000Z ",
		"sites/blog/releases/r1/noise.bin -rw-r--r-- 300 2026-01-02T03:04:05.000Z ",
	}
	if !slices.Equal(entries, wantEntries) {
		t.Fatalf("entries\n%s\nwant\n%s", strings.Join(entries, "\n"), strings.Join(wantEntries, "\n"))
	}

	got := restoreTar(t, r, vectorSnapshot, RestoreOptions{})
	var want = map[string]string{}
	for _, p := range vectorParts() {
		if p.File != nil {
			var b strings.Builder
			p.File(&b)
			want[p.Name] = b.String()
			continue
		}
	}
	want["sites/"] = "<dir>"
	want["sites/blog/current"] = "-> releases/r1"
	want["sites/blog/releases/r1/index.html"] = strings.Repeat("<p>compressible</p>\n", 30)
	want["sites/blog/releases/r1/noise.bin"] = big("noise", 300)
	want["mail/messages/"+storageID+"/1.eml"] = "Subject: pinned\r\n\r\nformat v1\r\n"
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("restored\n%q\nwant\n%q", got, want)
	}
	if _, err := r.Check(ctx, CheckOptions{ReadData: true}); err != nil {
		t.Fatal(err)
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
}
