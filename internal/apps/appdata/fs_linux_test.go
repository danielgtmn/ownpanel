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
	if err := Pack(&b, files, "acme", 0); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(names(t, b.Bytes()), ",")
	for _, want := range []string{"app-data/acme/,", "app-data/acme/db/app.sqlite,", "app-data/acme/hard,", "app-data/acme/pipe (skipped)",
		"app-data/acme/to-secret -> " + filepath.Join(outside, "secret"), "app-data/acme/relative -> db/app.sqlite", "app-data/acme.owners"} {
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
	if _, err := Check(bytes.NewReader(b.Bytes()), tw, "acme", "acme", true); err != nil {
		t.Fatal(err)
	}
	tw.Close()

	dest := t.TempDir()
	st, err := Unpack(bytes.NewReader(checked.Bytes()), filepath.Join(dest, "restore"), "acme", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Skipped != 1 {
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
	p := &packer{tw: tar.NewWriter(&b), app: "acme"}
	fd, _ := syscall.Open(files, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
	defer syscall.Close(fd)
	var st unix.Stat_t
	unix.Lstat(filepath.Join(files, "d"), &st)
	// Swap it after it was looked at.
	os.Remove(filepath.Join(files, "d"))
	os.Symlink(outside, filepath.Join(files, "d"))
	if err := p.dir(fd, "d", "d", &st); err != nil {
		t.Fatal(err)
	}
	p.tw.Close()
	if got := strings.Join(names(t, b.Bytes()), ","); got != "app-data/acme/d (skipped)" {
		t.Errorf("got %s", got)
	}
}

// A stream cannot make Unpack write below a link or outside its folder.
func TestUnpackStaysInside(t *testing.T) {
	outside := t.TempDir()
	top := entry{name: "app-data/acme/", typ: tar.TypeDir}
	end := entry{name: "app-data/acme.owners", typ: tar.TypeReg}
	for name, entries := range map[string][]entry{
		"below a link":       {top, {name: "app-data/acme/l", typ: tar.TypeSymlink, link: outside}, {name: "app-data/acme/l/x", typ: tar.TypeReg, body: "x"}, end},
		"folder not made":    {top, {name: "app-data/acme/d/x", typ: tar.TypeReg, body: "x"}, end},
		"dotdot":             {top, {name: "app-data/acme/../x", typ: tar.TypeReg, body: "x"}, end},
		"twice":              {top, {name: "app-data/acme/x", typ: tar.TypeReg, body: "x"}, {name: "app-data/acme/x", typ: tar.TypeReg, body: "y"}, end},
		"file over a link":   {top, {name: "app-data/acme/l", typ: tar.TypeSymlink, link: filepath.Join(outside, "f")}, {name: "app-data/acme/l", typ: tar.TypeReg, body: "x"}, end},
		"device":             {top, {name: "app-data/acme/x", typ: tar.TypeBlock}, end},
		"hard link":          {top, {name: "app-data/acme/x", typ: tar.TypeLink, link: "/etc/passwd"}, end},
		"no end":             {top, {name: "app-data/acme/x", typ: tar.TypeReg, body: "x"}},
		"owner outside":      {top, {name: "app-data/acme.owners", typ: tar.TypeReg, body: "5 5 ../x\n"}},
		"other app":          {top, {name: "app-data/other/x", typ: tar.TypeReg, body: "x"}, end},
		"absolute":           {top, {name: "/etc/x", typ: tar.TypeReg, body: "x"}, end},
		"skipped not in dir": {top, {name: "app-data/acme/d/x", typ: tar.TypeReg, pax: map[string]string{PAXSkipped: "x"}}, {name: "app-data/acme/d/y", typ: tar.TypeReg}, end},
	} {
		dest := filepath.Join(t.TempDir(), "restore")
		if _, err := Unpack(bytes.NewReader(stream(t, entries...)), dest, "acme", 0, false); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if entries, _ := os.ReadDir(outside); len(entries) != 0 {
			t.Fatalf("%s: wrote outside: %v", name, entries)
		}
	}
	// The folder must be new.
	dest := t.TempDir()
	if _, err := Unpack(bytes.NewReader(stream(t, top, end)), dest, "acme", 0, false); err == nil {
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
