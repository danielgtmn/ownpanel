package backup

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/danielgtmn/depot/local"
	"github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// streamEntry is one header of a stream: its name, what it holds and,
// for a report, why the entry was left out.
type streamEntry struct {
	name, body, skipped string
	typ                 byte
}

func readStream(t *testing.T, data []byte) []streamEntry {
	t.Helper()
	var out []streamEntry
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out = append(out, streamEntry{name: hdr.Name, body: string(b), skipped: hdr.PAXRecords[repo.PAXSkipped], typ: hdr.Typeflag})
	}
}

// backupStream stores one part with the stream and returns the summary.
func backupStream(t *testing.T, name string, data []byte) repo.BackupSummary {
	t.Helper()
	st, err := local.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r, err := repo.Init(context.Background(), st, repo.NewRecoveryKey(), repo.Options{})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := r.Backup(context.Background(), []repo.Part{{Name: name, Tar: func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	}}}, repo.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

// WriteTree reports what it cannot copy instead of failing: a special
// file, a file or folder it may not read. An unreadable root fails.
func TestWriteTreeReportsWhatItCannotCopy(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o644)
	if err := syscall.Mkfifo(filepath.Join(root, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	asRoot := os.Geteuid() == 0
	if !asRoot {
		os.WriteFile(filepath.Join(root, "locked.txt"), []byte("secret"), 0o000)
		os.Mkdir(filepath.Join(root, "locked"), 0o000)
		t.Cleanup(func() { os.Chmod(filepath.Join(root, "locked"), 0o700) })
	}
	var buf bytes.Buffer
	if err := WriteTree(&buf, root, "sites"); err != nil {
		t.Fatal(err)
	}
	reports := map[string]string{}
	for _, e := range readStream(t, buf.Bytes()) {
		if e.skipped != "" {
			reports[e.name] = e.skipped
		}
	}
	want := map[string]string{"sites/fifo": skipSpecial}
	if !asRoot {
		want["sites/locked.txt"] = skipUnread
		want["sites/locked"] = skipUnread
	}
	if !maps(reports, want) {
		t.Fatalf("reports %v, want %v", reports, want)
	}
	sum := backupStream(t, "sites", buf.Bytes())
	if sum.Files != 1 || sum.Skipped != int64(len(want)) {
		t.Fatalf("%+v", sum)
	}

	if !asRoot {
		os.Chmod(root, 0o000)
		defer os.Chmod(root, 0o700)
		if err := WriteTree(io.Discard, root, "sites"); err == nil {
			t.Fatal("an unreadable root gave a stream")
		}
	}
}

func maps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// A file is opened without following a link and copied up to the size it
// had when opened; one that shrank is padded and withdrawn, one that is
// gone is reported.
func TestWriteRegular(t *testing.T) {
	dir := t.TempDir()
	write := func(f func(tw *tar.Writer) error) []byte {
		t.Helper()
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		if err := f(tw); err != nil {
			t.Fatal(err)
		}
		tw.Close()
		return buf.Bytes()
	}
	header := func(name string, then func()) func(fs.FileInfo) (*tar.Header, error) {
		return func(fi fs.FileInfo) (*tar.Header, error) {
			then()
			return &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: fi.Size(), Format: tar.FormatPAX}, nil
		}
	}

	// It grows after it was opened: only what it held then.
	grows := filepath.Join(dir, "grows")
	os.WriteFile(grows, []byte("1234"), 0o644)
	got := readStream(t, write(func(tw *tar.Writer) error {
		return writeRegular(tw, grows, "sites/grows", true, header("sites/grows", func() {
			f, _ := os.OpenFile(grows, os.O_APPEND|os.O_WRONLY, 0)
			f.WriteString("5678")
			f.Close()
		}))
	}))
	if len(got) != 1 || got[0].body != "1234" {
		t.Fatalf("%+v", got)
	}

	// It shrinks while it is copied: padded to the size announced, then
	// withdrawn, and not stored.
	shrinks := filepath.Join(dir, "shrinks")
	os.WriteFile(shrinks, []byte("12345678"), 0o644)
	data := write(func(tw *tar.Writer) error {
		if err := writeRegular(tw, shrinks, "sites/shrinks", true, header("sites/shrinks", func() { os.Truncate(shrinks, 2) })); err != nil {
			return err
		}
		return writeRegular(tw, grows, "sites/ok", true, header("sites/ok", func() {}))
	})
	got = readStream(t, data)
	if len(got) != 3 || got[0].body != "12\x00\x00\x00\x00\x00\x00" || got[1].name != "sites/shrinks" || got[1].skipped != skipChanged {
		t.Fatalf("%+v", got)
	}
	if sum := backupStream(t, "sites", data); sum.Files != 1 || sum.Skipped != 1 || sum.SkippedFirst[0].Path != "sites/shrinks" {
		t.Fatalf("%+v", sum)
	}
	// The archive has no reports: there it is an error.
	write(func(tw *tar.Writer) error {
		os.WriteFile(shrinks, []byte("12345678"), 0o644)
		if err := writeRegular(tw, shrinks, "sites/shrinks", false, header("sites/shrinks", func() { os.Truncate(shrinks, 2) })); err == nil {
			t.Error("a short file in the archive")
		}
		return nil
	})

	// Swapped for a link after the walk saw a file: the link is not
	// followed.
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("root only"), 0o600)
	swapped := filepath.Join(dir, "swapped")
	os.WriteFile(swapped, []byte("x"), 0o644)
	fi, _ := os.Lstat(swapped)
	os.Remove(swapped)
	os.Symlink(secret, swapped)
	got = readStream(t, write(func(tw *tar.Writer) error { return addEntry(tw, swapped, "sites/swapped", fi, true) }))
	if len(got) != 1 || got[0].skipped != skipChanged || strings.Contains(got[0].body, "root") {
		t.Fatalf("%+v", got)
	}

	// Gone after the walk saw it.
	gone := filepath.Join(dir, "gone")
	os.WriteFile(gone, []byte("x"), 0o644)
	fi, _ = os.Lstat(gone)
	os.Remove(gone)
	got = readStream(t, write(func(tw *tar.Writer) error { return addEntry(tw, gone, "sites/gone", fi, true) }))
	if len(got) != 1 || got[0].skipped != skipVanished {
		t.Fatalf("%+v", got)
	}
}

