package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/appimage"
	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/build/presets"
)

// App images (#142). An image build runs in its slot like any build: the
// source tree is the build context in the slot's workspace, and the
// image store of the build (base images, layers, the finished image) is a
// folder of the slot too, so the slot's quota bounds everything the build
// writes and nothing of it reaches another build. Every step of the
// Dockerfile runs in a container with the limits, the network rules and
// the system call filter of every build. The finished image is written as
// an OCI archive to the results area, checked like the app service checks
// it, and the slot is emptied as after every build.

// ImageBuilder builds images; the real runtime (*Podman) has it.
type ImageBuilder interface {
	BuildImage(ctx context.Context, r ImageRun) (ImageResult, error)
}

// ImageRun is one image build for the runtime. Every path is the worker's
// own.
type ImageRun struct {
	ID uint64
	// Context is the build context (the workspace), Dockerfile the file
	// to build (in the workspace, or the preset's in Control).
	Context, Dockerfile string
	// Bases are the images the Dockerfile builds on, references to
	// registries (build.ParseDockerfile). The runtime fetches them first,
	// refuses one with ONBUILD triggers, and builds without fetching more.
	Bases []string
	// Store is the build's own image store (in the slot), Control its
	// control folder (the secrets, one file each).
	Store, Control string
	// Secrets are the names of the files in Control/secrets.
	Secrets []string
	// Archive is where the finished image is written.
	Archive   string
	Limits    build.Limits
	Resolvers []netip.Addr
	Output    io.Writer
}

// ImageResult is how an image build ended.
type ImageResult struct {
	ExitCode    int
	OutOfMemory bool
	Killed      bool
	// ImageID and ImageBytes describe the image (after success);
	// TooLarge: it was larger than build.MaxImageBytes, or its archive
	// than build.MaxImageArchiveBytes, and was not written.
	ImageID    string
	ImageBytes int64
	// ImageConfig is the image's configuration as the runtime holds it
	// (its digest is ImageID): an image in Docker's format is saved with
	// its configuration rewritten for the OCI format, under another ID.
	ImageConfig []byte
	TooLarge    bool
	// Refused says for people why a base image was not used.
	Refused string
	// BaseDigests are the digests the registries gave for Bases
	// ("sha256:…"), by reference, as far as the runtime reports them.
	BaseDigests map[string]string
}

func (w *Worker) imagePath(id uint64) string {
	return w.path(dirResults, fmt.Sprintf("%d.image.tar", id))
}

// executeImage is execute for an image build, from the unpacked workspace
// on.
func (w *Worker) executeImage(ctx context.Context, j *job, ws, ctl string, resolvers []netip.Addr, base build.Image, logf *logFile) outcome {
	spec := j.spec
	builder, ok := w.cfg.Runtime.(ImageBuilder)
	if !ok {
		return failed(build.ReasonInternal, "this build service cannot build app images")
	}
	w.mu.Lock()
	noIsolation := w.noIsolation
	w.mu.Unlock()
	if noIsolation != "" {
		return failed(build.ReasonInternal, "app images cannot be built on this server: the build service cannot isolate them (see its log)")
	}
	if err := readableTree(ws); err != nil {
		w.log.Error("preparing an image build", "build", spec.ID, "err", err)
		return failed(build.ReasonInternal, "the image build could not be prepared")
	}
	dockerfile, recipe, bases, err := w.imageRecipe(ws, ctl, spec, base, logf)
	if err != nil {
		var ae *presets.AppError
		switch {
		case build.IsDockerfileError(err), errors.As(err, &ae):
			return failed(build.ReasonImage, "%v", err)
		default:
			w.log.Error("preparing an image build", "build", spec.ID, "err", err)
			return failed(build.ReasonInternal, "the image build could not be prepared")
		}
	}
	w.mu.Lock()
	j.recipe = recipe
	w.mu.Unlock()

	// Every variable is a secret of the build (a file read with RUN
	// --mount=type=secret), never a build argument, which would be kept in
	// the image's history.
	secretDir := filepath.Join(ctl, "secrets")
	if err := os.Mkdir(secretDir, 0o700); err != nil {
		return failed(build.ReasonInternal, "the build could not be prepared")
	}
	var names []string
	for _, vars := range []map[string]string{spec.Env, spec.Secrets} {
		for name, value := range vars {
			if err := os.WriteFile(filepath.Join(secretDir, name), []byte(value), 0o600); err != nil {
				return failed(build.ReasonInternal, "the build could not be prepared")
			}
			names = append(names, name)
		}
	}
	slices.Sort(names)
	store := filepath.Join(filepath.Dir(ws), "store")
	if err := os.Mkdir(store, 0o700); err != nil {
		return failed(build.ReasonInternal, "the build folder could not be prepared")
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(j.limits.Seconds)*time.Second)
	defer cancel()
	go w.watch(runCtx, j, cancel)

	mask := newMasker(logf, mergeSecrets(spec))
	seen := &fullDetector{w: mask}
	res, err := builder.BuildImage(runCtx, ImageRun{
		ID: spec.ID, Context: ws, Dockerfile: dockerfile, Bases: bases, Store: store, Control: ctl,
		Secrets: names, Archive: w.imagePath(spec.ID), Limits: j.limits,
		Resolvers: resolvers, Output: seen,
	})
	_ = mask.Flush()
	_ = os.RemoveAll(secretDir)
	if err != nil {
		os.Remove(w.imagePath(spec.ID))
		if isDiskFull(err) {
			return failed(build.ReasonInternal, "there is no room to keep the image; fetch or remove finished builds")
		}
		w.log.Error("building an image", "build", spec.ID, "err", err)
		return failed(build.ReasonInternal, "the image could not be built")
	}
	if res.Killed {
		os.Remove(w.imagePath(spec.ID))
		return w.killed(runCtx, j, true)
	}
	if res.Refused != "" {
		return failed(build.ReasonImage, "%s", res.Refused)
	}
	if res.OutOfMemory {
		return failed(build.ReasonMemory, "the build used more than its %d MB of memory and was stopped", j.limits.MemoryBytes>>20)
	}
	if res.ExitCode != 0 {
		if w.full(ws) || seen.full {
			return outcome{state: build.StateFailed, reason: build.ReasonDisk, exitCode: res.ExitCode,
				message: fmt.Sprintf("the build ran out of disk space (%d MB for a build, its image included)", w.cfg.WorkspaceBytes>>20)}
		}
		return outcome{state: build.StateFailed, reason: build.ReasonExit, exitCode: res.ExitCode,
			message: fmt.Sprintf("the image build failed with exit code %d", res.ExitCode)}
	}
	if res.TooLarge {
		os.Remove(w.imagePath(spec.ID))
		return failed(build.ReasonImage, "the image is larger than allowed (%d MB unpacked, %d MB as an archive)", build.MaxImageBytes>>20, build.MaxImageArchiveBytes>>20)
	}
	return w.checkImage(j, res)
}

