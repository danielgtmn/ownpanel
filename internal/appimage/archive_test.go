package appimage_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/appimage"
	"github.com/danielgtmn/ownpanel/internal/appimage/appimagetest"
	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/build"
)

var lim = appimage.Limits{MaxBytes: 1 << 20, MaxLayers: 4, Architecture: runtime.GOARCH}

func TestCopyAcceptsPodmansLayout(t *testing.T) {
	archive, id := appimagetest.Archive(appimagetest.Image{Layers: [][]byte{[]byte("a"), []byte("b")}, Ports: []int{8080, 3000}})
	var out bytes.Buffer
	info, err := appimage.Copy(&out, bytes.NewReader(archive), lim)
	if err != nil {
		t.Fatal(err)
	}
	if info.ID != id || info.Layers != 2 || info.Bytes != int64(len(archive)) || len(info.Ports) != 2 || info.Ports[0] != 3000 {
		t.Errorf("%+v", info)
	}
	if !bytes.Equal(out.Bytes(), archive) {
		t.Error("the copy differs from the archive")
	}
}

func TestCopyRefuses(t *testing.T) {
	blob := func(files map[string][]byte, contains string) string {
		for n, d := range files {
			if strings.HasPrefix(n, "blobs/") && bytes.Contains(d, []byte(contains)) {
				return n
			}
		}
		return ""
	}
	for name, img := range map[string]appimagetest.Image{
		"tampered layer": {Mutate: func(f map[string][]byte, _ *[]string) {
			f[blob(f, "layer of acme")] = []byte("layer of evil")
		}},
		"missing layer": {Mutate: func(f map[string][]byte, _ *[]string) {
			delete(f, blob(f, "layer of acme"))
		}},
		"extra blob": {Mutate: func(f map[string][]byte, o *[]string) {
			f["blobs/sha256/e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"] = nil
			*o = append(*o, "blobs/sha256/e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
		}},
		"other file": {Mutate: func(f map[string][]byte, o *[]string) {
			f["manifest.json"] = []byte("[]")
			*o = append(*o, "manifest.json")
		}},
		"no layout": {Mutate: func(f map[string][]byte, _ *[]string) { delete(f, "oci-layout") }},
		"two images": {Mutate: func(f map[string][]byte, _ *[]string) {
			f["index.json"] = bytes.Replace(f["index.json"], []byte(`"manifests":[`), []byte(`"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:00","size":1},`), 1)
		}},
		"named": {Mutate: func(f map[string][]byte, _ *[]string) {
			i := bytes.Index(f["index.json"], []byte(`ref.name":"`)) + len(`ref.name":"`)
			f["index.json"] = append(append(append([]byte{}, f["index.json"][:i]...), "docker.io/library/node:latest"...), f["index.json"][i+71:]...)
		}},
		"fetched from elsewhere": {Mutate: func(f map[string][]byte, _ *[]string) {
			f["index.json"] = bytes.Replace(f["index.json"], []byte(`"manifests":[{`), []byte(`"manifests":[{"urls":["https://example.com/x"],`), 1)
		}},
		"symlink": {Extra: func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: "blobs/sha256/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
		}},
		"twice": {Extra: func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: "oci-layout", Typeflag: tar.TypeReg, Size: 2})
			tw.Write([]byte("{}"))
		}},
		"too many layers": {Layers: [][]byte{{1}, {2}, {3}, {4}, {5}}},
		"sparse": {Extra: func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: "blobs/sha256/sparse", Typeflag: tar.TypeReg, Size: 1, Format: tar.FormatPAX,
				PAXRecords: map[string]string{"GNU.sparse.major": "1", "GNU.sparse.minor": "0", "GNU.sparse.name": "x", "GNU.sparse.realsize": "1000000000"}})
			tw.Write([]byte{0})
		}},
		"other processor": {Architecture: "s390x"},
	} {
		archive, _ := appimagetest.Archive(img)
		_, err := appimage.Copy(io.Discard, bytes.NewReader(archive), lim)
		if !appimage.IsInvalid(err) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := appimage.Unpack(openRoot(t), bytes.NewReader(archive), lim); !appimage.IsInvalid(err) {
			t.Errorf("unpacked, %s: %v", name, err)
		}
	}
	// Not a tar archive, cut off, too large.
	archive, _ := appimagetest.Archive(appimagetest.Image{})
	if _, err := appimage.Copy(io.Discard, strings.NewReader("hello acme"), lim); err == nil {
		t.Error("accepted text")
	}
	if _, err := appimage.Copy(io.Discard, bytes.NewReader(archive[:len(archive)/2]), lim); err == nil {
		t.Error("accepted half an archive")
	}
	big, _ := appimagetest.Archive(appimagetest.Image{Layers: [][]byte{bytes.Repeat([]byte("x"), 2<<20)}})
	if _, err := appimage.Copy(io.Discard, bytes.NewReader(big), lim); !errors.Is(err, appimage.ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
}

func openRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

// TestUnpack: the archive becomes an OCI layout folder with exactly its
// files, checked like Copy checks them. The image is shaped like one that
// once did not fit into the images area while Podman loaded it: layers
// that are there twice (empty ones) among large ones; the same layer is
// one file.
func TestUnpack(t *testing.T) {
	empty := []byte("empty layer")
	layers := [][]byte{[]byte("base"), empty, bytes.Repeat([]byte("x"), 300<<10), empty}
	archive, id := appimagetest.Archive(appimagetest.Image{Layers: layers, Ports: []int{3000}})
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	info, err := appimage.Unpack(root, bytes.NewReader(archive), lim)
	if err != nil {
		t.Fatal(err)
	}
	if info.ID != id || info.Layers != 4 || info.Bytes != int64(len(archive)) || len(info.Ports) != 1 || info.Ports[0] != 3000 {
		t.Errorf("%+v", info)
	}
	want := map[string][]byte{}
	tr := tar.NewReader(bytes.NewReader(archive))
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Typeflag == tar.TypeReg {
			want[h.Name], _ = io.ReadAll(tr)
		}
	}
	got := map[string][]byte{}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		got[filepath.ToSlash(rel)], err = os.ReadFile(path)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) || len(want) != 7 { // 3 different layers, config, manifest, index, layout
		t.Errorf("files: %d, archive: %d", len(got), len(want))
	}
	for name, data := range want {
		if !bytes.Equal(got[name], data) {
			t.Errorf("%s differs", name)
		}
	}
	// Into a folder that is not empty: refused, nothing overwritten.
	if _, err := appimage.Unpack(root, bytes.NewReader(archive), lim); err == nil {
		t.Error("unpacked over an image")
	}
	// Too large.
	big, _ := appimagetest.Archive(appimagetest.Image{Layers: [][]byte{bytes.Repeat([]byte("x"), 2<<20)}})
	if _, err := appimage.Unpack(openRoot(t), bytes.NewReader(big), lim); !errors.Is(err, appimage.ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
}

type fakeBuilds struct {
	b       build.Build
	archive []byte
}

func (f *fakeBuilds) Get(context.Context, uint64) (build.Build, error) { return f.b, nil }
func (f *fakeBuilds) Image(context.Context, uint64) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(f.archive)), nil
}

type fakeApps struct {
	app, version string
	got          []byte
}

func (f *fakeApps) LoadImage(_ context.Context, app, version string, r io.Reader) (apps.Image, error) {
	f.app, f.version = app, version
	var buf bytes.Buffer
	info, err := appimage.Copy(&buf, r, appimage.Limits{MaxBytes: apps.MaxImageArchiveBytes, MaxLayers: apps.MaxImageLayers})
	f.got = buf.Bytes()
	return apps.Image{ID: info.ID, Bytes: info.Bytes}, err
}

