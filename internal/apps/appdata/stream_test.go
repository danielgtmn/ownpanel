package appdata

import (
	"archive/tar"
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

type entry struct {
	name, link, body string
	typ              byte
	pax              map[string]string
	uid              int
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
		if _, ok := hdr.PAXRecords[PAXSkipped]; ok {
			n += " (skipped)"
		}
		if hdr.Typeflag == tar.TypeSymlink {
			n += " -> " + hdr.Linkname
		}
		out = append(out, n)
	}
}

func TestCheckRenamesAndKeepsShape(t *testing.T) {
	owners := FormatOwners([]Owner{{UID: 1000, GID: 1000, Path: "db/x"}})
	in := stream(t,
		entry{name: "app-data/acme/", typ: tar.TypeDir},
		entry{name: "app-data/acme/db/", typ: tar.TypeDir},
		entry{name: "app-data/acme/db/x", typ: tar.TypeReg, body: "hello", uid: 1000},
		entry{name: "app-data/acme/db/y", typ: tar.TypeReg, pax: map[string]string{PAXSkipped: SkipSpecial}},
		entry{name: "app-data/acme/up", typ: tar.TypeSymlink, link: "../../etc/passwd"},
		entry{name: "app-data/acme.owners", typ: tar.TypeReg, body: string(owners)},
		entry{name: "after/the/end", typ: tar.TypeReg, body: "never read"},
	)
	for _, keep := range []bool{true, false} {
		var out bytes.Buffer
		tw := tar.NewWriter(&out)
		st, err := Check(bytes.NewReader(in), tw, "acme", "other", keep)
		if err != nil {
			t.Fatal(err)
		}
		tw.Close()
		if st.Files != 1 || st.Bytes != 5 || st.Skipped != 1 {
			t.Errorf("stats %+v", st)
		}
		got := strings.Join(names(t, out.Bytes()), ",")
		want := "app-data/other/,app-data/other/db/,app-data/other/db/x,app-data/other/db/y (skipped),app-data/other/up -> ../../etc/passwd,app-data/other.owners"
		if !keep {
			want = strings.Replace(want, "app-data/other/db/y (skipped),", "", 1)
		}
		if got != want {
			t.Errorf("keep %v:\n got %s\nwant %s", keep, got, want)
		}
	}
}

func TestCheckRefuses(t *testing.T) {
	top := entry{name: "app-data/acme/", typ: tar.TypeDir}
	end := entry{name: "app-data/acme.owners", typ: tar.TypeReg}
	for name, entries := range map[string][]entry{
		"outside":      {top, {name: "app-data/other/x", typ: tar.TypeReg, body: "x"}, end},
		"dotdot":       {top, {name: "app-data/acme/../other/x", typ: tar.TypeReg, body: "x"}, end},
		"dot":          {top, {name: "app-data/acme/./x", typ: tar.TypeReg, body: "x"}, end},
		"double slash": {top, {name: "app-data/acme//x", typ: tar.TypeReg, body: "x"}, end},
		"no top":       {{name: "app-data/acme/x", typ: tar.TypeReg, body: "x"}, end},
		"hard link":    {top, {name: "app-data/acme/x", typ: tar.TypeLink, link: "app-data/acme/y"}, end},
		"device":       {top, {name: "app-data/acme/x", typ: tar.TypeChar}, end},
		"fifo":         {top, {name: "app-data/acme/x", typ: tar.TypeFifo}, end},
		"no owners":    {top, {name: "app-data/acme/x", typ: tar.TypeReg, body: "x"}},
		"bad owners":   {top, {name: "app-data/acme.owners", typ: tar.TypeReg, body: "70000 0 x\n"}},
		"owner path":   {top, {name: "app-data/acme.owners", typ: tar.TypeReg, body: "1 1 ../x\n"}},
		"empty link":   {top, {name: "app-data/acme/x", typ: tar.TypeSymlink}, end},
	} {
		var out bytes.Buffer
		if _, err := Check(bytes.NewReader(stream(t, entries...)), tar.NewWriter(&out), "acme", "acme", true); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Check(strings.NewReader("not a tar"), tar.NewWriter(io.Discard), "acme", "acme", true); err == nil {
		t.Error("garbage accepted")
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
	if apps.DataOwnersName("acme") != "app-data/acme.owners" {
		t.Error(apps.DataOwnersName("acme"))
	}
}
