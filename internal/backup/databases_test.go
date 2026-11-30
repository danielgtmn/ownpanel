package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

type brokenReader struct {
	data []byte
	err  error
}

func (b *brokenReader) Read(p []byte) (int, error) {
	if len(b.data) == 0 {
		return 0, b.err
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

func dbSource(dumps map[string]io.Reader, list ...DatabaseInfo) DatabaseSource {
	return DatabaseSource{
		List: func(context.Context) ([]DatabaseInfo, error) { return list, nil },
		Dump: func(_ context.Context, name string) (io.ReadCloser, error) {
			r, ok := dumps[name]
			if !ok {
				return nil, errors.New("no such database")
			}
			return io.NopCloser(r), nil
		},
	}
}

func entries(t *testing.T, data []byte) []string {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(data))
	var out []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, h.Name)
	}
}

func TestWriteAndReadDatabases(t *testing.T) {
	big := bytes.Repeat([]byte("x"), DumpPieceBytes+10)
	src := dbSource(map[string]io.Reader{
		"shop":   bytes.NewReader(big),
		"blog":   strings.NewReader("-- small\n"),
		"broken": &brokenReader{data: []byte("-- half"), err: errors.New("cut")},
		"empty":  &brokenReader{err: errors.New("does not run")},
	},
		DatabaseInfo{Name: "shop", Engine: "postgres", Key: "key1"},
		DatabaseInfo{Name: "blog", Engine: "postgres", Key: "key2"},
		DatabaseInfo{Name: "broken", Engine: "postgres", Key: "key3"},
		DatabaseInfo{Name: "empty", Engine: "postgres", Key: "key4"},
		DatabaseInfo{Name: "left", Engine: "postgres", Key: "key5"},
		DatabaseInfo{Name: "../evil", Engine: "postgres", Key: "key6"},
	)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	st, err := WriteDatabases(context.Background(), tw, src, []string{"left"})
	if err != nil {
		t.Fatal(err)
	}
	tw.Close()
	if st.Databases != 2 || st.Bytes != int64(len(big))+9 || len(st.Failed) != 2 || len(st.Left) != 1 {
		t.Fatalf("%+v", st)
	}
	got := strings.Join(entries(t, buf.Bytes()), "\n")
	want := strings.Join([]string{
		"databases/",
		"databases/blog/", "databases/blog/dump/", "databases/blog/dump/00000000",
		"databases/blog/engine-postgres", "databases/blog/format-1", "databases/blog/key-key2", "databases/blog/size-9",
		"databases/broken/", "databases/broken/dump/", "databases/broken/dump/00000000",
		"databases/broken/engine-postgres", "databases/broken/format-1", "databases/broken/key-key3",
		"databases/shop/", "databases/shop/dump/", "databases/shop/dump/00000000", "databases/shop/dump/00000001",
		"databases/shop/engine-postgres", "databases/shop/format-1", "databases/shop/key-key1", "databases/shop/size-8388618",
	}, "\n")
	if got != want {
		t.Fatalf("entries:\n%s\nwant:\n%s", got, want)
	}

	read := func(name string) ([]byte, DatabaseDump, error) {
		var out bytes.Buffer
		d, err := ReadDump(tar.NewReader(bytes.NewReader(buf.Bytes())), name, &out)
		return out.Bytes(), d, err
	}
	data, d, err := read("shop")
	if err != nil || !bytes.Equal(data, big) || d.Key != "key1" || d.Engine != "postgres" || !d.Complete {
		t.Fatalf("shop: %d bytes %+v %v", len(data), d, err)
	}
	if _, d, err := read("broken"); err == nil || d.Complete {
		t.Errorf("broken taken: %+v %v", d, err)
	}
	if _, _, err := read("left"); !errors.Is(err, ErrNoDump) {
		t.Errorf("left: %v", err)
	}
	// The scanner sees the same.
	for name, complete := range map[string]bool{"shop": true, "blog": true, "broken": false, "empty": false} {
		sc := DatabaseScanner{Name: name}
		tr := tar.NewReader(bytes.NewReader(buf.Bytes()))
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			sc.Entry(strings.TrimSuffix(h.Name, "/"), h.Size, h.Typeflag == tar.TypeReg)
		}
		if sc.Result().Complete != complete {
			t.Errorf("%s: complete %v", name, sc.Result().Complete)
		}
	}
}