func TestHandOver(t *testing.T) {
	archive, id := appimagetest.Archive(appimagetest.Image{})
	src := &fakeBuilds{b: build.Build{ID: 7, Kind: build.KindImage, State: build.StateSucceeded, ImageID: id}, archive: archive}
	sink := &fakeApps{}
	img, err := appimage.HandOver(context.Background(), src, sink, 7, "acme", "v1")
	if err != nil || img.ID != id || sink.app != "acme" || sink.version != "v1" || !bytes.Equal(sink.got, archive) {
		t.Fatalf("%+v %v", img, err)
	}
	// The build service says one image and sends another.
	other, _ := appimagetest.Archive(appimagetest.Image{Layers: [][]byte{[]byte("other")}})
	src.archive = other
	if _, err := appimage.HandOver(context.Background(), src, sink, 7, "acme", "v1"); !errors.Is(err, appimage.ErrMismatch) {
		t.Errorf("mismatch: %v", err)
	}
	// Not an image build, or not finished.
	for _, b := range []build.Build{
		{Kind: build.KindFiles, State: build.StateSucceeded, ImageID: id},
		{Kind: build.KindImage, State: build.StateFailed, ImageID: id},
		{Kind: build.KindImage, State: build.StateSucceeded, ImageID: "sha256:bad"},
	} {
		src.b = b
		if _, err := appimage.HandOver(context.Background(), src, sink, 7, "acme", "v1"); err == nil {
			t.Errorf("handed over %+v", b)
		}
	}
}

