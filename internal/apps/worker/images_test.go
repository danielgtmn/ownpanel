package worker

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/appimage"
	"github.com/danielgtmn/ownpanel/internal/appimage/appimagetest"
	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// loadSizes is the unpacked size the fake runtime gives a loaded image.
var (
	loadSizesMu sync.Mutex
	loadSizes   = map[string]int64{}
)

// LoadImage loads an image as the real runtime would: from the OCI layout
// folder in the images area, packed again and checked.
func (f *fakeRuntime) LoadImage(_ context.Context, dir string) (string, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.AddFS(os.DirFS(dir)); err != nil {
		return "", err
	}
	if err := tw.Close(); err != nil {
		return "", err
	}
	f.mu.Lock()
	f.loadedFrom = append(f.loadedFrom, dir)
	loadErr := f.loadErr
	f.mu.Unlock()
	if loadErr != nil {
		return "", loadErr
	}
	info, err := appimage.Copy(io.Discard, &buf, appimage.Limits{MaxBytes: apps.MaxImageArchiveBytes, MaxLayers: apps.MaxImageLayers})
	if err != nil {
		return "", err
	}
	loadSizesMu.Lock()
	size := loadSizes[info.ID]
	loadSizesMu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.images[info.ID] = true
	if f.sizes == nil {
		f.sizes = map[string]int64{}
	}
	f.sizes[info.ID] = size
	return "Loaded image: " + info.ID, nil
}

func archiveOf(t *testing.T, layer string, size int64) ([]byte, string) {
	t.Helper()
	a, id := appimagetest.Archive(appimagetest.Image{Layers: [][]byte{[]byte(layer)}})
	loadSizesMu.Lock()
	loadSizes[id] = size
	loadSizesMu.Unlock()
	return a, id
}

