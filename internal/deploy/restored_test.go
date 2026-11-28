package deploy

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func plainTar(t *testing.T, entries ...entry) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		if e.typ == 0 {
			e.typ = tar.TypeReg
		}
		hdr := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Size: int64(len(e.body)), Linkname: e.link}
		if e.typ != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	tw.Close()
	return bytes.NewReader(buf.Bytes())
}

func TestAddRestored(t *testing.T) {
	m := &Manager{Base: t.TempDir()}
	live, err := m.Deploy(t.Context(), "a", archive(t, entry{name: "index.html", body: "live"}))
	if err != nil {
		t.Fatal(err)
	}
	// A single top-level folder is a folder of the site here: it stays.
	id, err := m.AddRestored(t.Context(), "a", plainTar(t,
		entry{name: "docs/", typ: tar.TypeDir},
		entry{name: "docs/index.html", body: "old"}), "20250101T000000.000Z-abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if id == "20250101T000000.000Z-abcdef" || id <= live {
		t.Fatalf("restored release got id %q; want a new one after %q", id, live)
	}
	if m.Current("a") != live {
		t.Fatal("a restored release went live by itself")
	}
	if !m.Pending("a", id) {
		t.Fatal("a restored release is not pending")
	}
	if got := m.RestoredFrom("a", id); got != "20250101T000000.000Z-abcdef" {
		t.Fatalf("RestoredFrom = %q", got)
	}
	if m.RestoredFrom("a", live) != "" {
		t.Fatal("an uploaded release reads as restored")
	}
	b, err := os.ReadFile(filepath.Join(m.ReleaseDir("a", id), "docs", "index.html"))
	if err != nil || string(b) != "old" {
		t.Fatalf("restored file: %q, %v", b, err)
	}
	if _, err := m.Rollback("a", id); err != nil {
		t.Fatal(err)
	}
	if got := served(t, m, "a", "docs/index.html"); got != "old" {
		t.Fatalf("served %q", got)
	}
	if m.Pending("a", id) {
		t.Fatal("still pending after it went live")
	}
	if m.RestoredFrom("a", id) == "" {
		t.Fatal("going live lost where the release came from")
	}
}

func TestAddRestoredRefusesUnsafeStreams(t *testing.T) {
	cases := map[string][]entry{
		"link":       {{name: "index.html", body: "x"}, {name: "evil", typ: tar.TypeSymlink, link: "/etc/passwd"}},
		"hard link":  {{name: "index.html", body: "x"}, {name: "evil", typ: tar.TypeLink, link: "index.html"}},
		"outside":    {{name: "../evil.html", body: "x"}},
		"absolute":   {{name: "/etc/evil", body: "x"}},
		"no files":   {{name: "empty/", typ: tar.TypeDir}},
		"backslash":  {{name: `a\b.html`, body: "x"}},
		"device":     {{name: "index.html", body: "x"}, {name: "null", typ: tar.TypeChar}},
		"duplicates": {{name: "index.html", body: "x"}, {name: "index.html", body: "y"}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			m := &Manager{Base: base}
			if _, err := m.AddRestored(t.Context(), "a", plainTar(t, entries...), "r1"); err == nil {
				t.Fatal("accepted")
			}
			if len(m.Releases("a")) != 0 {
				t.Fatal("left a release behind")
			}
			if _, err := os.Lstat(filepath.Join(base, "evil.html")); err == nil {
				t.Fatal("wrote outside the site")
			}
			if got := releasesDirEntries(t, m, "a"); len(got) != 0 {
				t.Fatalf("left %v behind", got)
			}
		})
	}
}

func TestAddRestoredLimits(t *testing.T) {
	old := MaxUnpackedBytes
	MaxUnpackedBytes = 1 << 10
	t.Cleanup(func() { MaxUnpackedBytes = old })
	m := &Manager{Base: t.TempDir()}
	_, err := m.AddRestored(t.Context(), "a", plainTar(t, entry{name: "big", body: string(make([]byte, 2<<10))}), "r1")
	if !errors.Is(err, ErrBadArchive) {
		t.Fatalf("err = %v; want a bad archive", err)
	}
	// An endless stream stops at the bound of a whole release.
	_, err = m.AddRestored(t.Context(), "a", io.LimitReader(zeros{}, maxTarStream()+1<<20), "r1")
	if !errors.Is(err, ErrBadArchive) {
		t.Fatalf("err = %v; want a bad archive", err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestAddRestoredRefusesBadOrigin(t *testing.T) {
	m := &Manager{Base: t.TempDir()}
	for _, from := range []string{"", "../x", ".hidden", "a/b", string(make([]byte, 101))} {
		if _, err := m.AddRestored(t.Context(), "a", plainTar(t, entry{name: "i.html", body: "x"}), from); err == nil {
			t.Errorf("accepted origin %q", from)
		}
	}
}

func TestRestoredMarkerRemovedWithRelease(t *testing.T) {
	m := &Manager{Base: t.TempDir()}
	id, err := m.AddRestored(t.Context(), "a", plainTar(t, entry{name: "i.html", body: "x"}), "r1")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < KeepReleases+2; i++ {
		if _, err := m.Deploy(t.Context(), "a", archive(t, entry{name: "i.html", body: "y"})); err != nil {
			t.Fatal(err)
		}
	}
	if m.HasRelease("a", id) {
		t.Fatal("the restored release was not pruned")
	}
	if _, err := os.Lstat(filepath.Join(m.restoredDir("a"), id)); err == nil {
		t.Fatal("its marker stayed")
	}
}

func TestReleaseTime(t *testing.T) {
	got := ReleaseTime("20250102T030405.678Z-abcdef")
	want := time.Date(2025, 1, 2, 3, 4, 5, 678e6, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("ReleaseTime = %v", got)
	}
	if !ReleaseTime("v1").IsZero() || !ReleaseTime("xxxxxxxxxxxxxxxxxxxxxxxx").IsZero() {
		t.Fatal("a time from an id without one")
	}
}
