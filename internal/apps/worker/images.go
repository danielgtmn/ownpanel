package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/appimage"
	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// Images of versions (#142, see apps.Client.LoadImage). The panel streams
// the image a build made into the service; it is checked as it arrives
// (appimage.Copy: the plain OCI layout, every file's SHA-256, one image,
// bounded layers and size), written to the images area (whose quota bounds
// it), loaded by the runtime agent, and the archive is removed. The service
// remembers which versions keep which image in state/images.json, so a
// version that does not run keeps its image until it is removed.

const (
	keptFile     = "images.json"
	incomingDir  = "incoming"
	maxKeptBytes = 4 << 20
)

// imageKeeper is the service's record of the images versions keep.
type imageKeeper struct {
	// load allows one image to be loaded at a time.
	load sync.Mutex

	mu     sync.Mutex
	loaded bool
	kept   map[string]string // "app/version" → image ID
}

// ImageLoader is what loading needs of the runtime (*Podman has it).
type ImageLoader interface {
	LoadImage(ctx context.Context, file string) (string, error)
}

func keptKey(app, ver string) string { return app + "/" + ver }

func (w *Worker) keptPath() string { return w.path(dirState, keptFile) }

// keptLocked reads the record once. An unreadable record is logged and
// started afresh: an image it named is then removed with the next version
// that used it, or stays until an administrator prunes it.
func (w *Worker) keptLocked() map[string]string {
	k := &w.images
	if k.loaded {
		return k.kept
	}
	k.kept = map[string]string{}
	k.loaded = true
	data, err := readLimited(w.keptPath(), maxKeptBytes)
	if errors.Is(err, os.ErrNotExist) {
		return k.kept
	}
	var saved map[string]string
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err != nil {
		w.log.Error("the record of kept images is not readable; starting a new one", "err", err)
		return k.kept
	}
	for key, id := range saved {
		app, ver, ok := strings.Cut(key, "/")
		if ok && apps.ValidApp(app) && apps.ValidVersion(ver) && apps.ValidImage(id) {
			k.kept[key] = id
		}
	}
	return k.kept
}

func (w *Worker) saveKeptLocked() error {
	data, err := json.Marshal(w.images.kept)
	if err != nil {
		return err
	}
	tmp := w.keptPath() + ".new"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, w.keptPath())
}

func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return data, err
}

// imageKept tells whether a version keeps the image.
func (w *Worker) imageKept(id string) bool {
	w.images.mu.Lock()
	defer w.images.mu.Unlock()
	for _, v := range w.keptLocked() {
		if v == id {
			return true
		}
	}
	return false
}

// keptByApp returns the images the versions of app keep.
func (w *Worker) keptByApp(app string) []string {
	w.images.mu.Lock()
	defer w.images.mu.Unlock()
	var out []string
	for k, id := range w.keptLocked() {
		if strings.HasPrefix(k, app+"/") {
			out = append(out, id)
		}
	}
	return out
}

// releaseImage forgets the image a version keeps; it returns it, or "".
func (w *Worker) releaseImage(app, ver string) (string, error) {
	w.images.mu.Lock()
	defer w.images.mu.Unlock()
	kept := w.keptLocked()
	id, ok := kept[keptKey(app, ver)]
	if !ok {
		return "", nil
	}
	delete(kept, keptKey(app, ver))
	if err := w.saveKeptLocked(); err != nil {
		kept[keptKey(app, ver)] = id
		return "", fmt.Errorf("saving the record of kept images: %w", err)
	}
	w.log.Info("image no longer kept", "app", app, "version", ver, "image", id)
	return id, nil
}

// addKept fills in Image.Kept.
func (w *Worker) addKept(imgs []apps.Image) {
	w.images.mu.Lock()
	defer w.images.mu.Unlock()
	by := map[string][]string{}
	for k, id := range w.keptLocked() {
		by[id] = append(by[id], k)
	}
	for i := range imgs {
		imgs[i].Kept = by[imgs[i].ID]
		slices.Sort(imgs[i].Kept)
	}
}