// cmpTree orders paths as the backup does: segment by segment ('/' lowest).
func cmpTree(a, b string) int {
	for i := 0; i < min(len(a), len(b)); i++ {
		x, y := a[i], b[i]
		switch {
		case x == y:
			continue
		case x == '/':
			return -1
		case y == '/':
			return 1
		}
		return cmp.Compare(x, y)
	}
	return cmp.Compare(len(a), len(b))
}

// WriteMail writes tree order, the index copy and the marker among the
// rest, so the backup keeps only one page in memory.
func TestWriteMailTreeOrder(t *testing.T) {
	mail := t.TempDir()
	st, err := store.Open(filepath.Join(mail, mailDB))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	for _, p := range []string{"attachments/x", "messages/a/1.eml", "messages/a-b/2.eml", "zzz/f", "mail.dc"} {
		os.MkdirAll(filepath.Dir(filepath.Join(mail, p)), 0o700)
		os.WriteFile(filepath.Join(mail, p), []byte(p), 0o600)
	}
	os.Symlink("x", filepath.Join(mail, "attachments", "link"))
	var buf bytes.Buffer
	if err := WriteMail(&buf, mail); err != nil {
		t.Fatal(err)
	}
	var names []string
	reports := 0
	for _, e := range readStream(t, buf.Bytes()) {
		if e.skipped != "" {
			reports++
			continue
		}
		names = append(names, strings.TrimSuffix(e.name, "/"))
	}
	if !slices.IsSortedFunc(names, cmpTree) || !slices.Contains(names, "mail/mail.db") || !slices.Contains(names, "mail/restored") || reports != 1 {
		t.Fatalf("names %v, %d reports", names, reports)
	}
	if sum := backupStream(t, "mail", buf.Bytes()); sum.Skipped != 1 || sum.SkippedFirst[0] != (repo.SkippedEntry{Path: "mail/attachments/link", Reason: skipSpecial}) {
		t.Fatalf("%+v", sum)
	}
}

// The archive of `ownpaneld backup` does not unpack reports as files.
func TestArchiveDropsReports(t *testing.T) {
	var tw bytes.Buffer
	w := tar.NewWriter(&tw)
	src := func(out io.Writer) error {
		mw := tar.NewWriter(out)
		mw.WriteHeader(&tar.Header{Name: "mail/", Typeflag: tar.TypeDir, Mode: 0o700})
		writeSkipped(mw, "mail/gone.eml", skipVanished)
		return mw.Close()
	}
	if err := embedMail(w, src); err != nil {
		t.Fatal(err)
	}
	w.Close()
	got := readStream(t, tw.Bytes())
	if len(got) != 1 || got[0].name != "mail/" {
		t.Fatalf("%+v", got)
	}
}

// The archive is strict: a mail file that could not be read, or one
// withdrawn after it was copied (padded with zeros), fails it instead of
// leaving the file out or keeping the padded copy.
func TestArchiveFailsOnUnreadOrWithdrawnMail(t *testing.T) {
	for name, write := range map[string]func(mw *tar.Writer){
		"unread": func(mw *tar.Writer) { writeSkipped(mw, "mail/locked.eml", skipUnread) },
		"withdrawn": func(mw *tar.Writer) {
			mw.WriteHeader(&tar.Header{Name: "mail/shrank.eml", Typeflag: tar.TypeReg, Mode: 0o600, Size: 4})
			mw.Write([]byte("ab\x00\x00"))
			writeSkipped(mw, "mail/shrank.eml", skipChanged)
		},
	} {
		var out bytes.Buffer
		w := tar.NewWriter(&out)
		src := func(o io.Writer) error {
			mw := tar.NewWriter(o)
			mw.WriteHeader(&tar.Header{Name: "mail/", Typeflag: tar.TypeDir, Mode: 0o700})
			write(mw)
			return mw.Close()
		}
		if err := embedMail(w, src); err == nil {
			t.Errorf("%s: archive accepted it", name)
		}
	}
}
