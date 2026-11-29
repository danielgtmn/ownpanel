package worker

import (
	"bytes"
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/appimage"
	"github.com/danielgtmn/ownpanel/internal/appimage/appimagetest"
	"github.com/danielgtmn/ownpanel/internal/apps"
)

// loadSizes is the unpacked size the fake runtime gives a loaded image.
var (
	loadSizesMu sync.Mutex
	loadSizes   = map[string]int64{}
)

// LoadImage loads an archive as the real runtime would: it reads it from
// the images area.
func (f *fakeRuntime) LoadImage(_ context.Context, file string) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	info, err := appimage.Copy(io.Discard, bytes.NewReader(data), appimage.Limits{MaxBytes: apps.MaxImageArchiveBytes, MaxLayers: apps.MaxImageLayers})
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
