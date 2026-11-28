package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// tarRecords reads a tar stream and returns each regular file's PAX
// records for the backup cache.
func tarRecords(t *testing.T, r io.Reader) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			out[hdr.Name] = map[string]string{
				repo.PAXChangeTime: hdr.PAXRecords[repo.PAXChangeTime],
				repo.PAXInode:      hdr.PAXRecords[repo.PAXInode],
				"mtime":            strconv.FormatInt(hdr.ModTime.UnixNano(), 10),
			}
		}
	}
}

// The streams for the offsite backup tell each file's change time and
// inode, and keep its time exact; the archive does not carry them.
func TestStreamsCarryFileIdentity(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "blog/releases/r1"), 0o755)
	f := filepath.Join(root, "blog/releases/r1/index.html")
	if err := os.WriteFile(f, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
	os.Chtimes(f, mtime, mtime)
	fi, _ := os.Stat(f)
	want := repo.IdentityRecords(fi)
	if want == nil {
		t.Skip("no change time and inode on this system")
	}

	var buf bytes.Buffer
	if err := WriteTree(&buf, root, "sites"); err != nil {
		t.Fatal(err)
	}
	got := tarRecords(t, &buf)["sites/blog/releases/r1/index.html"]
	if got[repo.PAXChangeTime] != want[repo.PAXChangeTime] || got[repo.PAXInode] != want[repo.PAXInode] || got["mtime"] != strconv.FormatInt(mtime.UnixNano(), 10) {
		t.Fatalf("tree: %v, want %v", got, want)
	}

	// Rewriting a file with the same size and time changes its change time.
	time.Sleep(10 * time.Millisecond)
	os.WriteFile(f, []byte("ho"), 0o644)
	os.Chtimes(f, mtime, mtime)
	buf.Reset()
	WriteTree(&buf, root, "sites")
	if again := tarRecords(t, &buf)["sites/blog/releases/r1/index.html"]; again[repo.PAXChangeTime] == got[repo.PAXChangeTime] {
		t.Fatal("change time did not change")
	}

	mail := t.TempDir()
	os.MkdirAll(filepath.Join(mail, "messages/x"), 0o700)
	os.WriteFile(filepath.Join(mail, "messages/x/1.eml"), []byte("m"), 0o600)
	buf.Reset()
	if err := WriteMail(&buf, mail); err != nil {
		t.Fatal(err)
	}
	if r := tarRecords(t, &buf)[MailDir+"/messages/x/1.eml"]; r[repo.PAXChangeTime] == "" || r[repo.PAXInode] == "" {
		t.Fatalf("mail: %v", r)
	}

	// The archive of `ownpaneld backup` stays plain.
	data := t.TempDir()
	st, err := store.Open(filepath.Join(data, DBFile))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	os.MkdirAll(filepath.Join(data, "sites"), 0o755)
	os.WriteFile(filepath.Join(data, "sites/a"), []byte("a"), 0o644)
	out := filepath.Join(t.TempDir(), "b.tar.gz")
	if err := CreateWithMail(data, out, func(w io.Writer) error { return WriteMail(w, mail) }); err != nil {
		t.Fatal(err)
	}
	af, _ := os.Open(out)
	defer af.Close()
	var gz *gzip.Reader
	gz, err = gzip.NewReader(af)
	if err != nil {
		t.Fatal(err)
	}
	for name, r := range tarRecords(t, gz) {
		if r[repo.PAXChangeTime] != "" || r[repo.PAXInode] != "" {
			t.Fatalf("%s in the archive carries %v", name, r)
		}
	}
}
