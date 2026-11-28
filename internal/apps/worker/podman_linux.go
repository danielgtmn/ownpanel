//go:build linux

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// Podman runs apps with rootless Podman through its command line. Every
// argument is fixed text, a number, a validated name or ID, or a path the
// service made itself (runArgs); the variables of an app are in a file the
// runtime reads, never on a command line. Podman's configuration files are
// the service's own (written at Check), and it runs without an API socket.
type Podman struct {
	// Bin is the podman command (default /usr/bin/podman).
	Bin string
	// Home is the app user's home, RunDir its XDG_RUNTIME_DIR (0700).
	Home, RunDir string
	// Work is the app disk; images live in its images area.
	Work string
	Log  *slog.Logger

	cgroups *sandbox.Cgroups
}

func (p *Podman) base() *sandbox.Podman {
	return &sandbox.Podman{
		Bin: p.Bin, Home: p.Home, RunDir: p.RunDir,
		Storage: filepath.Join(p.Work, dirImages, "storage"),
		TmpDir:  filepath.Join(p.Work, dirImages, "tmp"),
		Service: "app service", LogDriver: "k8s-file",
	}
}

func (p *Podman) podman(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	b := p.base()
	// In the images area (made by the service after Check), so what
	// Podman unpacks counts against its quota.
	if _, err := os.Stat(filepath.Dir(b.TmpDir)); err == nil {
		_ = os.MkdirAll(b.TmpDir, 0o700)
	}
	return b.Run(ctx, timeout, args...)
}

// Check implements Runtime.
func (p *Podman) Check(ctx context.Context, maxApps int) (RuntimeInfo, error) {
	info := RuntimeInfo{CPUs: runtime.NumCPU(), MemoryBytes: sandbox.MemTotal()}
	b := p.base()
	if _, err := os.Stat(b.Binary()); err != nil {
		return info, unavailable(apps.UnavailableRuntime, "podman is not installed (%s is missing)", b.Binary())
	}
	// First, before podman starts a process of its own (see
	// sandbox.DelegateCgroups).
	if p.cgroups == nil {
		cg, err := sandbox.DelegateCgroups("app service", "apps")
		if err != nil {
			return info, unavailable(apps.UnavailableLimits, "%v", err)
		}
		p.cgroups = cg
	}
	if err := b.WriteConfig(); err != nil {
		return info, unavailable(apps.UnavailableRuntime, "writing podman's configuration: %v", err)
	}
	version, err := b.Version(ctx)
	if err != nil {
		return info, unavailable(apps.UnavailableRuntime, "%v", err)
	}
	info.Name = "podman " + version
	if !sandbox.AtLeast(version, apps.MinRuntime) {
		return info, unavailable(apps.UnavailableRuntime, "podman %s is too old; apps need %d.%d or newer", version, apps.MinRuntime[0], apps.MinRuntime[1])
	}
	// Every app gets a range of subordinate ids of its own (runArgs).
	n, err := b.SubordinateIDs(ctx)
	if err != nil {
		return info, unavailable(apps.UnavailableRuntime, "%v", err)
	}
	if need := int64(maxApps) * IDsPerApp; n < need {
		return info, unavailable(apps.UnavailableRuntime, "the app user has %d subordinate user ids (/etc/subuid); %d apps need %d", n, maxApps, need)
	}
	p.tighten()
	return info, nil
}

// tighten takes the bits for others off the files Podman leaves in the top
// of its storage: its database of containers (with their variables) and
// its lock files, which it makes 0644 whatever the umask. The folders above
// them must stay traversable for the apps' id ranges (Podman makes them
// 0711, so an app's root can reach its copy of the image), so these files
// themselves must not be readable. The folders of each container and layer
// are 0700 already.
func (p *Podman) tighten() {
	storage := p.base().Storage
	for _, dir := range []string{storage, filepath.Join(storage, "overlay-containers"), filepath.Join(storage, "overlay-images"), filepath.Join(storage, "overlay-layers"), filepath.Join(storage, "libpod")} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 == 0 {
				continue
			}
			if err := os.Chmod(filepath.Join(dir, e.Name()), info.Mode().Perm()&0o700); err != nil {
				p.Log.Warn("making a file of podman private", "file", e.Name(), "err", err)
			}
		}
	}
}

// psEntry is what the service reads of `podman ps --format json`.
type psEntry struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	State  string            `json:"State"`
	Labels map[string]string `json:"Labels"`
}

// Containers implements Runtime.
func (p *Podman) Containers(ctx context.Context) ([]Container, error) {
	out, err := p.podman(ctx, time.Minute, "ps", "--all", "--format", "json", "--filter", "label="+labelApp)
	if err != nil {
		return nil, err
	}
	var list []psEntry
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("podman ps: unreadable answer: %v", err)
	}
	cs := make([]Container, 0, len(list))
	for _, e := range list {
		if len(e.Names) == 0 {
			continue
		}
		cs = append(cs, Container{
			Name: e.Names[0], ID: e.ID, App: e.Labels[labelApp], Version: e.Labels[labelVersion],
			Running: e.State == "running",
		})
	}
	return cs, nil
}

