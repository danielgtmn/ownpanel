//go:build linux

package worker

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/appimage"
	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// Image builds with rootless Podman (`podman build`, Buildah inside).
//
// Every process of the build, Podman's own included, runs in a control
// group of its own below the builds' group, made before Podman starts
// (clone into the group, so nothing escapes it by forking first): its
// memory, processors and processes are the build's limits, and killing the
// group ends everything at once. The containers of the Dockerfile's steps
// get the same limits each, no-new-privileges (Podman 4.9 and newer), the
// shared system call
// filter (no new namespaces) and only these capabilities (inside the
// build user's namespace, as Dockerfiles need them for package managers
// and chown); each step has its own user-space network (slirp4netns
// without the server's loopback) and the build user's packet filter.
// Podman writes into the build's own store in its slot, with its own
// configuration and run root: nothing of another build is in reach.
var imageCaps = "CHOWN,DAC_OVERRIDE,FOWNER,SETGID,SETUID"

// imageNoNewPrivs is the oldest Podman whose builds take no-new-privileges
// (Podman 4.3 of Debian 12 refuses the option for builds; 4.9 of Ubuntu
// 24.04 takes it). Older ones run the steps without it, with the same
// capabilities, filter and limits.
var imageNoNewPrivs = [2]int{4, 9}

// imageGroup is the name of the control group of an image build.
func imageGroup(id uint64) string { return fmt.Sprintf("image-%d", id) }

func (p *Podman) imageStore(r ImageRun) *sandbox.Podman {
	// Everything of Podman's for this build is in the slot, its runtime
	// folder and home included: the isolated view shows nothing else.
	return &sandbox.Podman{
		Bin: p.Bin, Home: filepath.Join(r.Store, "home"), RunDir: filepath.Join(r.Store, "xdg"),
		Storage: filepath.Join(r.Store, "storage"), TmpDir: filepath.Join(r.Store, "tmp"),
		Conf: filepath.Join(r.Store, "conf"), RunRootDir: filepath.Join(r.Store, "run"),
		Service: "build service (image build)", LogDriver: "none", DockerHub: true, Slirp: true,
	}
}

// imageBuildArgs is the command line of `podman build` after the global
// options; tests compare it.
func (p *Podman) imageBuildArgs(r ImageRun, parent, iidFile string) []string {
	l := r.Limits
	args := []string{
		"build",
		"--file", r.Dockerfile,
		"--layers=false",
		"--isolation", "rootless",
		"--network", "private",
		"--pull=never",
		"--format", "oci",
		"--http-proxy=false",
	}
	for _, a := range r.Resolvers {
		args = append(args, "--dns", a.String())
	}
	args = append(args,
		"--dns-search", ".",
		"--cap-drop", "all",
		"--cap-add", imageCaps,
	)
	if sandbox.AtLeast(p.version, imageNoNewPrivs) {
		args = append(args, "--security-opt", "no-new-privileges")
	}
	args = append(args,
		"--security-opt", "seccomp="+p.seccompPath(),
		"--cgroup-parent", parent,
		"--memory", strconv.FormatInt(l.MemoryBytes, 10),
		"--memory-swap", strconv.FormatInt(l.MemoryBytes, 10),
		"--cpu-period", "100000",
		"--cpu-quota", strconv.Itoa(l.CPUMillis*100),
		"--ulimit", "core=0:0",
		"--ulimit", "nofile=65536:65536",
		"--iidfile", iidFile,
	)
	for _, name := range r.Secrets {
		args = append(args, "--secret", "id="+name+",src="+filepath.Join(r.Control, "secrets", name))
	}
	return append(args, r.Context)
}

// errIsolation: the isolated view of the build could not be made.
var errIsolation = errors.New("the isolated view of the image build could not be made (build-isolate exited with " + strconv.Itoa(IsolateFailed) + ")")