func TestLoadKeepRemoveImage(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	ctx := context.Background()
	archive, id := archiveOf(t, "acme v1", 10<<20)
	img, err := e.w.LoadVersionImage(ctx, "acme", "v1", bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	if img.ID != id || !slices.Equal(img.Kept, []string{"acme/v1"}) {
		t.Fatalf("%+v", img)
	}
	if entries, _ := os.ReadDir(e.w.path(dirImages)); slices.ContainsFunc(entries, func(d os.DirEntry) bool { return d.Name() == incomingDir }) {
		t.Error("the archive stayed in the images area")
	}
	// Kept across a restart of the service.
	e.close()
	e2 := start(t, work, e.rt)
	imgs, _ := e2.w.Images(ctx)
	if i := slices.IndexFunc(imgs, func(i apps.Image) bool { return i.ID == id }); i < 0 || !slices.Equal(imgs[i].Kept, []string{"acme/v1"}) {
		t.Fatalf("after a restart: %+v", imgs)
	}
	// A version that never ran: removing it lets the image go.
	if err := e2.w.RemoveVersion(ctx, "acme", "v1"); err != nil {
		t.Fatal(err)
	}
	if has, _ := e2.rt.HasImage(ctx, id); has {
		t.Error("the image of a removed version stayed")
	}
	if err := e2.w.RemoveVersion(ctx, "acme", "v1"); !isStatus(err, statusNotFound) {
		t.Errorf("removing it again: %v", err)
	}
}

func TestKeptImageRunsAndGoesWithItsVersion(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	archive, id := archiveOf(t, "acme run", 10<<20)
	if _, err := e.w.LoadVersionImage(ctx, "acme", "v2", bytes.NewReader(archive)); err != nil {
		t.Fatal(err)
	}
	s := spec()
	s.Image = id
	if _, err := e.w.RunVersion(ctx, "acme", "v2", s); err != nil {
		t.Fatal(err)
	}
	// Stopping keeps it: the version can run again.
	if _, err := e.w.StopVersion(ctx, "acme", "v2"); err != nil {
		t.Fatal(err)
	}
	if has, _ := e.rt.HasImage(ctx, id); !has {
		t.Fatal("the image of a stopped version went")
	}
	if err := e.w.RemoveVersion(ctx, "acme", "v2"); err != nil {
		t.Fatal(err)
	}
	if has, _ := e.rt.HasImage(ctx, id); has {
		t.Error("the image of a removed version stayed")
	}
}

// Forgetting a version (#143: the old one after a switch) frees its port
// and container but keeps its image, so it can run again.
func TestForgetKeepsTheImage(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	archive, id := archiveOf(t, "acme forget", 10<<20)
	if _, err := e.w.LoadVersionImage(ctx, "acme", "v3", bytes.NewReader(archive)); err != nil {
		t.Fatal(err)
	}
	s := spec()
	s.Image = id
	if _, err := e.w.RunVersion(ctx, "acme", "v3", s); err != nil {
		t.Fatal(err)
	}
	if err := e.w.ForgetVersion(ctx, "acme", "v3"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.Get("acme", "v3"); !isStatus(err, statusNotFound) {
		t.Fatalf("still known: %v", err)
	}
	if has, _ := e.rt.HasImage(ctx, id); !has || !e.w.keepsImage("acme", "v3") {
		t.Fatal("the image of a forgotten version went")
	}
	// Again: a version that only keeps an image is fine.
	if err := e.w.ForgetVersion(ctx, "acme", "v3"); err != nil {
		t.Fatalf("forgetting twice: %v", err)
	}
	// It runs again from its image.
	if in, err := e.w.RunVersion(ctx, "acme", "v3", s); err != nil || in.State != apps.StateRunning {
		t.Fatalf("again: %+v %v", in, err)
	}
	if err := e.w.RemoveVersion(ctx, "acme", "v3"); err != nil {
		t.Fatal(err)
	}
	if has, _ := e.rt.HasImage(ctx, id); has {
		t.Error("the image of a removed version stayed")
	}
}

func TestImageShareAndNoReplace(t *testing.T) {
	e := start(t, t.TempDir(), nil) // images area 1 GB, a quarter per app
	ctx := context.Background()
	a1, id1 := archiveOf(t, "acme big 1", 150<<20)
	a2, id2 := archiveOf(t, "acme big 2", 150<<20)
	a3, id3 := archiveOf(t, "acme small", 20<<20)
	if _, err := e.w.LoadVersionImage(ctx, "acme", "v1", bytes.NewReader(a1)); err != nil {
		t.Fatal(err)
	}
	_, err := e.w.LoadVersionImage(ctx, "acme", "v2", bytes.NewReader(a2))
	if !isStatus(err, statusNoSpace) {
		t.Fatalf("over the app's share: %v", err)
	}
	if has, _ := e.rt.HasImage(ctx, id2); has {
		t.Error("a refused image stayed")
	}
	// Another app has a share of its own.
	if _, err := e.w.LoadVersionImage(ctx, "other", "v1", bytes.NewReader(a2)); err != nil {
		t.Fatal(err)
	}
	// A version's image is never replaced (the review of #176): neither
	// one it keeps nor one that runs.
	if _, err := e.w.LoadVersionImage(ctx, "acme", "v1", bytes.NewReader(a3)); !isStatus(err, statusConflict) {
		t.Errorf("replacing a kept image: %v", err)
	}
	s := spec()
	if _, err := e.w.RunVersion(ctx, "acme", "running", s); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.LoadVersionImage(ctx, "acme", "running", bytes.NewReader(a3)); !isStatus(err, statusConflict) {
		t.Errorf("an image for a running version: %v", err)
	}
	if has, _ := e.rt.HasImage(ctx, id1); !has {
		t.Error("the kept image went")
	}
	if has, _ := e.rt.HasImage(ctx, id3); has {
		t.Error("a refused image was loaded")
	}
}

func TestLoadRefusesBadArchives(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	archive, _ := archiveOf(t, "acme", 1)
	bad := bytes.Replace(archive, []byte("acme"), []byte("evil"), 1)
	if _, err := e.w.LoadVersionImage(ctx, "acme", "v1", bytes.NewReader(bad)); !isStatus(err, statusBadRequest) || !strings.Contains(err.Error(), "not valid") {
		t.Errorf("tampered: %v", err)
	}
	if _, err := e.w.LoadVersionImage(ctx, "acme", "../x", bytes.NewReader(archive)); !isStatus(err, statusBadRequest) {
		t.Errorf("bad version: %v", err)
	}
	if imgs, _ := e.w.Images(ctx); len(imgs) != 1 { // the test image only
		t.Errorf("images: %+v", imgs)
	}
}

// TestLoadFromFolder: the image reaches the runtime as an OCI layout
// folder (Podman would unpack an archive into its temporary folder first,
// which takes its size once more), and the folder is gone afterwards.
func TestLoadFromFolder(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	ctx := context.Background()
	// Shaped like the image that did not fit: layers that are there twice
	// (empty ones), a few large among them.
	empty := []byte("empty layer")
	layers := [][]byte{[]byte("base"), empty, bytes.Repeat([]byte("x"), 1<<20), empty, []byte("app"), empty}
	archive, id := appimagetest.Archive(appimagetest.Image{Layers: layers, Ports: []int{3000}})
	img, err := e.w.LoadVersionImage(ctx, "acme", "v1", bytes.NewReader(archive))
	if err != nil || img.ID != id {
		t.Fatalf("load: %+v %v", img, err)
	}
	e.rt.mu.Lock()
	from := slices.Clone(e.rt.loadedFrom)
	e.rt.mu.Unlock()
	if len(from) != 1 || !strings.HasPrefix(from[0], work) {
		t.Fatalf("loaded from %v", from)
	}
	if _, err := os.Stat(from[0]); !os.IsNotExist(err) {
		t.Errorf("the folder stayed: %v", err)
	}
}

// TestLoadReportsFullImagesArea: Podman's reason is on a line after the
// first ("payload does not match any of the supported image formats:");
// a full images area is still reported as such, and nothing stays.
func TestLoadReportsFullImagesArea(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	e.rt.mu.Lock()
	e.rt.loadErr = &sandbox.PodmanError{Command: "load", Msg: "Error: payload does not match any of the supported image formats:",
		Detail: "Error: payload does not match any of the supported image formats:\n * oci: writing blob: storing blob to file \"/x/images/tmp/container_images_storage1/8\": write /x/images/tmp/container_images_storage1/8: disk quota exceeded\n * docker-archive: loading tar component manifest.json: file does not exist",
		Err:    errors.New("exit status 125")}
	e.rt.mu.Unlock()
	archive, id := archiveOf(t, "acme-full", 1)
	if _, err := e.w.LoadVersionImage(ctx, "acme", "v1", bytes.NewReader(archive)); !isStatus(err, statusNoSpace) {
		t.Fatalf("load: %v", err)
	}
	if has, _ := e.rt.HasImage(ctx, id); has {
		t.Error("the image is there")
	}
	if kept := e.w.keptByApp("acme"); len(kept) != 0 {
		t.Errorf("kept: %v", kept)
	}
}

// TestRunDuringLoad: a version run while its image is still arriving
// keeps what it runs; the image that arrived is refused and removed
// (review 2, L-a).
func TestRunDuringLoad(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	archive, id := archiveOf(t, "acme during", 1<<20)
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := e.w.LoadVersionImage(ctx, "acme", "v9", pr)
		done <- err
	}()
	// The load waits for its archive; the version is run meanwhile.
	pw.Write(archive[:512])
	if _, err := e.w.RunVersion(ctx, "acme", "v9", spec()); err != nil {
		t.Fatal(err)
	}
	pw.Write(archive[512:])
	pw.Close()
	if err := <-done; !isStatus(err, statusConflict) {
		t.Fatalf("the load after the run: %v", err)
	}
	if has, _ := e.rt.HasImage(ctx, id); has {
		t.Error("the refused image stayed")
	}
	imgs, _ := e.w.Images(ctx)
	for _, i := range imgs {
		if len(i.Kept) > 0 {
			t.Errorf("an image is kept: %+v", i)
		}
	}
}