// checkImage checks the archive the way the app service will, so a build
// whose image would be refused fails here, with its log.
func (w *Worker) checkImage(j *job, res ImageResult) outcome {
	id := j.spec.ID
	f, err := os.Open(w.imagePath(id))
	if err != nil {
		return failed(build.ReasonInternal, "the image could not be stored")
	}
	defer f.Close()
	info, err := appimage.Copy(io.Discard, f, appimage.Limits{MaxBytes: build.MaxImageArchiveBytes, MaxLayers: build.MaxImageLayers})
	if err == nil && info.ID != res.ImageID && !sameImage(info, res) {
		err = errors.New("the archive holds another image than was built")
	}
	if err != nil {
		os.Remove(w.imagePath(id))
		if errors.Is(err, appimage.ErrTooLarge) {
			return failed(build.ReasonImage, "the image is larger than %d MB as an archive", build.MaxImageArchiveBytes>>20)
		}
		if appimage.IsInvalid(err) && strings.Contains(err.Error(), "layers") {
			return failed(build.ReasonImage, "%v", err)
		}
		w.log.Error("checking the image archive", "build", id, "err", err)
		return failed(build.ReasonInternal, "the image could not be stored")
	}
	digest := ""
	if j.spec.FromImage() {
		// The digest that was pinned is the one the runtime checked;
		// otherwise the one the registry gave for the tag.
		digest = build.PinnedDigest(j.spec.From)
		if digest == "" {
			digest = res.BaseDigests[j.spec.From]
		}
		if !build.ImageIDRe.MatchString(digest) {
			os.Remove(w.imagePath(id))
			w.log.Error("a ready-made image without a digest", "build", id)
			return failed(build.ReasonInternal, "the registry gave no digest for the image")
		}
	}
	w.mu.Lock()
	j.imageID, j.imageBytes, j.imageArchive, j.imagePorts = info.ID, res.ImageBytes, info.Bytes, info.Ports
	j.fromDigest = digest
	w.mu.Unlock()
	return outcome{state: build.StateSucceeded}
}

// sameImage: the archive holds the image that was built, saved under
// another ID because its configuration (in Docker's format) was rewritten
// for the OCI format. The configuration the runtime reported must be the
// one with the built image's ID, and the archive's must say the same in
// the OCI format: the same layers, settings and history. The build's image
// is then the archive's, the ID the app service will load it under.
func sameImage(info appimage.Info, res ImageResult) bool {
	sum := sha256.Sum256(res.ImageConfig)
	return res.ImageConfig != nil && "sha256:"+hex.EncodeToString(sum[:]) == res.ImageID &&
		appimage.SameConfig(info.Config, res.ImageConfig)
}