// CheckIsolation implements IsolationChecker: build-isolate runs /bin/true
// in the view of slot, with its details on failure.
func (p *Podman) CheckIsolation(ctx context.Context, slot string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := p.base().Command(ctx, append([]string{"unshare", "--"}, IsolateArgs(self, p.Work, slot, p.hidden(), []string{"/bin/true"})...)...)
	cmd.Env = append(cmd.Env, "OWNPANEL_ISOLATE_DETAIL=1")
	var out bytes.Buffer
	cmd.Stdout = &sandbox.LimitedBuffer{B: &out, N: 4 << 10}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

// hidden are the folders the view empties besides the build disk: the
// build service's runtime folder (the panel's socket, the Podman state of
// other builds), its home, and its private /tmp.
func (p *Podman) hidden() []string {
	return []string{filepath.Dir(p.RunDir), p.Home, "/tmp"}
}

// BuildImage implements ImageBuilder.
func (p *Podman) BuildImage(ctx context.Context, r ImageRun) (ImageResult, error) {
	if p.cgroups == nil {
		return ImageResult{}, errors.New("the control groups for builds are not set up")
	}
	for _, dir := range []string{r.Context, r.Dockerfile, r.Store, r.Control, r.Archive} {
		if !p.inWork(dir) || strings.ContainsAny(dir, ":,=\n") {
			return ImageResult{}, fmt.Errorf("%s is not a path of the build disk", dir)
		}
	}
	store := p.imageStore(r)
	self, err := os.Executable()
	if err != nil || !filepath.IsAbs(self) || p.inWork(self) {
		return ImageResult{}, fmt.Errorf("the build service's own program is not known (%v)", err)
	}
	slot := filepath.Dir(r.Store)
	if filepath.Dir(slot) != filepath.Join(p.Work, dirSlots) {
		return ImageResult{}, fmt.Errorf("%s is not in a slot", r.Store)
	}
	for _, d := range []string{store.Storage, store.TmpDir, store.RunRootDir, store.RunDir, store.Home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return ImageResult{}, err
		}
	}
	if err := store.WriteConfig(); err != nil {
		return ImageResult{}, err
	}
	group := imageGroup(r.ID)
	defer func() {
		if err := p.cgroups.KillTree(group); err != nil {
			p.Log.Warn("ending an image build", "build", r.ID, "err", err)
		}
	}()
	// Every Podman command of the build sees only its slot (isolate.go):
	// podman unshare makes it root of the build user's namespace, and
	// ownpaneld build-isolate empties the rest of the build disk, the build
	// service's runtime folder and its home before Podman runs.
	isolated := func(args ...string) []string {
		inner := append(append([]string{store.Binary()}, store.Global()...), args...)
		outer := append(append([]string{store.Binary()}, store.Global()...), "unshare", "--")
		return append(outer, IsolateArgs(self, p.Work, slot, p.hidden(), inner)...)
	}
	procs, err := p.imageCgroup(group, r.Limits)
	if err != nil {
		return ImageResult{}, fmt.Errorf("the control group of the build: %w", err)
	}
	defer procs.Close()
	// Buildah puts each step's container right into the group it is
	// given: a leaf of its own next to Podman's.
	parent := p.parent + "/" + group + "/steps"

	// The images it builds on, fetched first and checked: then the build
	// runs without fetching anything (--pull=never).
	digests := map[string]string{}
	for _, ref := range r.Bases {
		fmt.Fprintf(r.Output, "ownpanel: fetching %s\n", ref)
		pres, err := p.runInGroup(ctx, isolated("pull", "--quiet", "--", ref), store, procs, r.Output)
		if err != nil || pres.Killed || pres.ExitCode != 0 {
			if pres.ExitCode == 0 && !pres.Killed {
				pres.ExitCode = 1
			}
			return pres, err
		}
		out, err := p.outputInGroup(ctx, "image inspect", isolated("image", "inspect", "--format", "{{.ID}} {{.Digest}}", "--", ref), store, procs)
		if err != nil {
			return ImageResult{}, err
		}
		id, digest, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
		if config, err := imageConfig(store.Storage, id); err != nil || hasOnBuild(config) {
			return ImageResult{Refused: fmt.Sprintf("the image %s has ONBUILD triggers (or they could not be read); builds on this server do not run them", ref)}, nil
		}
		if build.ImageIDRe.MatchString(digest) {
			digests[ref] = digest
		}
	}

	// The steps.
	iid := filepath.Join(r.Control, "image-id")
	res, err := p.runInGroup(ctx, isolated(p.imageBuildArgs(r, parent, iid)...), store, procs, r.Output)
	res.BaseDigests = digests
	if err == nil && !res.Killed && p.cgroups.OOMKills(group) > 0 {
		res.OutOfMemory = true
		return res, nil
	}
	if err != nil || res.Killed || res.ExitCode != 0 {
		return res, err
	}
	data, err := os.ReadFile(iid)
	if err != nil {
		return res, fmt.Errorf("the build named no image: %w", err)
	}
	res.ImageID = strings.TrimSpace(string(data))
	if !build.ImageIDRe.MatchString(res.ImageID) {
		return res, errors.New("the build named no valid image")
	}
	// Its configuration as the runtime holds it: saving an image in
	// Docker's format rewrites it for the OCI format, under another ID
	// (checkImage compares the two).
	if res.ImageConfig, err = imageConfig(store.Storage, res.ImageID); err != nil {
		return res, fmt.Errorf("the configuration of the image: %w", err)
	}

	// Its size, then the archive.
	out, err := p.outputInGroup(ctx, "image inspect", isolated("image", "inspect", "--format", "{{.Size}}", res.ImageID), store, procs)
	if err != nil {
		return res, err
	}
	res.ImageBytes, err = strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return res, fmt.Errorf("the size of the image: %w", err)
	}
	if res.ImageBytes > build.MaxImageBytes {
		res.TooLarge = true
		return res, nil
	}
	fmt.Fprintf(r.Output, "\nownpanel: the image is %d MB; writing it for the app service.\n", res.ImageBytes>>20)
	// Podman writes the archive with compressed layers into the build's
	// slot; the archive for the app service gets them uncompressed
	// (appimage.Uncompress), so its size is the image's.
	podmanArchive := filepath.Join(r.Store, "podman-archive.tar")
	sres, err := p.runInGroup(ctx, isolated("save", "--quiet", "--format", "oci-archive", "--output", podmanArchive, res.ImageID), store, procs, r.Output)
	if err != nil {
		return res, err
	}
	if sres.Killed || sres.ExitCode != 0 {
		res.Killed, res.ExitCode = sres.Killed, sres.ExitCode
		if res.ExitCode == 0 && !res.Killed {
			res.ExitCode = 1
		}
		return res, nil
	}
	src, err := os.Open(podmanArchive)
	if err != nil {
		return res, err
	}
	defer src.Close()
	fi, err := src.Stat()
	if err != nil {
		return res, err
	}
	dst, err := os.OpenFile(r.Archive, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return res, err
	}
	_, err = appimage.Uncompress(dst, src, fi.Size(), appimage.Limits{MaxBytes: build.MaxImageArchiveBytes, MaxLayers: build.MaxImageLayers})
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	switch {
	case errors.Is(err, appimage.ErrTooLarge):
		os.Remove(r.Archive)
		res.TooLarge = true
		return res, nil
	case err != nil:
		os.Remove(r.Archive)
		if isFullDir(r.Archive) {
			return res, syscall.EDQUOT
		}
		return res, err
	}
	return res, nil
}

