//go:build linux

package appdata

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
}

// What an app may leave in its folder comes back as it was, and nothing
// outside it is read or written: links are kept as links, pipes and
// sockets are reported.
func TestPackUnpackRoundTrip(t *testing.T) {
	outside := t.TempDir()
	write(t, filepath.Join(outside, "secret"), "not the app's")
	app := t.TempDir()
	files := filepath.Join(app, "files")
	write(t, filepath.Join(files, "db", "app.sqlite"), "data")
	write(t, filepath.Join(files, "uploads", "a b", "c.txt"), "upload")
	os.Symlink(filepath.Join(outside, "secret"), filepath.Join(files, "to-secret"))
	os.Symlink(outside, filepath.Join(files, "to-outside"))
	os.Symlink("db/app.sqlite", filepath.Join(files, "relative"))
	os.Link(filepath.Join(files, "db", "app.sqlite"), filepath.Join(files, "hard"))
	if err := syscall.Mkfifo(filepath.Join(files, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Chmod(filepath.Join(files, "db"), 0o750|os.ModeSticky)
	old := time.Unix(1600000000, 0)
	os.Chtimes(filepath.Join(files, "db", "app.sqlite"), old, old)

	var b bytes.Buffer
	if err := Pack(&b, files, "acme", 0, PackOptions{Key: "k1"}); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(names(t, b.Bytes()), ",")
	for _, want := range []string{"app-data/acme/,app-data/acme/files/,", "app-data/acme/files/db/app.sqlite,", "app-data/acme/files/hard (skipped: another name of a file already copied)",
		"app-data/acme/files/pipe (skipped: special file)", "app-data/acme/files/to-secret -> " + filepath.Join(outside, "secret"),
		"app-data/acme/files/relative -> db/app.sqlite", "app-data/acme/format-1,app-data/acme/key-k1,app-data/acme/owners"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if strings.Contains(got, "not the app's") || strings.Contains(b.String(), "not the app's") {
		t.Error("a link was followed")
	}
	// Through Check, as a backup takes it.
	var checked bytes.Buffer
	tw := tar.NewWriter(&checked)
	if _, err := Check(bytes.NewReader(b.Bytes()), tw, CheckOptions{From: "acme", To: "acme", KeepSkipped: true, Key: "k1"}); err != nil {
		t.Fatal(err)
	}
	tw.Close()

	dest := t.TempDir()
	st, err := Unpack(bytes.NewReader(checked.Bytes()), filepath.Join(dest, "restore"), "acme", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Skipped != 2 || st.Key != "k1" {
		t.Errorf("stats %+v", st)
	}
	r := filepath.Join(dest, "restore")
	if data, _ := os.ReadFile(filepath.Join(r, "uploads", "a b", "c.txt")); string(data) != "upload" {
		t.Errorf("upload %q", data)
	}
	if l, _ := os.Readlink(filepath.Join(r, "to-secret")); l != filepath.Join(outside, "secret") {
		t.Errorf("link %q", l)
	}
	fi, _ := os.Stat(filepath.Join(r, "db"))
	if fi.Mode().Perm() != 0o750 || fi.Mode()&os.ModeSticky == 0 {
		t.Errorf("mode %v", fi.Mode())
	}
	fi, _ = os.Stat(filepath.Join(r, "db", "app.sqlite"))
	if !fi.ModTime().Equal(old) || fi.Mode().Perm() != 0o640 {
		t.Errorf("file %v %v", fi.ModTime(), fi.Mode())
	}
	if _, err := os.Lstat(filepath.Join(r, "pipe")); err == nil {
		t.Error("the pipe came back")
	}

	// Swap: restore/ becomes files/.
	os.MkdirAll(filepath.Join(dest, "files"), 0o755)
	write(t, filepath.Join(dest, "files", "old"), "x")
	if err := Swap(dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "files", "old")); err == nil {
		t.Error("old data kept")
	}
	// The old folder goes afterwards (#147 review M2), not in the swap.
	if entries, _ := os.ReadDir(dest); len(entries) != 2 {
		t.Errorf("after the swap %v", entries)
	}
	if err := Clean(dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "files", "db", "app.sqlite")); err != nil {
		t.Error(err)
	}
	if entries, _ := os.ReadDir(dest); len(entries) != 1 {
		t.Errorf("left %v", entries)
	}
	if data, _ := os.ReadFile(filepath.Join(outside, "secret")); string(data) != "not the app's" {
		t.Error("outside changed")
	}
}

// A folder swapped for a link while it is read is reported, not followed.
func TestPackDoesNotFollowSwappedFolder(t *testing.T) {
	outside := t.TempDir()
	write(t, filepath.Join(outside, "secret"), "not the app's")
	files := t.TempDir()
	os.Mkdir(filepath.Join(files, "d"), 0o755)
	var b bytes.Buffer
	p := &packer{tw: tar.NewWriter(&b), app: "acme", seen: map[inode]bool{}}
	fd, _ := syscall.Open(files, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
	defer syscall.Close(fd)
	var st unix.Stat_t
	unix.Lstat(filepath.Join(files, "d"), &st)
	p.dev = st.Dev
	// Swap it after it was looked at.
	os.Remove(filepath.Join(files, "d"))
	os.Symlink(outside, filepath.Join(files, "d"))
	if err := p.dir(fd, "d", "d", &st); err != nil {
		t.Fatal(err)
	}
	p.tw.Close()
	if got := strings.Join(names(t, b.Bytes()), ","); got != "app-data/acme/files/d (skipped: changed while it was read)" {
		t.Errorf("got %s", got)
	}
}

// A stream cannot make Unpack write below a link or outside its folder.
func TestUnpackStaysInside(t *testing.T) {
	outside := t.TempDir()
	f := func(name string, typ byte, link, body string) entry {
		return entry{name: "app-data/acme/files/" + name, typ: typ, link: link, body: body}
	}
	for name, files := range map[string][]entry{
		"below a link":       {f("l", tar.TypeSymlink, outside, ""), f("l/x", tar.TypeReg, "", "x")},
		"folder not made":    {f("d/x", tar.TypeReg, "", "x")},
		"dotdot":             {f("../x", tar.TypeReg, "", "x")},
		"twice":              {f("x", tar.TypeReg, "", "x"), f("x", tar.TypeReg, "", "y")},
		"file over a link":   {f("l", tar.TypeSymlink, filepath.Join(outside, "f"), ""), f("l", tar.TypeReg, "", "x")},
		"device":             {f("x", tar.TypeBlock, "", "")},
		"hard link":          {f("x", tar.TypeLink, "/etc/passwd", "")},
		"skipped not in dir": {{name: "app-data/acme/files/d/x", typ: tar.TypeReg, pax: map[string]string{PAXSkipped: "x"}}, f("d/y", tar.TypeReg, "", "")},
	} {
		dest := filepath.Join(t.TempDir(), "restore")
		if _, err := Unpack(bytes.NewReader(stream(t, whole("acme", "", files...)...)), dest, "acme", 0, false); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if entries, _ := os.ReadDir(outside); len(entries) != 0 {
			t.Fatalf("%s: wrote outside: %v", name, entries)
		}
	}
	for name, all := range map[string][]entry{
		"no end":        append(head("acme"), entry{name: "app-data/acme/files/x", typ: tar.TypeReg, body: "x"}),
		"owner outside": append(head("acme"), tail("acme", "", "5 5 ../x\n")...),
		"other app":     whole("other", ""),
	} {
		if _, err := Unpack(bytes.NewReader(stream(t, all...)), filepath.Join(t.TempDir(), "restore"), "acme", 0, false); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The folder must be new.
	dest := t.TempDir()
	if _, err := Unpack(bytes.NewReader(stream(t, whole("acme", "")...)), dest, "acme", 0, false); err == nil {
		t.Error("unpacked into a folder that was there")
	}
}

// A swap cut off between its two renames is put right.
func TestRepair(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "restore", "x"), "restored")
	write(t, filepath.Join(dir, "old-1", "x"), "old")
	if err := Repair(dir, 0); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "files", "x")); string(data) != "restored" {
		t.Errorf("files: %q", data)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("left %v", entries)
	}
	// Only an old one: it comes back.
	dir = t.TempDir()
	write(t, filepath.Join(dir, "old-5", "x"), "old")
	if err := Repair(dir, 0); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "files", "x")); string(data) != "old" {
		t.Errorf("files: %q", data)
	}
	// Nothing: an empty folder.
	dir = t.TempDir()
	if err := Repair(dir, os.Getuid()); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "files")); err != nil || fi.Mode().Perm() != 0o777 {
		t.Errorf("files: %v %v", fi, err)
	}
	// In order: leftovers go, files stays.
	write(t, filepath.Join(dir, "files", "keep"), "k")
	write(t, filepath.Join(dir, "restore", "y"), "y")
	if err := Repair(dir, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "files", "keep")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "restore")); err == nil {
		t.Error("restore left")
	}
}

