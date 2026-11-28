package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/appimage/appimagetest"
	"github.com/danielgtmn/ownpanel/internal/build"
)

func imageSpec(site string) build.Spec {
	return build.Spec{ID: specID.Add(1), Site: site, Image: "node-22", Kind: build.KindImage}
}

func (e *env) startWith(t *testing.T, s build.Spec, files map[string]string) {
	t.Helper()
	if _, err := e.w.Create(s); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.Source(context.Background(), s.ID, bytes.NewReader(srcTar(t, files)), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.Start(s.ID); err != nil {
		t.Fatal(err)
	}
}

func (e *env) log(t *testing.T, id uint64) string {
	t.Helper()
	var log bytes.Buffer
	if err := e.w.Log(context.Background(), id, 0, false, &log, func() {}); err != nil {
		t.Fatal(err)
	}
	return log.String()
}

func TestImageFromDockerfile(t *testing.T) {
	e := newEnv(t, 1)
	archive, id := appimagetest.Archive(appimagetest.Image{Ports: []int{3000}})
	e.rt.buildImage = func(_ context.Context, r ImageRun) (ImageResult, error) {
		if r.Dockerfile != filepath.Join(r.Context, "Dockerfile") {
			t.Errorf("dockerfile %s", r.Dockerfile)
		}
		if strings.Join(r.Bases, ",") != "docker.io/library/node:24-slim" {
			t.Errorf("bases %v", r.Bases)
		}
		// The tree is readable for the image's users, the variables are
		// files of secrets only.
		fi, err := os.Stat(filepath.Join(r.Context, "server.js"))
		if err != nil || fi.Mode().Perm() != 0o644 {
			t.Errorf("server.js: %v %v", fi.Mode(), err)
		}
		if strings.Join(r.Secrets, ",") != "MODE,TOKEN" {
			t.Errorf("secrets %v", r.Secrets)
		}
		v, _ := os.ReadFile(filepath.Join(r.Control, "secrets", "TOKEN"))
		if string(v) != "acme-secret-1" {
			t.Errorf("secret file %q", v)
		}
		if !strings.HasPrefix(r.Store, e.w.slotDir(0)) || !strings.HasPrefix(r.Archive, e.w.path(dirResults)) {
			t.Errorf("store %s archive %s", r.Store, r.Archive)
		}
		io.WriteString(r.Output, "step uses acme-secret-1\n")
		return ImageResult{ImageID: id, ImageBytes: 5 << 20}, os.WriteFile(r.Archive, archive, 0o600)
	}
	s := imageSpec("acme-app")
	s.Env = map[string]string{"MODE": "production"}
	s.Secrets = map[string]string{"TOKEN": "acme-secret-1"}
	e.startWith(t, s, map[string]string{"Dockerfile": "FROM docker.io/library/node:24-slim\nCMD [\"node\",\"server.js\"]\n", "server.js": "x"})
	b := e.wait(t, s.ID)
	if b.State != build.StateSucceeded || b.Kind != build.KindImage || b.ImageID != id || b.Recipe != build.RecipeDockerfile ||
		b.ImageArchiveBytes != int64(len(archive)) || len(b.ImagePorts) != 1 || b.ImagePorts[0] != 3000 || b.ImageBytes != 5<<20 {
		t.Fatalf("%+v", b)
	}
	if log := e.log(t, s.ID); strings.Contains(log, "acme-secret-1") || !strings.Contains(log, "step uses ***") {
		t.Errorf("log %q", log)
	}
	f, done, err := e.w.ImageArchive(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	// One hand-over at a time.
	if _, _, err := e.w.ImageArchive(s.ID); err == nil {
		t.Error("a second hand-over while the first one sends")
	}
	got, _ := io.ReadAll(f)
	f.Close()
	done(false) // broke off: it may be tried again
	if !bytes.Equal(got, archive) {
		t.Error("the archive differs")
	}
	// Sent once over the socket, the archive is gone.
	rec := httptest.NewRecorder()
	e.w.Handler().ServeHTTP(rec, httptest.NewRequest("GET", fmt.Sprintf("/builds/%d/image", s.ID), nil))
	if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), archive) {
		t.Fatalf("GET image: %d", rec.Code)
	}
	if _, err := os.Stat(e.w.imagePath(s.ID)); !os.IsNotExist(err) {
		t.Error("the archive stayed after it was handed over")
	}
	rec = httptest.NewRecorder()
	e.w.Handler().ServeHTTP(rec, httptest.NewRequest("GET", fmt.Sprintf("/builds/%d/image", s.ID), nil))
	if rec.Code != 409 {
		t.Errorf("a second GET answered %d", rec.Code)
	}
	if _, err := e.w.Output(s.ID); err == nil {
		t.Error("an image build has an output folder")
	}
	if err := e.w.Remove(s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.w.imagePath(s.ID)); !os.IsNotExist(err) {
		t.Error("the archive stayed after the build was removed")
	}
	entries, _ := os.ReadDir(e.w.slotDir(0))
	if len(entries) != 0 {
		t.Errorf("slot not emptied: %v", entries)
	}
}