// LoadVersionImage receives the image of a version, checks it, loads it
// and keeps it for the version.
func (w *Worker) LoadVersionImage(ctx context.Context, app, ver string, body io.Reader) (apps.Image, error) {
	if err := checkNames(app, ver); err != nil {
		return apps.Image{}, err
	}
	if err := w.available(); err != nil {
		return apps.Image{}, err
	}
	loader, ok := w.cfg.Runtime.(ImageLoader)
	if !ok {
		return apps.Image{}, errorf(statusUnavailable, "this app service cannot load images")
	}
	if !w.images.load.TryLock() {
		return apps.Image{}, errorf(statusTooMany, "another image is being loaded; try again in a moment")
	}
	defer w.images.load.Unlock()
	// A version's image is never replaced: what runs, or was checked to
	// run, under a version stays what it is. A new image is a new version.
	if err := w.versionTaken(app, ver); err != nil {
		return apps.Image{}, err
	}

	dir := w.path(dirImages, incomingDir)
	// Whatever an interrupted load left.
	_ = os.RemoveAll(dir)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return apps.Image{}, err
	}
	// The archive arrives unpacked, as a folder Podman loads as it is
	// (appimage.Unpack): Podman would otherwise unpack an archive into its
	// temporary folder first, which takes the image's size once more.
	layout := filepath.Join(dir, "oci")
	defer os.RemoveAll(dir)
	if err := os.Mkdir(layout, 0o700); err != nil {
		return apps.Image{}, err
	}
	root, err := os.OpenRoot(layout)
	if err != nil {
		return apps.Image{}, err
	}
	info, err := appimage.Unpack(root, body, appimage.Limits{
		MaxBytes: apps.MaxImageArchiveBytes, MaxLayers: apps.MaxImageLayers, Architecture: runtime.GOARCH,
	})
	if cerr := root.Close(); err == nil {
		err = cerr
	}
	switch {
	case errors.Is(err, appimage.ErrTooLarge):
		return apps.Image{}, errorf(statusTooLarge, "the image archive is larger than %d MB", apps.MaxImageArchiveBytes>>20)
	case appimage.IsInvalid(err):
		return apps.Image{}, errorf(statusBadRequest, "%v", err)
	case diskFull(err):
		return apps.Image{}, errorf(statusNoSpace, "there is no room for the image in the images area; remove versions first")
	case err != nil:
		return apps.Image{}, err
	}
	if info.Bytes > w.cfg.AppImagesBytes {
		return apps.Image{}, errorf(statusNoSpace, "the image takes %d MB, more than the %d MB an app may use", info.Bytes>>20, w.cfg.AppImagesBytes>>20)
	}
	had, err := w.cfg.Runtime.HasImage(ctx, info.ID)
	if err != nil {
		return apps.Image{}, err
	}
	if !had {
		if out, err := loader.LoadImage(ctx, layout); err != nil {
			detail := sandbox.PodmanDetail(err)
			w.log.Warn("loading an image failed", "app", app, "version", ver, "image", info.ID, "err", err, "detail", detail, "output", out)
			// Podman names the reason of each format it tried on lines
			// of their own, after the first.
			if diskFull(err) || strings.Contains(detail, "no space left") || strings.Contains(detail, "quota exceeded") {
				w.pruneImage(context.WithoutCancel(ctx), info.ID)
				return apps.Image{}, errorf(statusNoSpace, "there is no room for the image in the images area; remove versions first")
			}
			w.pruneImage(context.WithoutCancel(ctx), info.ID)
			return apps.Image{}, errorf(statusBadRequest, "the image could not be loaded")
		}
		if has, err := w.cfg.Runtime.HasImage(ctx, info.ID); err != nil || !has {
			return apps.Image{}, fmt.Errorf("the loaded image %s is not there (%v)", info.ID, err)
		}
	}
	os.RemoveAll(dir)

	// The images the app's versions keep or run, with this one, must fit
	// into its share; else this one goes again.
	// Again, now that the image is here: the version may have been run
	// while it arrived. (images.mu, then mu: never the other way round.)
	w.images.mu.Lock()
	kept := w.keptLocked()
	_, taken := kept[keptKey(app, ver)]
	w.mu.Lock()
	_, known := w.versions[key{app, ver}]
	w.mu.Unlock()
	taken = taken || known
	if !taken {
		kept[keptKey(app, ver)] = info.ID
	}
	w.images.mu.Unlock()
	if taken {
		if !had {
			w.pruneImage(context.WithoutCancel(ctx), info.ID)
		}
		return apps.Image{}, errorf(statusConflict, "version %s of %s has an image already", ver, app)
	}
	if err := w.checkImageBudget(ctx, app, ver, info.ID); err != nil {
		w.images.mu.Lock()
		delete(kept, keptKey(app, ver))
		w.images.mu.Unlock()
		if !had {
			w.pruneImage(context.WithoutCancel(ctx), info.ID)
		}
		return apps.Image{}, err
	}
	w.images.mu.Lock()
	err = w.saveKeptLocked()
	if err != nil {
		delete(kept, keptKey(app, ver))
	}
	w.images.mu.Unlock()
	if err != nil {
		return apps.Image{}, fmt.Errorf("saving the record of kept images: %w", err)
	}
	w.log.Info("image loaded and kept", "app", app, "version", ver, "image", info.ID, "archive_bytes", info.Bytes, "layers", info.Layers)
	img := apps.Image{ID: info.ID}
	if imgs, err := w.cfg.Runtime.Images(ctx); err == nil {
		for _, i := range imgs {
			if i.ID == info.ID {
				img = i
			}
		}
	}
	one := []apps.Image{img}
	w.addKept(one)
	return one[0], nil
}

func diskFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

// keptImages adds the images the versions of app keep to used (for the
// app's share of the images area).
func (w *Worker) keptImages(app string, used map[string]bool) {
	for _, id := range w.keptByApp(app) {
		used[id] = true
	}
}

const statusTooLarge = 413

// handleImage is PUT /apps/{app}/{version}/image. The archive may take a
// while to arrive and load: the server's deadlines are lifted for it, the
// size is bounded.
func (w *Worker) handleImage(rw http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(rw)
	_ = rc.SetReadDeadline(time.Now().Add(loadDeadline))
	_ = rc.SetWriteDeadline(time.Now().Add(loadDeadline))
	body := http.MaxBytesReader(rw, r.Body, apps.MaxImageArchiveBytes+1<<20)
	img, err := w.LoadVersionImage(r.Context(), r.PathValue("app"), r.PathValue("version"), body)
	reply(rw, img, err)
}

// loadDeadline bounds receiving and loading one image.
const loadDeadline = 30 * time.Minute

// versionTaken refuses a version that keeps an image or that the service
// runs (or knows) already.
func (w *Worker) versionTaken(app, ver string) error {
	w.images.mu.Lock()
	_, kept := w.keptLocked()[keptKey(app, ver)]
	w.images.mu.Unlock()
	w.mu.Lock()
	_, known := w.versions[key{app, ver}]
	w.mu.Unlock()
	if kept || known {
		return errorf(statusConflict, "version %s of %s has an image already; an image is handed over for a new version only", ver, app)
	}
	return nil
}