// Drop takes only what swaps replaced, never a restore being written
// (#147 re-check M-a); RemoveRestore only that.
func TestDropLeavesARestoreAlone(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"files", "restore", "old-1", "old-2"} {
		if err := os.MkdirAll(filepath.Join(dir, d, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := Drop(dir); err != nil {
		t.Fatal(err)
	}
	ls := func() (out []string) {
		es, _ := os.ReadDir(dir)
		for _, e := range es {
			out = append(out, e.Name())
		}
		return out
	}
	if got := strings.Join(ls(), " "); got != "files restore" {
		t.Errorf("after Drop: %s", got)
	}
	if err := RemoveRestore(dir); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ls(), " "); got != "files" {
		t.Errorf("after RemoveRestore: %s", got)
	}
}

// Pack writes entries in the order Check requires and backup targets keep:
// "x" and what is in it before "x-y" and "x.y" ('/' sorts lowest).
func TestPackOrder(t *testing.T) {
	files := t.TempDir()
	for _, d := range []string{"x", "x/z", "x.y", "x-y/q"} {
		os.MkdirAll(filepath.Join(files, d), 0o755)
	}
	for _, f := range []string{"x/a", "x.y/b", "x-y/c", "x0"} {
		write(t, filepath.Join(files, f), f)
	}
	data, _ := pack(t, files, PackOptions{Key: "k"})
	all := names(t, data)
	for i := 1; i < len(all); i++ {
		if cmpPath(strings.TrimSuffix(all[i-1], "/"), strings.TrimSuffix(all[i], "/")) >= 0 {
			t.Errorf("%q before %q", all[i-1], all[i])
		}
	}
}

// A file withdrawn in the stream (it shrank while it was copied, filled up
// with zeros) stays withdrawn in a checked stream without the other
// reports, as `ownpaneld backup` writes it, and is not restored from it
// (#147 re-check L-e).
func TestWithdrawnFileStaysWithdrawn(t *testing.T) {
	entries := whole("acme", "",
		entry{name: "app-data/acme/files/db", typ: tar.TypeReg, body: "\x00\x00\x00"},
		entry{name: "app-data/acme/files/db", typ: tar.TypeReg, pax: map[string]string{PAXSkipped: SkipChanged}},
		entry{name: "app-data/acme/files/ok", typ: tar.TypeReg, body: "ok"},
		entry{name: "app-data/acme/files/pipe", typ: tar.TypeReg, pax: map[string]string{PAXSkipped: SkipSpecial}})
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	if _, err := Check(bytes.NewReader(stream(t, entries...)), tw, CheckOptions{From: "acme", To: "acme"}); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	got := strings.Join(names(t, archive.Bytes()), ",")
	if !strings.Contains(got, "files/db,app-data/acme/files/db (skipped") || strings.Contains(got, "pipe") {
		t.Errorf("archive: %s", got)
	}
	dir := filepath.Join(t.TempDir(), "restore")
	if _, err := Unpack(bytes.NewReader(archive.Bytes()), dir, "acme", 0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "db")); err == nil {
		t.Error("the withdrawn file was restored")
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "ok")); string(data) != "ok" {
		t.Errorf("ok: %q", data)
	}
}