func TestImageFromPreset(t *testing.T) {
	e := newEnv(t, 1)
	archive, id := appimagetest.Archive(appimagetest.Image{})
	var dockerfile string
	e.rt.buildImage = func(_ context.Context, r ImageRun) (ImageResult, error) {
		data, _ := os.ReadFile(r.Dockerfile)
		dockerfile = string(data)
		if !strings.HasPrefix(r.Dockerfile, filepath.Join(e.w.slotDir(0), "control")) {
			t.Errorf("the preset's Dockerfile is in %s", r.Dockerfile)
		}
		if ref, _ := build.FindImage(build.Images, "node-22"); len(r.Bases) != 1 || r.Bases[0] != ref.Ref {
			t.Errorf("bases %v", r.Bases)
		}
		return ImageResult{ImageID: id}, os.WriteFile(r.Archive, archive, 0o600)
	}
	s := imageSpec("acme-astro")
	e.startWith(t, s, map[string]string{
		"package.json":      `{"scripts":{"build":"astro build"},"dependencies":{"astro":"5","@astrojs/node":"9"}}`,
		"package-lock.json": "{}",
	})
	b := e.wait(t, s.ID)
	if b.State != build.StateSucceeded || b.Recipe != build.PresetAstro {
		t.Fatalf("%+v\n%s", b, e.log(t, s.ID))
	}
	ref, _ := build.FindImage(build.Images, "node-22")
	for _, want := range []string{"FROM " + ref.Ref + " AS build", "RUN npm ci", "npm prune --omit=dev", "USER node", `CMD ["node", "./dist/server/entry.mjs"]`} {
		if !strings.Contains(dockerfile, want) {
			t.Errorf("the Dockerfile lacks %q:\n%s", want, dockerfile)
		}
	}
	if log := e.log(t, s.ID); !strings.Contains(log, "Astro") {
		t.Errorf("the log does not say how the image is built: %s", log)
	}
}

func TestImageRefused(t *testing.T) {
	e := newEnv(t, 1)
	called := false
	e.rt.buildImage = func(context.Context, ImageRun) (ImageResult, error) {
		called = true
		return ImageResult{}, nil
	}
	for name, files := range map[string]map[string]string{
		"network":     {"Dockerfile": "FROM x\nRUN --network=host true\n"},
		"no recipe":   {"index.html": "hi"},
		"no adapter":  {"package.json": `{"scripts":{"build":"astro build"},"dependencies":{"astro":"5"}}`},
		"static next": {"package.json": `{"scripts":{"build":"next build"},"dependencies":{"next":"15"}}`, "next.config.js": "module.exports = { output: 'export' }\n"},
	} {
		s := imageSpec("acme-refused")
		e.startWith(t, s, files)
		b := e.wait(t, s.ID)
		if b.State != build.StateFailed || b.Reason != build.ReasonImage || b.Message == "" {
			t.Errorf("%s: %+v", name, b)
		}
		e.w.Remove(s.ID)
	}
	if called {
		t.Error("a refused build ran")
	}
}

