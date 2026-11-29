package appdata

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

type entry struct {
	name, link, body string
	typ              byte
	pax              map[string]string
	uid              int
	mode             int64     // 0: 0o644
	mt               time.Time // zero: a fixed time
}

func stream(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Typeflag: e.typ, Linkname: e.link, Size: int64(len(e.body)), Mode: 0o644,
			ModTime: time.Unix(1700000000, 0), Uid: e.uid, PAXRecords: e.pax, Format: tar.FormatPAX}
		if e.typ == tar.TypeDir || e.typ == tar.TypeSymlink {
			hdr.Size = 0
		}
		if e.mode != 0 {
			hdr.Mode = e.mode
		}
		if !e.mt.IsZero() {
			hdr.ModTime = e.mt
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Size > 0 {
			io.WriteString(tw, e.body)
		}
	}
	tw.Close()
	return b.Bytes()
}

// head and tail are the fixed entries around an app's files.
func head(app string) []entry {
	return []entry{{name: "app-data/" + app + "/", typ: tar.TypeDir}, {name: "app-data/" + app + "/files/", typ: tar.TypeDir}}
}

func tail(app, key, owners string) []entry {
	out := []entry{{name: "app-data/" + app + "/format-1", typ: tar.TypeReg}}
	if key != "" {
		out = append(out, entry{name: "app-data/" + app + "/key-" + key, typ: tar.TypeReg})
	}
	return append(out, entry{name: "app-data/" + app + "/owners", typ: tar.TypeReg, body: owners})
}

func whole(app, key string, files ...entry) []entry {
	return append(append(head(app), files...), tail(app, key, "")...)
}

func names(t *testing.T, data []byte) []string {
	t.Helper()
	var out []string
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		n := hdr.Name
		if r, ok := hdr.PAXRecords[PAXSkipped]; ok {
			n += " (skipped: " + r + ")"
		}
		if hdr.Typeflag == tar.TypeSymlink {
			n += " -> " + hdr.Linkname
		}
		out = append(out, n)
	}
}

func TestCheckRenamesAndKeepsShape(t *testing.T) {
	owners := FormatOwners([]Owner{{UID: 1000, GID: 1000, Path: "db/x"}})
	in := stream(t, append(append(head("acme"),
		entry{name: "app-data/acme/files/db/", typ: tar.TypeDir},
		entry{name: "app-data/acme/files/db/x", typ: tar.TypeReg, body: "hello", uid: 1000},
		entry{name: "app-data/acme/files/db/y", typ: tar.TypeReg, pax: map[string]string{PAXSkipped: SkipSpecial}},
		entry{name: "app-data/acme/files/up", typ: tar.TypeSymlink, link: "../../etc/passwd"}),
		append(tail("acme", "k1", string(owners)), entry{name: "after/the/end", typ: tar.TypeReg, body: "never read"})...)...)
	for _, keep := range []bool{true, false} {
		var out bytes.Buffer
		tw := tar.NewWriter(&out)
		st, err := Check(bytes.NewReader(in), tw, CheckOptions{From: "acme", To: "other", KeepSkipped: keep, Key: "k1"})
		if err != nil {
			t.Fatal(err)
		}
		tw.Close()
		if st.Files != 1 || st.Bytes != 5 || st.Skipped != 1 || st.Key != "k1" {
			t.Errorf("stats %+v", st)
		}
		got := strings.Join(names(t, out.Bytes()), ",")
		want := "app-data/other/,app-data/other/files/,app-data/other/files/db/,app-data/other/files/db/x,app-data/other/files/db/y (skipped: special file),app-data/other/files/up -> ../../etc/passwd,app-data/other/format-1,app-data/other/key-k1,app-data/other/owners"
		if !keep {
			want = strings.Replace(want, "app-data/other/files/db/y (skipped: special file),", "", 1)
		}
		if got != want {
			t.Errorf("keep %v:\n got %s\nwant %s", keep, got, want)
		}
	}
	// Another key: the data of another app.
	if _, err := Check(bytes.NewReader(in), tar.NewWriter(io.Discard), CheckOptions{From: "acme", To: "acme", Key: "k2"}); err == nil {
		t.Error("data of another key accepted")
	}
	// No key at all, when one is asked for.
	nokey := stream(t, whole("acme", "")...)
	if _, err := Check(bytes.NewReader(nokey), tar.NewWriter(io.Discard), CheckOptions{From: "acme", To: "acme", Key: "k1"}); err == nil {
		t.Error("data without a key accepted for a key")
	}
}

