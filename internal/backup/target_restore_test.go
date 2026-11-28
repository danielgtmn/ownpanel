package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/depot/local"
	"github.com/danielgtmn/ownpanel/internal/backup/repo"
)

type tfile struct {
	name, body, link string
	dir              bool
}

func tarPart(files ...tfile) func(io.Writer) error {
	return func(w io.Writer) error {
		tw := tar.NewWriter(w)
		for _, f := range files {
			hdr := &tar.Header{Name: f.name, Mode: 0o640, ModTime: time.Unix(1700000000, 0), Typeflag: tar.TypeReg, Size: int64(len(f.body))}
			switch {
			case f.dir:
				hdr.Typeflag, hdr.Size, hdr.Name, hdr.Mode = tar.TypeDir, 0, f.name+"/", 0o750
			case f.link != "":
				hdr.Typeflag, hdr.Size, hdr.Linkname = tar.TypeSymlink, 0, f.link
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if hdr.Typeflag == tar.TypeReg {
				io.WriteString(tw, f.body)
			}
		}
		return tw.Close()
	}
}

func filePart(body string) func(io.Writer) error {
	return func(w io.Writer) error { _, err := io.WriteString(w, body); return err }
}

// serverParts is a small server as the backup to a target stores it.
func serverParts(sitesExtra ...tfile) []repo.Part {
	sites := append([]tfile{
		{name: "sites", dir: true},
		{name: "sites/blog", dir: true},
		{name: "sites/blog/releases", dir: true},
		{name: "sites/blog/releases/r1", dir: true},
		{name: "sites/blog/releases/r1/index.html", body: "<h1>blog</h1>"},
		{name: "sites/blog/current", link: "releases/r1"},
	}, sitesExtra...)
	return []repo.Part{
		{Name: DBFile, File: filePart("panel database")},
		{Name: SecretKeyFile, File: filePart("secret")},
		{Name: SitesDir, Tar: tarPart(sites...)},
		{Name: CaddyDir, Tar: tarPart(
			tfile{name: "caddy", dir: true},
			tfile{name: "caddy/certificates", dir: true},
			tfile{name: "caddy/certificates/a.crt", body: "cert"},
		)},
		{Name: MailTLSDir, Tar: tarPart(tfile{name: "mail-tls", dir: true}, tfile{name: "mail-tls/cert.pem", body: "mail cert"})},
		{Name: MailDir, Tar: tarPart(
			tfile{name: "mail", dir: true},
			tfile{name: "mail/mail.db", body: "mail index"},
			tfile{name: "mail/messages", dir: true},
			tfile{name: "mail/messages/1", dir: true},
			tfile{name: "mail/messages/1/m.eml", body: "Subject: hi"},
		)},
	}
}

func backupTo(t *testing.T, parts []repo.Part) (*repo.Repo, string) {
	t.Helper()
	ctx := context.Background()
	s, err := local.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	r, err := repo.Init(ctx, s, repo.NewRecoveryKey(), repo.Options{})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := r.Backup(ctx, parts, repo.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return r, sum.SnapshotID
}

// restoreFrom restores the snapshot id of r as ownpaneld restore does: the
// listing and the content come as streams (from the backup user's process
// there), mail left out of both with NoMail.
func restoreFrom(t *testing.T, r *repo.Repo, id string, l Layout, o TargetRestoreOptions) (TargetRestoreReport, error) {
	t.Helper()
	ctx := context.Background()
	s, err := r.Snapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var filter func(string) bool
	if o.NoMail {
		filter = Without(MailDir)
	}
	var listing, content bytes.Buffer
	if err := WriteListing(ctx, &listing, s, filter); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RestoreTar(ctx, id, &content, repo.RestoreOptions{Filter: filter}); err != nil {
		t.Fatal(err)
	}
	return RestoreTarget(ctx, RestoreSource{Parts: s.Parts, Listing: &listing, Content: &content}, l, o)
}

func testLayout(t *testing.T) Layout {
	base := t.TempDir()
	return Layout{
		Data:         filepath.Join(base, "data"),
		Mail:         filepath.Join(base, "mail"),
		CaddyStorage: filepath.Join(base, "caddy", "storage"),
	}
}

func readBody(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRestoreTargetIntoEmptyLayout(t *testing.T) {
	r, id := backupTo(t, serverParts())
	l := testLayout(t)
	if err := os.MkdirAll(l.Data, 0o755); err != nil {
		t.Fatal(err)
	}
	// Journals of a database that is gone are stale.
	os.WriteFile(filepath.Join(l.Data, "ownpanel.db-wal"), []byte("old"), 0o600)
	rep, err := restoreFrom(t, r, id, l, TargetRestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		filepath.Join(l.Data, "ownpanel.db"):                   "panel database",
		filepath.Join(l.Data, "secret.key"):                    "secret",
		filepath.Join(l.Data, "sites/blog/current/index.html"): "<h1>blog</h1>",
		filepath.Join(l.Data, "mail-tls/cert.pem"):             "mail cert",
		filepath.Join(l.CaddyStorage, "certificates/a.crt"):    "cert",
		filepath.Join(l.Mail, "mail.db"):                       "mail index",
		filepath.Join(l.Mail, "messages/1/m.eml"):              "Subject: hi",
		filepath.Join(l.Mail, RestoredMarker):                  "",
	} {
		if got := readBody(t, p); got != want {
			t.Errorf("%s = %q, want %q", p, got, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(l.Data, "ownpanel.db-wal")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale -wal still there: %v", err)
	}
	if rep.Links != 1 || rep.Files != 7 {
		t.Errorf("summary %+v", rep.RestoreSummary)
	}
	if len(rep.Removed) != 1 || len(rep.Moved) != 0 {
		t.Errorf("removed %v, moved %v", rep.Removed, rep.Moved)
	}
	if fi, _ := os.Stat(filepath.Join(l.Data, "sites/blog")); fi.Mode().Perm() != 0o750 {
		t.Errorf("folder mode %v", fi.Mode())
	}
	if fi, _ := os.Stat(filepath.Join(l.Mail)); fi.Mode().Perm() != 0o700 {
		t.Errorf("new mail directory mode %v", fi.Mode())
	}
	want := []string{DBFile, SecretKeyFile, SitesDir, MailTLSDir, CaddyDir, MailDir}
	slices.Sort(want)
	got := slices.Sorted(slices.Values(rep.Parts))
	if !slices.Equal(got, want) {
		t.Errorf("parts %v, want %v", got, want)
	}
}

func TestRestoreTargetRefusesDataInTheWay(t *testing.T) {
	r, id := backupTo(t, serverParts())
	l := testLayout(t)
	os.MkdirAll(l.Mail, 0o700)
	os.WriteFile(filepath.Join(l.Mail, "mail.db"), []byte("new server"), 0o600)
	_, err := restoreFrom(t, r, id, l, TargetRestoreOptions{})
	if !errors.Is(err, ErrInTheWay) || !strings.Contains(err.Error(), filepath.Join(l.Mail, "mail.db")) {
		t.Fatalf("err = %v", err)
	}
	// Nothing was written.
	if _, err := os.Lstat(l.Data); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("data directory was created: %v", err)
	}
	if got := readBody(t, filepath.Join(l.Mail, "mail.db")); got != "new server" {
		t.Errorf("mail.db = %q", got)
	}
}

func TestRestoreTargetMovesAside(t *testing.T) {
	r, id := backupTo(t, serverParts())
	l := testLayout(t)
	os.MkdirAll(filepath.Join(l.Data, "sites"), 0o755)
	os.WriteFile(filepath.Join(l.Data, "ownpanel.db"), []byte("fresh"), 0o600)
	os.WriteFile(filepath.Join(l.Data, "ownpanel.db-wal"), []byte("fresh wal"), 0o600)
	os.WriteFile(filepath.Join(l.Data, "setup-code"), []byte("x"), 0o600)
	os.MkdirAll(l.Mail, 0o700)
	os.WriteFile(filepath.Join(l.Mail, RestoredMarker), nil, 0o600)
	now := func() time.Time { return time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC) }
	rep, err := restoreFrom(t, r, id, l, TargetRestoreOptions{MoveAside: true, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	const stamp = ".before-restore-20261128T100000Z"
	if got := readBody(t, filepath.Join(l.Data, "ownpanel.db"+stamp)); got != "fresh" {
		t.Errorf("moved database = %q", got)
	}
	// The journal moves with its database, so SQLite still finds it.
	if got := readBody(t, filepath.Join(l.Data, "ownpanel.db"+stamp+"-wal")); got != "fresh wal" {
		t.Errorf("moved journal = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(l.Data, "ownpanel.db-wal")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("-wal next to the restored database: %v", err)
	}
	if _, err := os.Stat(filepath.Join(l.Data, "sites"+stamp)); err != nil {
		t.Error(err)
	}
	if got := readBody(t, filepath.Join(l.Data, "ownpanel.db")); got != "panel database" {
		t.Errorf("database = %q", got)
	}
	// Unrelated files stay.
	if got := readBody(t, filepath.Join(l.Data, "setup-code")); got != "x" {
		t.Errorf("setup-code = %q", got)
	}
	if len(rep.Moved) != 4 {
		t.Errorf("moved %v", rep.Moved)
	}
}

func TestRestoreTargetRejectsLinksOutside(t *testing.T) {
	for _, link := range []string{"/etc", "../../../../etc", "../../.."} {
		r, id := backupTo(t, serverParts(tfile{name: "sites/evil", link: link}))
		l := testLayout(t)
		_, err := restoreFrom(t, r, id, l, TargetRestoreOptions{})
		if err == nil || !strings.Contains(err.Error(), "outside") {
			t.Errorf("link %q: err = %v", link, err)
		}
		if _, err := os.Lstat(l.Data); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("link %q: something was written", link)
		}
	}
}

func TestRestoreTargetNoMail(t *testing.T) {
	r, id := backupTo(t, serverParts())
	l := testLayout(t)
	rep, err := restoreFrom(t, r, id, l, TargetRestoreOptions{NoMail: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(l.Mail); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("mail restored: %v", err)
	}
	if !slices.Equal(rep.Skipped, []string{MailDir}) {
		t.Errorf("skipped %v", rep.Skipped)
	}
}

func TestLinkInside(t *testing.T) {
	for _, c := range []struct {
		p, link string
		ok      bool
	}{
		{"sites/blog/current", "releases/r1", true},
		{"sites/blog/releases/r1/a", "../../current", true},
		{"sites/blog/current", "/var/lib", false},
		{"sites/blog/current", "../../../etc", false},
		{"sites/x", "..", false},
		{"sites/x", ".", true},
	} {
		if got := linkInside(c.p, c.link); got != c.ok {
			t.Errorf("linkInside(%q, %q) = %v", c.p, c.link, got)
		}
	}
}

// tarStream is a listing or content stream as the backup user's process
// could send it.
func tarStream(t *testing.T, files ...tfile) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	if err := tarPart(files...)(&b); err != nil {
		t.Fatal(err)
	}
	return &b
}

// The content stream is checked again entry by entry: a process that lies
// in the listing still cannot write outside the parts, below a link, or
// anything the listing did not name.
func TestRestoreTargetChecksContent(t *testing.T) {
	listing := []tfile{
		{name: "sites", dir: true},
		{name: "sites/blog", dir: true},
		{name: "sites/blog/current", link: "releases/r1"},
		{name: "caddy", dir: true},
	}
	for _, c := range []struct {
		name    string
		content []tfile
		want    string
	}{
		{"link outside", []tfile{{name: "sites", dir: true}, {name: "sites/blog", link: "../secret.key"}}, "outside"},
		{"not listed", []tfile{{name: "caddy", dir: true}, {name: "caddy/evil", body: "x"}}, "not in the list"},
		// A part the snapshot does not have is not restored at all, and a
		// stream that holds less than the list stops the restore.
		{"not a part", []tfile{{name: "secret.key", body: "x"}}, "ended early"},
		{"below a link", []tfile{{name: "sites", dir: true}, {name: "sites/blog", dir: true}, {name: "sites/blog/current", link: "releases/r1"}, {name: "sites/blog/current/x", body: "x"}}, "below a link"},
		{"dot dot", []tfile{{name: "sites/../secret.key", body: "x"}}, "bad name"},
		{"absolute", []tfile{{name: "/etc/passwd", body: "x"}}, "bad name"},
		{"database is a folder", []tfile{{name: "ownpanel.db", dir: true}}, "not a file"},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := testLayout(t)
			src := RestoreSource{
				Parts:   []string{SitesDir, DBFile, CaddyDir},
				Listing: tarStream(t, listing...),
				Content: tarStream(t, c.content...),
			}
			_, err := RestoreTarget(context.Background(), src, l, TargetRestoreOptions{})
			if c.want == "" && err != nil {
				t.Fatal(err)
			}
			if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if _, err := os.Lstat(filepath.Join(l.CaddyStorage, "evil")); !errors.Is(err, os.ErrNotExist) {
				t.Error("caddy/evil was written")
			}
			if _, err := os.Lstat(filepath.Join(l.Data, "secret.key")); !errors.Is(err, os.ErrNotExist) {
				t.Error("secret.key was written")
			}
			if _, err := os.Lstat(filepath.Join(l.Data, "mail-tls")); !errors.Is(err, os.ErrNotExist) {
				t.Error("mail-tls was written")
			}
		})
	}
}

// A listing that lies about a part's shape stops the restore before
// anything is written.
func TestRestoreTargetChecksListing(t *testing.T) {
	l := testLayout(t)
	src := RestoreSource{
		Parts:   []string{SitesDir},
		Listing: tarStream(t, tfile{name: "sites", dir: true}, tfile{name: "sites/a", link: "/etc"}),
		Content: tarStream(t),
	}
	if _, err := RestoreTarget(context.Background(), src, l, TargetRestoreOptions{}); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Lstat(l.Data); !errors.Is(err, os.ErrNotExist) {
		t.Error("something was written")
	}
}

// Names are restored as the bytes the backup holds, also names that are
// not UTF-8 (Linux file systems take any bytes), and paths far beyond 4 KiB.
func TestRestoreTargetRawAndLongNames(t *testing.T) {
	deep := "sites/blog/releases/r1"
	var extra []tfile
	for len(deep) < 5000 {
		deep += "/" + strings.Repeat("d", 50)
		extra = append(extra, tfile{name: deep, dir: true})
	}
	extra = append(extra, tfile{name: deep + "/deep.html", body: "deep"})
	raw := "sites/blog/releases/r1/caf\xe9.html"
	if runtime.GOOS == "linux" {
		extra = append(extra, tfile{name: raw, body: "latin-1"})
	}
	r, id := backupTo(t, serverParts(extra...))
	l := testLayout(t)
	if _, err := restoreFrom(t, r, id, l, TargetRestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(l.Data)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	read := func(name string) string {
		t.Helper()
		b, err := root.ReadFile(name)
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		return string(b)
	}
	if got := read(deep + "/deep.html"); got != "deep" {
		t.Errorf("deep file %q", got)
	}
	if runtime.GOOS == "linux" {
		if got := read(raw); got != "latin-1" {
			t.Errorf("raw name %q", got)
		}
	}
}

// restoreStreams restores a listing and the same entries as content.
func restoreStreams(t *testing.T, l Layout, parts []string, files ...tfile) (TargetRestoreReport, error) {
	t.Helper()
	return RestoreTarget(context.Background(), RestoreSource{
		Parts: parts, Listing: tarStream(t, files...), Content: tarStream(t, files...),
	}, l, TargetRestoreOptions{})
}

// A link is followed as the file system will, through the other links of
// the backup: text that stays inside its part can still lead out of it.
func TestRestoreTargetFollowsLinks(t *testing.T) {
	site := []tfile{{name: "sites", dir: true}, {name: "sites/a", dir: true}, {name: "sites/a/y", link: "."}}
	pdir, qdir := tfile{name: "sites/p", dir: true}, tfile{name: "sites/p/q", dir: true}
	for _, c := range []struct {
		name  string
		files []tfile
		want  string
	}{
		{"to secret.key", []tfile{{name: "sites/a/x", link: "y/y/../../secret.key"}}, "outside"},
		{"out of the data directory", []tfile{{name: "sites/a/out", link: "y/y/y/../../../outside"}}, "outside"},
		{"through a link to the part", []tfile{{name: "sites/a/up", link: ".."}, {name: "sites/a/x", link: "up/../.."}}, "outside"},
		{"loop", []tfile{{name: "sites/a/l1", link: "l2"}, {name: "sites/a/l2", link: "l1"}}, "too many links"},
		// On a file system that ignores case or Unicode normalization, y is
		// Y: the link to the part, and secret.key would be the data
		// directory's. Refused everywhere.
		{"through a name the backup does not have", []tfile{pdir, qdir, {name: "sites/p/q/Y", link: "../.."}, {name: "sites/p/q/x", link: "y/../secret.key"}}, "outside"},
		{"through another normalization", []tfile{pdir, qdir, {name: "sites/p/q/e\u0301", link: "../.."}, {name: "sites/p/q/x", link: "\u00e9/../secret.key"}}, "outside"},
		{"down from a name the backup does not have", []tfile{pdir, qdir, {name: "sites/p/q/Y", link: "../.."}, {name: "sites/p/q/x", link: "y/p/q"}}, ""},
		{"dangling", []tfile{pdir, {name: "sites/p/x", link: "releases/r1"}}, ""},
		{"inside", []tfile{{name: "sites/a/b", dir: true}, {name: "sites/a/b/f", body: "f"}, {name: "sites/a/x", link: "y/y/b/../b/f"}, {name: "sites/a/z", link: "x"}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := testLayout(t)
			// The listing alone is refused before anything is written.
			_, err := RestoreTarget(context.Background(), RestoreSource{
				Parts: []string{SitesDir}, Listing: tarStream(t, append(slices.Clone(site), c.files...)...), Content: tarStream(t),
			}, l, TargetRestoreOptions{})
			if c.want != "" {
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("listing: err = %v, want %q", err, c.want)
				}
				if _, err := os.Lstat(l.Data); !errors.Is(err, os.ErrNotExist) {
					t.Error("something was written")
				}
			}
			// So is the content, even after an honest listing.
			l = testLayout(t)
			_, err = RestoreTarget(context.Background(), RestoreSource{
				Parts:   []string{SitesDir},
				Listing: tarStream(t, append(slices.Clone(site), tfileNames(c.files)...)...),
				Content: tarStream(t, append(slices.Clone(site), c.files...)...),
			}, l, TargetRestoreOptions{})
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("content: err = %v, want %q", err, c.want)
			}
			if _, err := os.Lstat(filepath.Join(l.Data, "sites/a/y")); !errors.Is(err, os.ErrNotExist) {
				t.Error("a link was created")
			}
		})
	}
}

// tfileNames is files with harmless links: a listing that lies about where
// they point.
func tfileNames(files []tfile) []tfile {
	out := slices.Clone(files)
	for i := range out {
		if out[i].link != "" {
			out[i].link = "."
		}
	}
	return out
}

// In a destination that is a part itself, a link may only lead to the
// names the backup creates there, not to what is already there.
func TestRestoreTargetLinksInOpenDestination(t *testing.T) {
	l := testLayout(t)
	os.MkdirAll(l.CaddyStorage, 0o700)
	os.WriteFile(filepath.Join(l.CaddyStorage, "other"), []byte("x"), 0o600)
	_, err := restoreStreams(t, l, []string{CaddyDir},
		tfile{name: "caddy", dir: true}, tfile{name: "caddy/a", link: "other"})
	if err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("err = %v", err)
	}
	if _, err := restoreStreams(t, l, []string{CaddyDir},
		tfile{name: "caddy", dir: true}, tfile{name: "caddy/b", body: "b"}, tfile{name: "caddy/a", link: "b"}); err != nil {
		t.Fatal(err)
	}
}

// Without -move-aside, the journals of a database the backup does not
// replace stay; a backup cannot bring journals of its own.
func TestRestoreTargetKeepsJournalsOfOtherDatabase(t *testing.T) {
	l := testLayout(t)
	os.MkdirAll(l.Mail, 0o700)
	os.WriteFile(filepath.Join(l.Mail, "mail.db"), []byte("live"), 0o600)
	os.WriteFile(filepath.Join(l.Mail, "mail.db-wal"), []byte("live wal"), 0o600)
	rep, err := restoreStreams(t, l, []string{MailDir},
		tfile{name: "mail", dir: true}, tfile{name: "mail/messages", dir: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := readBody(t, filepath.Join(l.Mail, "mail.db-wal")); got != "live wal" || len(rep.Removed) != 0 {
		t.Errorf("-wal %q, removed %v", got, rep.Removed)
	}
	for _, j := range dbJournals {
		for _, name := range []string{"mail.db" + j, strings.ToUpper("mail.db" + j)} {
			_, err := restoreStreams(t, testLayout(t), []string{MailDir},
				tfile{name: "mail", dir: true}, tfile{name: "mail/" + name, body: "x"})
			if err == nil || !strings.Contains(err.Error(), "journal") {
				t.Errorf("%s: err = %v", name, err)
			}
		}
	}
}

// Names directly in a destination that one file system may take for the
// same name are refused: the checks above compare names as they are.
func TestRestoreTargetTopNamesThatMayBeSame(t *testing.T) {
	for _, pair := range [][2]string{{"Messages", "messages"}, {"e\u0301", "\u00e9"}} {
		_, err := restoreStreams(t, testLayout(t), []string{MailDir},
			tfile{name: "mail", dir: true}, tfile{name: "mail/" + pair[0], dir: true}, tfile{name: "mail/" + pair[1], body: "x"})
		if err == nil || !strings.Contains(err.Error(), "same name") {
			t.Errorf("%q: err = %v", pair, err)
		}
	}
}

// Every folder an entry lies in comes from the stream first (and gets the
// right owner); nothing is created on the side.
func TestRestoreTargetNeedsFoldersFirst(t *testing.T) {
	l := testLayout(t)
	_, err := restoreStreams(t, l, []string{SitesDir},
		tfile{name: "sites", dir: true}, tfile{name: "sites/a/b/f", body: "x"})
	if err == nil || !strings.Contains(err.Error(), "without its folder") {
		t.Fatalf("err = %v", err)
	}
	// The content alone, after an honest listing.
	l = testLayout(t)
	_, err = RestoreTarget(context.Background(), RestoreSource{
		Parts:   []string{SitesDir},
		Listing: tarStream(t, tfile{name: "sites", dir: true}, tfile{name: "sites/a", dir: true}, tfile{name: "sites/a/f", body: "x"}),
		Content: tarStream(t, tfile{name: "sites", dir: true}, tfile{name: "sites/a/f", body: "x"}, tfile{name: "sites/a", dir: true}),
	}, l, TargetRestoreOptions{})
	if err == nil || !strings.Contains(err.Error(), "without its folder") {
		t.Fatalf("content: err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(l.Data, "sites/a")); !errors.Is(err, os.ErrNotExist) {
		t.Error("sites/a was created")
	}
}

// What a restore keeps of the streams is bounded.
func TestRestoreTargetBounds(t *testing.T) {
	deep := "sites"
	files := []tfile{{name: deep, dir: true}}
	for range maxDepth {
		deep += "/d"
		files = append(files, tfile{name: deep, dir: true})
	}
	if _, err := restoreStreams(t, testLayout(t), []string{SitesDir}, files...); err == nil || !strings.Contains(err.Error(), "bad name") {
		t.Errorf("deep path: err = %v", err)
	}
	old := maxKept
	maxKept = 3
	defer func() { maxKept = old }()
	_, err := restoreStreams(t, testLayout(t), []string{SitesDir},
		tfile{name: "sites", dir: true}, tfile{name: "sites/a", dir: true}, tfile{name: "sites/b", link: "a"}, tfile{name: "sites/c", dir: true})
	if err == nil || !strings.Contains(err.Error(), "too many") {
		t.Errorf("many folders: err = %v", err)
	}
}

// A part named twice is refused before anything is moved.
func TestRestoreTargetPartTwice(t *testing.T) {
	l := testLayout(t)
	os.MkdirAll(filepath.Join(l.Data, "sites"), 0o755)
	_, err := RestoreTarget(context.Background(), RestoreSource{
		Parts: []string{SitesDir, SitesDir}, Listing: tarStream(t, tfile{name: "sites", dir: true}), Content: tarStream(t, tfile{name: "sites", dir: true}),
	}, l, TargetRestoreOptions{MoveAside: true})
	if err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(l.Data, "sites")); err != nil {
		t.Errorf("sites was moved: %v", err)
	}
}