// imageRecipe finds what the image is built from: a ready-made image
// (spec.From) as a Dockerfile of one FROM line, else the Dockerfile in the
// site's folder (spec.Folder), else the one at the root of the tree,
// checked, or the Dockerfile of a preset, written to the control folder.
// The context is the whole tree in every case.
func (w *Worker) imageRecipe(ws, ctl string, spec build.Spec, base build.Image, logf *logFile) (dockerfile, recipe string, bases []string, err error) {
	root, err := os.OpenRoot(ws)
	if err != nil {
		return "", "", nil, err
	}
	defer root.Close()
	if spec.From != "" {
		// A ready-made image: a Dockerfile of one line, checked like any.
		text := build.FromDockerfile(spec.From)
		df, err := build.ParseDockerfile([]byte(text))
		if err != nil {
			return "", "", nil, err
		}
		path := filepath.Join(ctl, "Dockerfile")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			return "", "", nil, err
		}
		logf.Note("Fetching the ready-made image " + spec.From + ".")
		return path, build.RecipeImage, df.Bases, nil
	}
	// The runtime opens the file by its path: no folder on the way to it
	// may be a link, so the path is the file that was checked.
	type candidate struct{ dir, file string }
	var cands []candidate
	switch {
	case spec.Dockerfile != "":
		dir, file := path.Split(spec.Dockerfile)
		dir = strings.TrimSuffix(dir, "/")
		if dir != "" {
			if err := plainFolder(root, dir); err != nil {
				if de := (*build.DockerfileError)(nil); errors.As(err, &de) && de.Missing {
					return "", "", nil, &build.DockerfileError{Msg: "the chosen Dockerfile " + spec.Dockerfile + " is not in the repository"}
				}
				return "", "", nil, err
			}
		} else {
			dir = "."
		}
		cands = []candidate{{dir, file}}
	case spec.Folder != "":
		if err := plainFolder(root, spec.Folder); err != nil {
			return "", "", nil, err
		}
		for _, dir := range []string{spec.Folder, "."} {
			for _, file := range build.DockerfileNames {
				cands = append(cands, candidate{dir, file})
			}
		}
	default:
		for _, file := range build.DockerfileNames {
			cands = append(cands, candidate{".", file})
		}
	}
	for _, c := range cands {
		name := path.Join(c.dir, c.file)
		fi, err := root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			if spec.Dockerfile != "" {
				return "", "", nil, &build.DockerfileError{Msg: "the chosen Dockerfile " + spec.Dockerfile + " is not in the repository"}
			}
			continue
		}
		if err != nil {
			return "", "", nil, err
		}
		if !fi.Mode().IsRegular() {
			return "", "", nil, &build.DockerfileError{Msg: name + " is not a plain file"}
		}
		f, err := root.Open(name)
		if err != nil {
			return "", "", nil, err
		}
		data, err := io.ReadAll(io.LimitReader(f, build.MaxDockerfileBytes+1))
		f.Close()
		if err != nil {
			return "", "", nil, err
		}
		df, err := build.ParseDockerfile(data)
		if err != nil {
			return "", "", nil, err
		}
		if c.dir == "." {
			logf.Note(fmt.Sprintf("Building the image from the site's %s.", name))
		} else {
			logf.Note(fmt.Sprintf("Building the image from %s, from the top of the repository.", name))
		}
		return filepath.Join(ws, filepath.FromSlash(name)), build.RecipeDockerfile, df.Bases, nil
	}
	app, err := presets.DetectApp(root.FS(), w.cfg.Images, spec.Preset)
	if err != nil {
		return "", "", nil, err
	}
	app.Image = base.Name
	var names []string
	for _, vars := range []map[string]string{spec.Env, spec.Secrets} {
		for name := range vars {
			names = append(names, name)
		}
	}
	text, err := presets.AppDockerfile(app, base.Ref, nil, names)
	if err != nil {
		return "", "", nil, err
	}
	path := filepath.Join(ctl, "Dockerfile")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return "", "", nil, err
	}
	note := fmt.Sprintf("The site has no Dockerfile: building the image as %s with %s on %s.", app.Name, app.PackageManager, base.Name)
	for _, n := range app.Notes {
		note += "\n" + n
	}
	logf.Note(note + "\nThe Dockerfile used:\n" + text)
	return path, app.Preset, []string{base.Ref}, nil
}

