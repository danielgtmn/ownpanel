package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/danielgtmn/depot/local"
	"github.com/danielgtmn/ownpanel/internal/backup"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/deploy"
	"github.com/danielgtmn/ownpanel/internal/panel"
)

// A site's versions through the real child process: published versions
// are backed up, one is removed from the server, the child finds it in the
// backup and streams it back, and it unpacks as a new pending version.
func TestChildTargetsSiteVersions(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	c := target.Config{Kind: target.Local, Dir: dir}
	key := backuprepo.NewRecoveryKey()
	s, _ := local.New(dir)
	if _, err := backuprepo.Init(ctx, s, key, backuprepo.Options{}); err != nil {
		t.Fatal(err)
	}

	sites := t.TempDir()
	m := &deploy.Manager{Base: sites}
	v1, err := m.Deploy(ctx, "blog", tgz(t, map[string]string{"index.html": "v1", "css/a.css": "body{}"}))
	if err != nil {
		t.Fatal(err)
	}
	v2, err := m.Deploy(ctx, "blog", tgz(t, map[string]string{"index.html": "v2"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Deploy(ctx, "other", tgz(t, map[string]string{"index.html": "o"})); err != nil {
		t.Fatal(err)
	}
	// A name that is not UTF-8 (Linux file systems take any bytes) comes
	// back as it was.
	raw := "caf\xe9.html"
	if runtime.GOOS == "linux" {
		if err := os.WriteFile(filepath.Join(m.ReleaseDir("blog", v2), raw), []byte("latin-1"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A version that is there but holds no files (only a folder).
	empty := "20200101T000000.000Z-eeeeee"
	if err := os.MkdirAll(filepath.Join(sites, "blog", "releases", empty, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	resp, err := runTargetChild(ctx, targetRequest{Op: "run", Target: c, Key: key.Reveal(), Parts: []partSpec{{Name: "sites"}}},
		[]sourcePart{{name: "sites", write: func(w io.Writer) error { return backup.WriteTree(w, sites, "sites") }}})
	if err != nil {
		t.Fatal(err)
	}
	snap := resp.Backup.SnapshotID

	// v1 goes from the server.
	if err := os.RemoveAll(m.ReleaseDir("blog", v1)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(m.ReleaseDir("blog", empty)); err != nil {
		t.Fatal(err)
	}

	var ct panel.BackupTargets = childTargets{}
	scan, err := ct.SiteVersions(ctx, c, key.Reveal(), "blog")
	if err != nil {
		t.Fatal(err)
	}
	found := scan.Versions
	if len(found) != 3 || scan.Unread != 0 || scan.Truncated {
		t.Fatalf("%+v", scan)
	}
	byID := map[string]panel.BackupSiteVersion{}
	for _, f := range found {
		byID[f.Release] = f
	}
	if f := byID[v1]; f.Snapshot != snap || f.Files != 2 || f.Bytes != int64(len("v1")+len("body{}")) || f.SnapshotTime.IsZero() {
		t.Fatalf("v1: %+v", f)
	}
	if _, ok := byID[v2]; !ok {
		t.Fatalf("v2 missing: %+v", found)
	}
	if _, err := ct.SiteVersions(ctx, c, key.Reveal(), "../etc"); err == nil {
		t.Fatal("accepted a site name that leaves the site's folder")
	}

	var buf bytes.Buffer
	if err := ct.RestoreSiteVersion(ctx, c, key.Reveal(), snap, "blog", v1, &buf); err != nil {
		t.Fatal(err)
	}
	got := readTar(t, bytes.NewReader(buf.Bytes()))
	if len(got) != 2 || got["index.html"] != "v1" || got["css/a.css"] != "body{}" {
		t.Fatalf("restored %v", keys(got))
	}
	id, err := m.AddRestored(ctx, "blog", bytes.NewReader(buf.Bytes()), v1)
	if err != nil {
		t.Fatal(err)
	}
	if m.Current("blog") != v2 || !m.Pending("blog", id) || m.RestoredFrom("blog", id) != v1 {
		t.Fatal("the restored version is not a new pending version")
	}

	// Streamed straight into the unpacking, as the panel does.
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(ct.RestoreSiteVersion(ctx, c, key.Reveal(), snap, "blog", v2, pw)) }()
	id2, err := m.AddRestored(ctx, "blog", pr, v2)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		if b, err := os.ReadFile(filepath.Join(m.ReleaseDir("blog", id2), raw)); err != nil || string(b) != "latin-1" {
			t.Fatalf("raw name: %q %v", b, err)
		}
	}

	// There but without files: an empty stream, which the unpacking
	// refuses in its own words.
	buf.Reset()
	if err := ct.RestoreSiteVersion(ctx, c, key.Reveal(), snap, "blog", empty, &buf); err != nil {
		t.Fatalf("empty version: %v", err)
	}
	if _, err := m.AddRestored(ctx, "blog", bytes.NewReader(buf.Bytes()), empty); !errors.Is(err, deploy.ErrEmptyArchive) {
		t.Fatalf("empty version unpacked: %v", err)
	}

	// Not there: not found.
	err = ct.RestoreSiteVersion(ctx, c, key.Reveal(), snap, "blog", "20200101T000000.000Z-000000", io.Discard)
	if worker.CodeOf(err) != worker.CodeNotFound {
		t.Fatalf("missing version: %v", err)
	}
	err = ct.RestoreSiteVersion(ctx, c, key.Reveal(), "20200101T000000Z-0000000000000000", "blog", v1, io.Discard)
	if worker.CodeOf(err) != worker.CodeNotFound {
		t.Fatalf("missing backup: %v", err)
	}
	// Whoever reads gives up: the child stops too.
	err = ct.RestoreSiteVersion(ctx, c, key.Reveal(), snap, "blog", v1, failWriter{})
	if err == nil || !strings.Contains(err.Error(), "stop") {
		t.Fatalf("reader gave up: %v", err)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("stop") }

func tgz(t *testing.T, files map[string]string) io.Reader {
	t.Helper()
	src := t.TempDir()
	for name, body := range files {
		writeFile(t, filepath.Join(src, name), body)
	}
	var tarBuf bytes.Buffer
	if err := backup.WriteTree(&tarBuf, src, "site"); err != nil {
		t.Fatal(err)
	}
	return gzipped(t, tarBuf.Bytes())
}

func gzipped(t *testing.T, data []byte) io.Reader {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(data)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}