// isFullDir: the results area has (almost) no room left.
func isFullDir(file string) bool {
	u, err := (sandbox.QuotaDisk{}).Usage(filepath.Dir(file))
	return err == nil && u.FreeBytes < 1<<20
}

// imageCgroup makes the build's control group with its limits, and the
// leaf Podman's processes start in; it returns the leaf opened as a
// directory for clone3(CLONE_INTO_CGROUP).
func (p *Podman) imageCgroup(group string, l build.Limits) (*os.File, error) {
	dir := filepath.Join(p.cgroups.Base, p.cgroups.Sub, group)
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, err
	}
	// Podman and Buildah themselves need some room besides the steps.
	mem := l.MemoryBytes + 256<<20
	files := []struct{ name, value string }{
		{"memory.max", strconv.FormatInt(mem, 10)},
		{"memory.swap.max", "0"},
		{"pids.max", strconv.Itoa(l.Processes + 256)},
		{"cpu.max", fmt.Sprintf("%d 100000", l.CPUMillis*100)},
		{"cgroup.subtree_control", "+cpu +memory +pids"},
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f.name), []byte(f.value), 0); err != nil && !(f.name == "memory.swap.max" && errors.Is(err, os.ErrNotExist)) {
			return nil, fmt.Errorf("%s: %w", f.name, err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "steps"), 0o755); err != nil {
		return nil, err
	}
	leaf := filepath.Join(dir, "podman")
	if err := os.Mkdir(leaf, 0o755); err != nil {
		return nil, err
	}
	return os.Open(leaf)
}