// plainFolder checks that folder (clean, see build.CleanFolder) is a
// folder of the tree, each part a real folder and none a link.
func plainFolder(root *os.Root, folder string) error {
	cur := ""
	for _, part := range strings.Split(folder, "/") {
		cur = path.Join(cur, part)
		fi, err := root.Lstat(cur)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return &build.DockerfileError{Msg: "the site's folder " + folder + " is not in the repository", Missing: true}
		case err != nil:
			return err
		case fi.Mode()&fs.ModeSymlink != 0:
			return &build.DockerfileError{Msg: cur + " is a link; the site's folder must be a real folder"}
		case !fi.IsDir():
			return &build.DockerfileError{Msg: cur + " is not a folder"}
		}
	}
	return nil
}

func mergeSecrets(spec build.Spec) map[string]string {
	out := map[string]string{}
	for k, v := range spec.Secrets {
		out[k] = v
	}
	return out
}

// ImageArchive opens the image of a successful image build for its one
// hand-over. Only one request at a time gets it (a second one answers 409
// while the first sends); done must be called once the sending ended,
// with whether all of it was sent: then the archive is removed and no
// later request gets it. A hand-over that broke off may be tried again.
func (w *Worker) ImageArchive(id uint64) (f *os.File, done func(sent bool), err error) {
	w.mu.Lock()
	j, err := w.get(id)
	switch {
	case err != nil:
	case j.state != build.StateSucceeded || !j.spec.IsImage():
		err = errorf(statusConflict, "build %d has no image (it is %s)", id, j.state)
	case j.imageSent:
		err = errorf(statusConflict, "the image of build %d was handed over already", id)
	case j.imageServing:
		err = errorf(statusConflict, "the image of build %d is being handed over", id)
	default:
		j.imageServing = true
	}
	w.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	release := func(sent bool) {
		w.mu.Lock()
		j.imageServing = false
		j.imageSent = j.imageSent || sent
		w.mu.Unlock()
		if sent {
			os.Remove(w.imagePath(id))
		}
	}
	f, err = os.Open(w.imagePath(id))
	if err != nil {
		release(false)
		return nil, nil, err
	}
	return f, release, nil
}

// readableTree gives the unpacked tree the modes it had in the archive
// for everyone (files 0644 or 0755, folders 0755) instead of the service's
// umask (0077): COPY keeps them, and an image's files must be readable by
// the user the app runs as. The slot around the tree stays the service's
// alone. Links are left as they are (and never followed).
func readableTree(ws string) error {
	root, err := os.OpenRoot(ws)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return root.Chmod(name, 0o755)
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if info.Mode()&0o100 != 0 {
				mode = 0o755
			}
			return root.Chmod(name, mode)
		}
		return nil
	})
}

// fullDetector notices when the runtime says the disk is full: the space
// is free again once it has removed what the failed step wrote, so the
// quota alone does not tell afterwards.
type fullDetector struct {
	w    io.Writer
	tail []byte
	full bool
}

func (d *fullDetector) Write(p []byte) (int, error) {
	if !d.full {
		d.tail = append(d.tail, p...)
		if len(d.tail) > 8<<10 {
			d.tail = d.tail[len(d.tail)-(4<<10):]
		}
		low := strings.ToLower(string(d.tail))
		d.full = strings.Contains(low, "no space left on device") || strings.Contains(low, "disk quota exceeded")
	}
	return d.w.Write(p)
}

// hasOnBuild tells whether an image's configuration (as its registry sent
// it) has ONBUILD triggers. Those come from the image, not the Dockerfile,
// so the check of the Dockerfile never saw them: an image with triggers
// is not used. A configuration that cannot be read counts as having them.
func hasOnBuild(config []byte) bool {
	var c struct {
		Config struct {
			OnBuild []string `json:"OnBuild"`
		} `json:"config"`
		ContainerConfig struct {
			OnBuild []string `json:"OnBuild"`
		} `json:"container_config"`
	}
	if err := json.Unmarshal(config, &c); err != nil {
		return true
	}
	return len(c.Config.OnBuild) > 0 || len(c.ContainerConfig.OnBuild) > 0
}

// IsolationChecker tells whether the image builds of a slot can be
// isolated (isolate.go); the real runtime has it.
type IsolationChecker interface {
	CheckIsolation(ctx context.Context, slot string) error
}

// checkIsolation tries the isolated view once when the service prepares:
// without it, image builds are refused (static builds do not need it).
func (w *Worker) checkIsolation(ctx context.Context) {
	c, ok := w.cfg.Runtime.(IsolationChecker)
	if !ok {
		return
	}
	err := c.CheckIsolation(ctx, w.slotDir(0))
	w.mu.Lock()
	w.noIsolation = ""
	if err != nil {
		w.noIsolation = err.Error()
	}
	w.mu.Unlock()
	if err != nil {
		w.log.Error("image builds are unavailable: their isolated view cannot be made", "err", err)
	}
}