// Start implements Runtime.
func (p *Podman) Start(ctx context.Context, s Start) error {
	if p.cgroups == nil {
		return errors.New("the control groups for apps are not set up")
	}
	for _, f := range []string{s.LogPath, s.EnvFile} {
		if !sandbox.InDir(p.Work, f) || strings.ContainsAny(f, ":,=") {
			return fmt.Errorf("%s is not a file of the app disk", f)
		}
	}
	if s.Name != containerName(s.App, s.Version) || !apps.ValidApp(s.App) || !apps.ValidVersion(s.Version) || !apps.ValidImage(s.Image) {
		return errors.New("the app's names are not valid")
	}
	// A control group of its own per version, below the service's: its
	// memory.events tell whether the kernel stopped it at its memory
	// limit (Ended), and Stop removes it by its exact name.
	p.cgroups.KillTree(s.Name)
	if _, err := p.podman(ctx, 2*time.Minute, runArgs(s, p.cgroups.Parent+"/"+s.Name)...); err != nil {
		p.remove(s.Name)
		var pe *sandbox.PodmanError
		if errors.As(err, &pe) {
			return errors.New(pe.Msg)
		}
		return err
	}
	p.tighten()
	return nil
}

// Ended implements Runtime.
func (p *Podman) Ended(ctx context.Context, name string) (Ended, error) {
	out, err := p.podman(ctx, time.Minute, "inspect", "--type", "container", "--format", "{{.State.OOMKilled}} {{.State.ExitCode}}", "--", name)
	if err != nil {
		return Ended{ExitCode: -1}, err
	}
	var e Ended
	var oom string
	if _, err := fmt.Sscan(string(out), &oom, &e.ExitCode); err != nil {
		return Ended{ExitCode: -1}, err
	}
	// Podman does not notice the kernel's OOM killer for a container that
	// runs detached; the version's control group does.
	e.OutOfMemory = oom == "true" || p.cgroups.OOMKills(name) > 0
	return e, nil
}

// Stop implements Runtime: the app gets SIGTERM and 10 seconds, then
// everything of it is killed, its container removed, and every process
// left in its control group killed at once (cgroup.kill).
func (p *Podman) Stop(ctx context.Context, name string) error {
	if _, err := p.podman(ctx, time.Minute, "stop", "--ignore", "--time", "10", "--", name); err != nil {
		p.Log.Warn("stopping an app", "container", name, "err", err)
	}
	if err := p.remove(name); err != nil {
		return err
	}
	p.cgroups.KillTree(name)
	return nil
}

func (p *Podman) remove(name string) error {
	_, err := p.podman(context.Background(), time.Minute, "rm", "--force", "--ignore", "--time", "0", "--", name)
	return err
}

type imageEntry struct {
	ID      string `json:"Id"`
	Size    int64  `json:"Size"`
	Created int64  `json:"Created"`
}

// Images implements Runtime.
func (p *Podman) Images(ctx context.Context) ([]apps.Image, error) {
	out, err := p.podman(ctx, time.Minute, "images", "--format", "json")
	if err != nil {
		return nil, err
	}
	var list []imageEntry
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("podman images: unreadable answer: %v", err)
	}
	imgs := make([]apps.Image, 0, len(list))
	for _, e := range list {
		id := "sha256:" + strings.TrimPrefix(e.ID, "sha256:")
		if !apps.ValidImage(id) {
			continue
		}
		img := apps.Image{ID: id, Bytes: e.Size}
		if e.Created > 0 {
			img.CreatedAt = time.Unix(e.Created, 0).UTC().Format(time.RFC3339)
		}
		imgs = append(imgs, img)
	}
	return imgs, nil
}

// HasImage implements Runtime.
func (p *Podman) HasImage(ctx context.Context, id string) (bool, error) {
	if !apps.ValidImage(id) {
		return false, nil
	}
	_, err := p.podman(ctx, time.Minute, "image", "exists", "--", strings.TrimPrefix(id, "sha256:"))
	if err == nil {
		return true, nil
	}
	if sandbox.ExitCode(err) == 1 {
		return false, nil
	}
	return false, err
}

// SetResolvers implements Runtime: the container's resolv.conf (in
// Podman's state of the container, bound into it) is written in place.
func (p *Podman) SetResolvers(ctx context.Context, name string, addrs []netip.Addr) error {
	out, err := p.podman(ctx, time.Minute, "inspect", "--type", "container", "--format", "{{.ResolvConfPath}}", "--", name)
	if err != nil {
		return err
	}
	path := strings.TrimSpace(string(out))
	b := p.base()
	if !sandbox.InDir(b.RunRoot(), path) && !sandbox.InDir(b.Storage, path) {
		return fmt.Errorf("the container's resolv.conf is not where it should be: %s", path)
	}
	var text strings.Builder
	text.WriteString("search .\n")
	for _, a := range addrs {
		text.WriteString("nameserver " + a.String() + "\n")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(text.String()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// RemoveTree implements Runtime: inside the app user's namespace, where it
// is root over the files of every id its containers used.
func (p *Podman) RemoveTree(ctx context.Context, dir string) error {
	if !sandbox.InDir(p.Work, dir) {
		return fmt.Errorf("refusing to remove %s: not on the app disk", dir)
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if _, err := p.podman(ctx, 10*time.Minute, "unshare", "rm", "-rf", "--one-file-system", "--", dir); err != nil {
		if rerr := os.RemoveAll(dir); rerr != nil {
			return fmt.Errorf("%v; %v", err, rerr)
		}
	}
	return nil
}

// LoadImage loads an image archive (as `podman save` writes it) into the
// service's store and returns what Podman said. It is for tests and for
// administrators until images are built on the server (#142): it runs as
// the app user, outside the service, and the panel cannot reach it.
func (p *Podman) LoadImage(ctx context.Context, file string) (string, error) {
	if _, err := os.Stat(filepath.Join(p.Work, dirImages)); err != nil {
		return "", fmt.Errorf("the app disk is not ready (%v): is the app service running?", err)
	}
	b := p.base()
	if err := b.WriteConfig(); err != nil {
		return "", err
	}
	out, err := p.podman(ctx, 30*time.Minute, "load", "--quiet", "--input", file)
	p.tighten()
	return strings.TrimSpace(string(out)), err
}