// runInGroup runs a podman command whose processes start in the build's
// control group, with the store's environment, and kills the whole group
// when ctx ends.
func (p *Podman) runInGroup(ctx context.Context, argv []string, store *sandbox.Podman, procs *os.File, output io.Writer) (ImageResult, error) {
	return p.runInGroup2(ctx, argv, store, procs, output, output)
}

func (p *Podman) runInGroup2(ctx context.Context, argv []string, store *sandbox.Podman, procs *os.File, stdout, stderr io.Writer) (ImageResult, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = store.Env()
	cmd.Dir = store.RunDir
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = 10 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(procs.Fd()), Setpgid: true}
	if err := cmd.Start(); err != nil {
		return ImageResult{}, err
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	var res ImageResult
	var err error
	select {
	case err = <-waited:
	case <-ctx.Done():
		res.Killed = true
		// Everything of the build at once: Podman, Buildah, the steps.
		_ = os.WriteFile(filepath.Join(filepath.Dir(procs.Name()), "cgroup.kill"), []byte("1"), 0)
		select {
		case err = <-waited:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			err = <-waited
		}
	}
	if err == nil {
		return res, nil
	}
	res.ExitCode = sandbox.ExitCode(err)
	if res.ExitCode < 0 && !res.Killed {
		return res, err
	}
	if res.ExitCode == IsolateFailed && !res.Killed {
		return res, errIsolation
	}
	return res, nil
}

// outputInGroup runs a quick podman command like runInGroup and returns
// what it printed (at most 64 KB); errors carry its first line.
func (p *Podman) outputInGroup(ctx context.Context, what string, argv []string, store *sandbox.Podman, procs *os.File) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var out, errOut bytes.Buffer
	res, err := p.runInGroup2(ctx, argv, store, procs, &sandbox.LimitedBuffer{B: &out, N: 64 << 10}, &sandbox.LimitedBuffer{B: &errOut, N: 4 << 10})
	if err == nil && (res.Killed || res.ExitCode != 0) {
		first, _, _ := strings.Cut(strings.TrimSpace(errOut.String()), "\n")
		err = fmt.Errorf("podman %s: %s", what, first)
	}
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// imageConfig reads an image's configuration as its registry sent it, from
// the build's own store: Podman's inspect shows only the OCI part, without
// ONBUILD. The file is containers/storage's "big data" of the image, named
// by its digest.
func imageConfig(storage, id string) ([]byte, error) {
	id = strings.TrimPrefix(id, "sha256:")
	if !build.ImageIDRe.MatchString("sha256:" + id) {
		return nil, errors.New("not an image ID")
	}
	name := "=" + base64.StdEncoding.EncodeToString([]byte("sha256:"+id))
	f, err := os.Open(filepath.Join(storage, "overlay-images", id, name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 4<<20))
}
