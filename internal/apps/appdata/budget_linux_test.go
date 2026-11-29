//go:build linux

package appdata

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// pack packs files and checks the stream as a backup would; it fails the
// test when either fails.
func pack(t *testing.T, files string, o PackOptions) ([]byte, Stats) {
	t.Helper()
	var b bytes.Buffer
	if err := Pack(&b, files, "acme", 0, o); err != nil {
		t.Fatalf("pack: %v", err)
	}
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	st, err := Check(bytes.NewReader(b.Bytes()), tw, CheckOptions{From: "acme", To: "acme", KeepSkipped: true, Key: o.Key})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	return b.Bytes(), st
}

// What an app can place to make a copy huge or failing is left out and
// reported instead (#147 review H1).
func TestPackStaysWithinItsBudgets(t *testing.T) {
	files := t.TempDir()
	write(t, filepath.Join(files, "real"), strings.Repeat("x", 1000))
	// 200 names of one file: copied once.
	for i := range 200 {
		if err := os.Link(filepath.Join(files, "real"), filepath.Join(files, "link"+strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	// A sparse file of 64 GB holds almost nothing.
	f, err := os.Create(filepath.Join(files, "sparse"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(64 << 30); err != nil {
		t.Fatal(err)
	}
	f.Close()
	data, st := pack(t, files, PackOptions{})
	if len(data) > 1<<20 {
		t.Fatalf("the copy is %d bytes", len(data))
	}
	got := strings.Join(names(t, data), "\n")
	if strings.Count(got, "(skipped: another name of a file already copied)") != 200 || !strings.Contains(got, "files/sparse (skipped: sparse file)") {
		t.Errorf("got %s", got)
	}
	if st.Files != 1 || st.Bytes != 1000 {
		t.Errorf("stats %+v", st)
	}

	// The byte budget.
	big := t.TempDir()
	for i := range 5 {
		write(t, filepath.Join(big, "f"+strconv.Itoa(i)), strings.Repeat("y", 4096))
	}
	data, st = pack(t, big, PackOptions{MaxBytes: 3 * 4096})
	if st.Files != 3 || strings.Count(strings.Join(names(t, data), "\n"), "beyond the size of the copy") != 2 {
		t.Errorf("byte budget: %+v %v", st, names(t, data))
	}

	// The entry budget: the rest is left out as a whole, said in the
	// marker, and the stream is complete.
	// A folder whose names do not fit ends the walk there.
	many := t.TempDir()
	for i := range 3 {
		write(t, filepath.Join(many, "f"+strconv.Itoa(i)), "z")
	}
	os.Mkdir(filepath.Join(many, "z"), 0o755)
	for i := range 20 {
		write(t, filepath.Join(many, "z", "f"+strconv.Itoa(i)), "z")
	}
	_, st = pack(t, many, PackOptions{MaxEntries: 10, Key: "k"})
	if st.Files != 3 || !strings.Contains(st.Incomplete, "entries beyond the budget") {
		t.Errorf("entry budget: %+v", st)
	}
}

func TestPackCrowdedFolderReportsAndOwners(t *testing.T) {
	oldNames, oldReports, oldOwners := MaxDirNames, MaxReports, MaxOwnersBytes
	t.Cleanup(func() { MaxDirNames, MaxReports, MaxOwnersBytes = oldNames, oldReports, oldOwners })
	MaxDirNames, MaxReports = 13, 3

	files := t.TempDir()
	os.Mkdir(filepath.Join(files, "crowded"), 0o755)
	for i := range 14 {
		write(t, filepath.Join(files, "crowded", strconv.Itoa(i)), "c")
	}
	for i := range 6 {
		if err := os.Symlink("x", filepath.Join(files, "l"+strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
		os.Link(filepath.Join(files, "crowded", "0"), filepath.Join(files, "h"+strconv.Itoa(i)))
	}
	data, st := pack(t, files, PackOptions{})
	got := strings.Join(names(t, data), "\n")
	if !strings.Contains(got, "files/crowded (skipped: folder with too many entries)") {
		t.Errorf("got %s", got)
	}
	// Reports beyond MaxReports are counted, not written.
	if st.Skipped != 3 || !strings.Contains(st.Incomplete, "more entries left out") {
		t.Errorf("reports: %+v", st)
	}

	// The owners file stops at its size; the rest is counted.
	MaxDirNames, MaxReports, MaxOwnersBytes = oldNames, oldReports, 20
	owned := t.TempDir()
	for i := range 5 {
		write(t, filepath.Join(owned, "o"+strconv.Itoa(i)), "o")
	}
	// Owned by someone else than the app's root: every entry needs a line
	// (as an ordinary user, the base makes every owner "another").
	var b bytes.Buffer
	if err := Pack(&b, owned, "acme", os.Getuid()-7, PackOptions{}); err != nil {
		t.Fatal(err)
	}
	st, err := Check(bytes.NewReader(b.Bytes()), tar.NewWriter(&bytes.Buffer{}), CheckOptions{From: "acme", To: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.Incomplete, "owners of") {
		t.Errorf("owners: %+v", st)
	}
}

// Names read count against the budget whether they are copied or not: a
// chain of folders, each with many names of one hard-linked file, ends the
// walk instead of having Pack hold every level's names (#147 re-check M-b).
func TestPackChargesTheNamesItReads(t *testing.T) {
	files := t.TempDir()
	write(t, filepath.Join(files, "real"), "r")
	dir := files
	for level := range 3 {
		dir = filepath.Join(dir, "a"+strconv.Itoa(level))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for i := range 400 {
			if err := os.Link(filepath.Join(files, "real"), filepath.Join(dir, "l"+strconv.Itoa(i))); err != nil {
				t.Fatal(err)
			}
		}
	}
	var b bytes.Buffer
	p, err := packWith(&b, files, "acme", 0, PackOptions{MaxEntries: 500})
	if err != nil {
		t.Fatal(err)
	}
	if p.read > 500 || !p.cut {
		t.Errorf("read %d names (cut %v)", p.read, p.cut)
	}
	st, err := Check(bytes.NewReader(b.Bytes()), tar.NewWriter(&bytes.Buffer{}), CheckOptions{From: "acme", To: "acme", KeepSkipped: true})
	if err != nil || !strings.Contains(st.Incomplete, "entries beyond the budget") {
		t.Errorf("%+v %v", st, err)
	}

	// The bytes of the names count too.
	old := MaxNameBytes
	t.Cleanup(func() { MaxNameBytes = old })
	MaxNameBytes = 1000
	b.Reset()
	p, err = packWith(&b, files, "acme", 0, PackOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if p.readBytes > 1000 || !p.cut {
		t.Errorf("read %d bytes of names (cut %v)", p.readBytes, p.cut)
	}
	if _, err := Check(bytes.NewReader(b.Bytes()), tar.NewWriter(&bytes.Buffer{}), CheckOptions{From: "acme", To: "acme", KeepSkipped: true}); err != nil {
		t.Error(err)
	}
}