// A dump whose size entry lies, or whose pieces are out of order, is not
// complete.
func TestReadDumpRefuses(t *testing.T) {
	build := func(entries map[string]string, order []string) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, name := range order {
			body := entries[name]
			tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body))})
			tw.Write([]byte(body))
		}
		tw.Close()
		return buf.Bytes()
	}
	base := map[string]string{"databases/x/dump/00000000": "ab", "databases/x/dump/00000001": "cd",
		"databases/x/engine-postgres": "", "databases/x/format-1": "", "databases/x/key-k": "", "databases/x/size-4": "", "databases/x/size-5": ""}
	cases := map[string][]string{
		"size lies":    {"databases/x/dump/00000000", "databases/x/dump/00000001", "databases/x/engine-postgres", "databases/x/format-1", "databases/x/key-k", "databases/x/size-5"},
		"out of order": {"databases/x/dump/00000001", "databases/x/dump/00000000", "databases/x/engine-postgres", "databases/x/format-1", "databases/x/key-k", "databases/x/size-4"},
		"no format":    {"databases/x/dump/00000000", "databases/x/dump/00000001", "databases/x/engine-postgres", "databases/x/key-k", "databases/x/size-4"},
	}
	for name, order := range cases {
		_, err := ReadDump(tar.NewReader(bytes.NewReader(build(base, order))), "x", io.Discard)
		if err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	ok := []string{"databases/x/dump/00000000", "databases/x/dump/00000001", "databases/x/engine-postgres", "databases/x/format-1", "databases/x/key-k", "databases/x/size-4"}
	var out bytes.Buffer
	if _, err := ReadDump(tar.NewReader(bytes.NewReader(build(base, ok))), "x", &out); err != nil || out.String() != "abcd" {
		t.Errorf("%q %v", out.String(), err)
	}
}

// A dump the app service broke off reaches the backup as
// io.ErrUnexpectedEOF from the HTTP client: it must never get a size
// entry, also when it breaks off exactly at the end of a piece.
func TestWriteDumpUnexpectedEOF(t *testing.T) {
	for name, data := range map[string][]byte{
		"mid piece":    []byte("-- half a dump"),
		"piece border": bytes.Repeat([]byte("y"), DumpPieceBytes),
	} {
		src := dbSource(map[string]io.Reader{"cut": &brokenReader{data: data, err: io.ErrUnexpectedEOF}},
			DatabaseInfo{Name: "cut", Engine: "postgres", Key: "key1"})
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		st, err := WriteDatabases(context.Background(), tw, src, nil)
		if err != nil {
			t.Fatal(err)
		}
		tw.Close()
		if st.Databases != 0 || len(st.Failed) != 1 || !errors.Is(st.FailedErr, io.ErrUnexpectedEOF) {
			t.Fatalf("%s: %+v", name, st)
		}
		for _, e := range entries(t, buf.Bytes()) {
			if strings.Contains(e, "/size-") {
				t.Fatalf("%s: a cut dump has a size entry: %s", name, e)
			}
		}
		if d, err := ReadDump(tar.NewReader(bytes.NewReader(buf.Bytes())), "cut", io.Discard); err == nil || d.Complete {
			t.Fatalf("%s: a cut dump restores: %+v", name, d)
		}
	}
}

// A backup stream cut in the middle of a piece is not restored.
func TestReadDumpCutStream(t *testing.T) {
	src := dbSource(map[string]io.Reader{"db": strings.NewReader(strings.Repeat("z", 5000))},
		DatabaseInfo{Name: "db", Engine: "postgres", Key: "key1"})
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if _, err := WriteDatabases(context.Background(), tw, src, nil); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	for _, at := range []int{600, 2048, 3000} {
		if _, err := ReadDump(tar.NewReader(bytes.NewReader(buf.Bytes()[:at])), "db", io.Discard); err == nil {
			t.Errorf("cut at %d: restored", at)
		}
	}
}