// Unpack keeps only the chain of folders it is in (#147 re-check L-b):
// every folder still gets its mode and time, also those it left early,
// and an entry in a folder it left is refused.
func TestUnpackClosesFoldersItLeaves(t *testing.T) {
	mt := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	dir := func(name string, mode int64) entry {
		return entry{name: "app-data/acme/files/" + name + "/", typ: tar.TypeDir, mode: mode, mt: mt}
	}
	file := func(name string) entry {
		return entry{name: "app-data/acme/files/" + name, typ: tar.TypeReg, body: name}
	}
	entries := whole("acme", "", dir("a", 0o750), dir("a/b", 0o555), file("a/b/x"), file("a/y"), dir("a.c", 0o700), file("a.c/z"), dir("d", 0o711))
	out := filepath.Join(t.TempDir(), "restore")
	if _, err := Unpack(bytes.NewReader(stream(t, entries...)), out, "acme", 0, false); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{"a": 0o750, "a/b": 0o555, "a.c": 0o700, "d": 0o711} {
		fi, err := os.Lstat(filepath.Join(out, name))
		if err != nil || fi.Mode().Perm() != mode || !fi.ModTime().Equal(mt) {
			t.Errorf("%s: %v %v %v", name, fi.Mode(), fi.ModTime(), err)
		}
	}
	for _, f := range []string{"a/b/x", "a/y", "a.c/z"} {
		if data, _ := os.ReadFile(filepath.Join(out, f)); string(data) != f {
			t.Errorf("%s: %q", f, data)
		}
	}
	os.Chmod(filepath.Join(out, "a", "b"), 0o755)

	// Past Check (which refuses it already), into a folder it left.
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range []entry{dir("a", 0o755), dir("b", 0o755), file("a/x")} {
		tw.WriteHeader(&tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o755, Size: int64(len(e.body)), Format: tar.FormatPAX})
		tw.Write([]byte(e.body))
	}
	tw.Close()
	if _, err := unpackChecked(bytes.NewReader(b.Bytes()), filepath.Join(t.TempDir(), "r"), "acme", 0, false); err == nil || !strings.Contains(err.Error(), "does not hold before it") {
		t.Errorf("an entry in a folder left: %v", err)
	}
}