func TestCheckRefuses(t *testing.T) {
	file := func(name string) entry {
		return entry{name: "app-data/acme/files/" + name, typ: tar.TypeReg, body: "x"}
	}
	for name, entries := range map[string][]entry{
		"outside":      append(append(head("acme"), entry{name: "app-data/other/x", typ: tar.TypeReg, body: "x"}), tail("acme", "", "")...),
		"dotdot":       whole("acme", "", file("../x")),
		"dot":          whole("acme", "", file("./x")),
		"double slash": whole("acme", "", file("a//x")),
		"no top":       append([]entry{file("x")}, tail("acme", "", "")...),
		"no files":     append([]entry{{name: "app-data/acme/", typ: tar.TypeDir}}, tail("acme", "", "")...),
		"hard link":    whole("acme", "", entry{name: "app-data/acme/files/x", typ: tar.TypeLink, link: "app-data/acme/files/y"}),
		"device":       whole("acme", "", entry{name: "app-data/acme/files/x", typ: tar.TypeChar}),
		"fifo":         whole("acme", "", entry{name: "app-data/acme/files/x", typ: tar.TypeFifo}),
		"no owners":    append(head("acme"), file("x"), entry{name: "app-data/acme/format-1", typ: tar.TypeReg}),
		"no format":    append(head("acme"), file("x"), entry{name: "app-data/acme/owners", typ: tar.TypeReg}),
		"newer format": append(head("acme"), entry{name: "app-data/acme/format-2", typ: tar.TypeReg}, entry{name: "app-data/acme/owners", typ: tar.TypeReg}),
		"bad owners":   append(head("acme"), tail("acme", "", "70000 0 x\n")...),
		"owner path":   append(head("acme"), tail("acme", "", "1 1 ../x\n")...),
		"empty link":   whole("acme", "", entry{name: "app-data/acme/files/x", typ: tar.TypeSymlink}),
		"bad key":      append(head("acme"), entry{name: "app-data/acme/format-1", typ: tar.TypeReg}, entry{name: "app-data/acme/key-A/B", typ: tar.TypeReg}, entry{name: "app-data/acme/owners", typ: tar.TypeReg}),
		"broken off":   append(head("acme"), entry{name: "app-data/acme/format-1", typ: tar.TypeReg}, entry{name: "app-data/acme/owners", typ: tar.TypeReg, pax: map[string]string{PAXSkipped: SkipBrokeOff}}),
		"after owners": append(head("acme"), entry{name: "app-data/acme/format-1", typ: tar.TypeReg}, entry{name: "app-data/acme/x", typ: tar.TypeReg}),
		// Strictly in tree order (#147 re-check L-a).
		"twice":        whole("acme", "", file("x"), file("x")),
		"out of order": whole("acme", "", file("b"), file("a")),
		"dir after":    whole("acme", "", file("a.b"), entry{name: "app-data/acme/files/a/", typ: tar.TypeDir}),
		"report twice": whole("acme", "", entry{name: "app-data/acme/files/p", typ: tar.TypeReg, pax: map[string]string{PAXSkipped: SkipSpecial}},
			entry{name: "app-data/acme/files/p", typ: tar.TypeReg, pax: map[string]string{PAXSkipped: SkipSpecial}}),
	} {
		var out bytes.Buffer
		if _, err := Check(bytes.NewReader(stream(t, entries...)), tar.NewWriter(&out), CheckOptions{From: "acme", To: "acme", KeepSkipped: true}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Check(strings.NewReader("not a tar"), tar.NewWriter(io.Discard), CheckOptions{From: "acme", To: "acme"}); err == nil {
		t.Error("garbage accepted")
	}
	// A report right after a file of its name withdraws it; that is in order.
	ok := whole("acme", "", entry{name: "app-data/acme/files/a/", typ: tar.TypeDir}, file("a/x"), file("a.b"),
		entry{name: "app-data/acme/files/a.b", typ: tar.TypeReg, pax: map[string]string{PAXSkipped: SkipChanged}}, file("b"))
	if _, err := Check(bytes.NewReader(stream(t, ok...)), tar.NewWriter(io.Discard), CheckOptions{From: "acme", To: "acme", KeepSkipped: true}); err != nil {
		t.Errorf("in order: %v", err)
	}
}

// A stream that breaks off in the middle of a file leaves tw whole: the
// file is filled up and withdrawn, and the error says it broke off.
func TestCheckBrokeOff(t *testing.T) {
	full := stream(t, whole("acme", "", entry{name: "app-data/acme/files/big", typ: tar.TypeReg, body: strings.Repeat("x", 4096)})...)
	cut := full[:512*3+1000] // inside the file's content
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	_, err := Check(bytes.NewReader(cut), tw, CheckOptions{From: "acme", To: "acme", KeepSkipped: true})
	if !errors.Is(err, ErrBrokeOff) {
		t.Fatalf("err %v", err)
	}
	if err := MarkBrokeOff(tw, "acme"); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(names(t, out.Bytes()), ",")
	if !strings.Contains(got, "app-data/acme/files/big (skipped: the copy broke off)") || !strings.HasSuffix(got, "app-data/acme/owners (skipped: the copy broke off)") {
		t.Errorf("got %s", got)
	}
	// And nobody takes it for complete.
	if _, err := Check(bytes.NewReader(out.Bytes()), tar.NewWriter(io.Discard), CheckOptions{From: "acme", To: "acme"}); err == nil {
		t.Error("a broken-off copy was accepted")
	}
}

// The entries of an app come in the order a backup target keeps them,
// also next to an app whose name starts with this one's.
func TestStreamOrder(t *testing.T) {
	var all []string
	// ("shop.x" cannot be an app; names with "." and "-" below files/
	// are in TestPackOrder.)
	for _, app := range []string{"shop", "shop-api"} {
		var b bytes.Buffer
		if err := Empty(&b, app, "k"); err != nil {
			t.Fatal(err)
		}
		all = append(all, names(t, b.Bytes())...)
	}
	for i := 1; i < len(all); i++ {
		if cmpPath(strings.TrimSuffix(all[i-1], "/"), strings.TrimSuffix(all[i], "/")) >= 0 {
			t.Errorf("%q before %q", all[i-1], all[i])
		}
	}
	var b bytes.Buffer
	Empty(&b, "shop", "k")
	if _, err := Check(bytes.NewReader(b.Bytes()), tar.NewWriter(io.Discard), CheckOptions{From: "shop", To: "shop", Key: "k"}); err != nil {
		t.Errorf("an empty stream: %v", err)
	}
}

func TestOwnersRoundTrip(t *testing.T) {
	in := []Owner{{UID: 1, GID: 2, Path: "a b/c"}, {UID: 65535, GID: 0, Path: "line\nbreak\\slash"}}
	out, err := ParseOwners(FormatOwners(in))
	if err != nil || len(out) != 2 || out[0] != in[0] || out[1] != in[1] {
		t.Fatalf("%v %+v", err, out)
	}
	for _, bad := range []string{"1 2", "-1 0 x\n", "0 0 /abs\n", "0 0 a\\q\n", "0 0 a/\n", "x 0 a\n"} {
		if _, err := ParseOwners([]byte(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if OwnersName("acme") != "app-data/acme/owners" {
		t.Error(OwnersName("acme"))
	}
}