func TestUncompress(t *testing.T) {
	layers := [][]byte{bytes.Repeat([]byte("acme layer one "), 1000), []byte("two")}
	podman, id := appimagetest.Archive(appimagetest.Image{Layers: layers, Gzip: true, Ports: []int{8080}})
	// The app service takes no compressed layers.
	if _, err := appimage.Copy(io.Discard, bytes.NewReader(podman), lim); !appimage.IsInvalid(err) {
		t.Fatalf("compressed layers accepted: %v", err)
	}
	var out bytes.Buffer
	info, err := appimage.Uncompress(&out, bytes.NewReader(podman), int64(len(podman)), appimage.Limits{MaxBytes: 1 << 20, MaxLayers: 4})
	if err != nil {
		t.Fatal(err)
	}
	got, err := appimage.Copy(io.Discard, bytes.NewReader(out.Bytes()), lim)
	if err != nil {
		t.Fatalf("the uncompressed archive is refused: %v", err)
	}
	if got.ID != id || info.ID != id || got.Bytes != int64(out.Len()) || got.Bytes < int64(len(layers[0])) || len(got.Ports) != 1 {
		t.Errorf("%+v %+v", info, got)
	}
	// The unpacked size counts against the limit, not the compressed one.
	if _, err := appimage.Uncompress(io.Discard, bytes.NewReader(podman), int64(len(podman)), appimage.Limits{MaxBytes: 8 << 10, MaxLayers: 4}); !errors.Is(err, appimage.ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
	// A layer that does not unpack to its diff ID.
	bad, _ := appimagetest.Archive(appimagetest.Image{Layers: layers, Gzip: true, DiffIDs: []string{"sha256:" + strings.Repeat("1", 64), "sha256:" + strings.Repeat("1", 64)}})
	if _, err := appimage.Uncompress(io.Discard, bytes.NewReader(bad), int64(len(bad)), appimage.Limits{MaxBytes: 1 << 20, MaxLayers: 4}); err == nil {
		t.Error("a layer that does not match its configuration was rewritten")
	}
}

func TestCopyChecksDiffIDs(t *testing.T) {
	// A plain layer whose name is its content's digest but not the one
	// the configuration names.
	archive, _ := appimagetest.Archive(appimagetest.Image{DiffIDs: []string{"sha256:" + strings.Repeat("1", 64)}})
	if _, err := appimage.Copy(io.Discard, bytes.NewReader(archive), lim); !appimage.IsInvalid(err) || !strings.Contains(err.Error(), "configuration") {
		t.Errorf("%v", err)
	}
}

// TestUncompressManyLayers: an image of 100 small layers keeps its index
// (only the first 64 small files were read before; review 2, M-b).
func TestUncompressManyLayers(t *testing.T) {
	var layers [][]byte
	for i := range 100 {
		layers = append(layers, []byte(fmt.Sprintf("acme layer %d", i)))
	}
	podman, id := appimagetest.Archive(appimagetest.Image{Layers: layers, Gzip: true})
	var out bytes.Buffer
	info, err := appimage.Uncompress(&out, bytes.NewReader(podman), int64(len(podman)), appimage.Limits{MaxBytes: 1 << 20, MaxLayers: 127})
	if err != nil || info.ID != id || info.Layers != 100 {
		t.Fatalf("%+v %v", info, err)
	}
	if got, err := appimage.Copy(io.Discard, bytes.NewReader(out.Bytes()), appimage.Limits{MaxBytes: 1 << 20, MaxLayers: 127}); err != nil || got.ID != id {
		t.Errorf("%+v %v", got, err)
	}
	// A configuration digest that is not one.
	bad, _ := appimagetest.Archive(appimagetest.Image{Gzip: true, Mutate: func(f map[string][]byte, _ *[]string) {
		for n, d := range f {
			if bytes.Contains(d, []byte(`"config":{"digest"`)) || bytes.Contains(d, []byte(`config.v1+json","digest"`)) {
				f[n] = bytes.Replace(d, []byte(`"digest":"sha256:`), []byte(`"digest":"sha256:../`), 1)
			}
		}
	}})
	if _, err := appimage.Uncompress(io.Discard, bytes.NewReader(bad), int64(len(bad)), lim); err == nil {
		t.Error("a bad configuration digest passed")
	}
}

// An image in Docker's format is saved with its configuration rewritten
// for the OCI format: the same image, another ID.
func TestSameConfig(t *testing.T) {
	img := appimagetest.Image{Layers: [][]byte{[]byte("a"), []byte("b")}, Ports: []int{8080}}
	archive, id := appimagetest.Archive(img)
	info, err := appimage.Copy(io.Discard, bytes.NewReader(archive), lim)
	if err != nil {
		t.Fatal(err)
	}
	docker, dockerID := appimagetest.DockerConfig(img)
	if dockerID == id {
		t.Fatal("the test needs two IDs")
	}
	if !appimage.SameConfig(info.Config, docker) || !appimage.SameConfig(info.Config, info.Config) {
		t.Error("the same image was not recognised")
	}
	other := func(i appimagetest.Image) []byte { c, _ := appimagetest.DockerConfig(i); return c }
	for name, built := range map[string][]byte{
		"other layers": other(appimagetest.Image{Layers: [][]byte{[]byte("a"), []byte("c")}, Ports: []int{8080}}),
		"other ports":  other(appimagetest.Image{Layers: img.Layers, Ports: []int{9090}}),
		"other cmd":    bytes.Replace(docker, []byte("/bin/acme"), []byte("/bin/evil"), 1),
		"other time":   bytes.Replace(docker, []byte("04:04:05.000+01:00"), []byte("04:04:06.000+01:00"), 1),
		"other arch":   other(appimagetest.Image{Layers: img.Layers, Ports: []int{8080}, Architecture: "s390x"}),
		"not json":     []byte("{"),
	} {
		if appimage.SameConfig(info.Config, built) {
			t.Errorf("%s: accepted", name)
		}
	}
	// The archive's configuration may hold nothing the OCI format lacks.
	extra := bytes.Replace(info.Config, []byte(`"os":`), []byte(`"Healthcheck":{"Test":["x"]},"os":`), 1)
	if appimage.SameConfig(extra, docker) {
		t.Error("a configuration with more than the OCI format was accepted")
	}
}