func TestImageOutcomes(t *testing.T) {
	e := newEnv(t, 1)
	good, id := appimagetest.Archive(appimagetest.Image{})
	for name, c := range map[string]struct {
		res     ImageResult
		archive []byte
		reason  string
	}{
		"exit":      {ImageResult{ExitCode: 1}, nil, build.ReasonExit},
		"memory":    {ImageResult{ExitCode: 137, OutOfMemory: true}, nil, build.ReasonMemory},
		"too large": {ImageResult{ImageID: id, TooLarge: true}, nil, build.ReasonImage},
		"onbuild":   {ImageResult{Refused: "the image x has ONBUILD triggers"}, nil, build.ReasonImage},
		"tampered":  {ImageResult{ImageID: id}, bytes.Replace(good, []byte("layer of acme"), []byte("layer of evil"), 1), build.ReasonInternal},
		"other id":  {ImageResult{ImageID: "sha256:" + strings.Repeat("ab", 32)}, good, build.ReasonInternal},
	} {
		e.rt.buildImage = func(_ context.Context, r ImageRun) (ImageResult, error) {
			if c.archive != nil {
				os.WriteFile(r.Archive, c.archive, 0o600)
			}
			return c.res, nil
		}
		s := imageSpec("acme-out")
		e.startWith(t, s, map[string]string{"Dockerfile": "FROM x\n"})
		b := e.wait(t, s.ID)
		if b.State != build.StateFailed || b.Reason != c.reason {
			t.Errorf("%s: %+v", name, b)
		}
		if _, err := os.Stat(e.w.imagePath(s.ID)); !os.IsNotExist(err) {
			t.Errorf("%s: the archive of a failed build stayed", name)
		}
		e.w.Remove(s.ID)
	}
}

func TestImageSpecValidate(t *testing.T) {
	ok := build.Spec{ID: 1, Site: "a", Image: "node-24", Kind: build.KindImage, Preset: build.PresetNextJS}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []build.Spec{
		{ID: 1, Site: "a", Image: "node-24", Kind: build.KindImage, Preset: "rails"},
		{ID: 1, Site: "a", Image: "node-24", Kind: build.KindImage, Command: "npm ci"},
		{ID: 1, Site: "a", Image: "node-24", Kind: "vm"},
		{ID: 1, Site: "a", Image: "node-24", Command: "x", Output: ".", Preset: build.PresetAstro},
	} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestHasOnBuild(t *testing.T) {
	for config, want := range map[string]bool{
		`{"config":{"Cmd":["sh"]},"container_config":{}}`: false,
		`{"config":{"OnBuild":null}}`:                     false,
		`{"config":{"OnBuild":["RUN --network=host x"]}}`: true,
		`{"container_config":{"OnBuild":["RUN x"]}}`:      true,
		`not json`: true,
	} {
		if got := hasOnBuild([]byte(config)); got != want {
			t.Errorf("%s: %v", config, got)
		}
	}
}

// TestImageBuildsWithoutIsolation: when the service cannot make the
// isolated view, image builds are refused without running; other builds
// go on (the final review, L1).
func TestImageBuildsWithoutIsolation(t *testing.T) {
	e := newEnv(t, 1)
	e.rt.mu.Lock()
	e.rt.isolationErr = errors.New("no user namespaces")
	e.rt.mu.Unlock()
	e.w.checkIsolation(context.Background())
	ran := false
	e.rt.buildImage = func(context.Context, ImageRun) (ImageResult, error) {
		ran = true
		return ImageResult{}, nil
	}
	s := imageSpec("acme-noiso")
	e.startWith(t, s, map[string]string{"Dockerfile": "FROM node:24-slim\n"})
	b := e.wait(t, s.ID)
	if b.State != build.StateFailed || b.Reason != build.ReasonInternal || strings.Contains(b.Message, "/") || ran {
		t.Errorf("%+v (ran %v)", b, ran)
	}
	files := spec("acme-files")
	e.start(t, files)
	if b := e.wait(t, files.ID); b.State != build.StateSucceeded {
		t.Errorf("a static build: %+v", b)
	}
}
