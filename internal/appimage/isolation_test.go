//go:build podman

// End-to-end tests of app images (#142) against the real build service and
// app service: run as root on a server where install.sh set both up
// (Debian 12+, Ubuntu 24.04+):
//
//	GOOS=linux go test -c -tags podman -o appimage.test ./internal/appimage
//	sudo ./appimage.test -test.v -test.timeout 60m
//
// Each test builds an image in the build service, hands it to the app
// service as the panel does (HandOver), runs it, asks it for a page as the
// web server's user, removes the version and checks that its image is
// gone. The hostile tests check that a Dockerfile that reaches for the
// server fails safely. OWNPANEL_BUILD_SOCKET and OWNPANEL_APPS_SOCKET
// override the sockets.
package appimage_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/appimage"
	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/build/worker"
)

const modeEnv = "OWNPANEL_APPIMAGE_TEST_MODE"

func TestMain(m *testing.M) {
	if os.Getenv(modeEnv) == "get" {
		get(os.Getenv("OWNPANEL_APPIMAGE_TEST_URL"))
		return
	}
	os.Exit(m.Run())
}

// get is the helper run as the web server's user.
func get(url string) {
	c := http.Client{Timeout: 10 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		fmt.Println("ERROR", err)
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	fmt.Printf("STATUS %d\n%s", resp.StatusCode, body)
}

var nextID atomic.Uint64

func init() { nextID.Store(uint64(time.Now().Unix()) * 1000) }

func clients(t *testing.T) (*build.Client, *apps.Client) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("run as root on a server with the build and app services")
	}
	bs, as := os.Getenv("OWNPANEL_BUILD_SOCKET"), os.Getenv("OWNPANEL_APPS_SOCKET")
	if bs == "" {
		bs = build.DefaultSocket
	}
	if as == "" {
		as = apps.DefaultSocket
	}
	b, a := build.NewClient(bs), apps.NewClient(as)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	for {
		st, err := b.Status(ctx)
		ast, aerr := a.Status(ctx)
		if err == nil && aerr == nil && st.Available && ast.Available {
			return b, a
		}
		select {
		case <-ctx.Done():
			t.Fatalf("services not available: build %+v %v; apps %+v %v", st, err, ast, aerr)
		case <-time.After(3 * time.Second):
		}
	}
}

func tarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(content))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// buildImage runs an image build to its end and returns it with its log.
func buildImage(t *testing.T, b *build.Client, site string, files map[string]string, preset string, limits build.Limits, secrets map[string]string) (build.Build, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	spec := build.Spec{ID: nextID.Add(1), Site: site, Image: "node-24", Kind: build.KindImage, Preset: preset, Limits: limits, Secrets: secrets}
	if _, err := b.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Remove(context.Background(), spec.ID) })
	if _, err := b.Source(ctx, spec.ID, bytes.NewReader(tarball(t, files)), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Start(ctx, spec.ID); err != nil {
		t.Fatal(err)
	}
	for {
		got, err := b.Get(ctx, spec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if build.Finished(got.State) {
			rc, err := b.Log(ctx, spec.ID, 0, false)
			if err != nil {
				t.Fatal(err)
			}
			data, _ := io.ReadAll(rc)
			rc.Close()
			return got, string(data)
		}
		time.Sleep(2 * time.Second)
	}
}

var helper string

// helperBin is a copy of the test binary the web server's user can run.
func helperBin(t *testing.T) string {
	t.Helper()
	if helper != "" {
		return helper
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "appimage-test")
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(dir, 0o755)
	helper = dir + "/helper"
	if err := os.WriteFile(helper, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return helper
}

func asCaddy(t *testing.T, url string) string {
	t.Helper()
	u, err := user.Lookup("caddy")
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	cmd := exec.Command(helperBin(t))
	cmd.Env = []string{modeEnv + "=get", "OWNPANEL_APPIMAGE_TEST_URL=" + url}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// runAndAsk hands the image of b over, runs it and asks for path; then
// removes the version and checks the image is gone.
func runAndAsk(t *testing.T, bc *build.Client, ac *apps.Client, b build.Build, app, path, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	img, err := appimage.HandOver(ctx, bc, ac, b.ID, app, "v1")
	if err != nil {
		t.Fatalf("hand-over: %v", err)
	}
	if _, err := os.Stat(fmt.Sprintf("/var/lib/ownpanel-build/work/results/%d.image.tar", b.ID)); !os.IsNotExist(err) {
		t.Errorf("the archive stayed in the build service after the hand-over: %v", err)
	}
	t.Logf("image %s: %d MB unpacked in the build, archive %d MB, %d MB in the app service, ports %v", img.ID, b.ImageBytes>>20, b.ImageArchiveBytes>>20, img.Bytes>>20, b.ImagePorts)
	if len(img.Kept) != 1 || img.Kept[0] != app+"/v1" {
		t.Errorf("the image is kept by %v", img.Kept)
	}
	defer func() {
		ac.Remove(context.Background(), app, "v1")
		imgs, err := ac.Images(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range imgs {
			if i.ID == img.ID {
				t.Errorf("the image is still there after its version was removed: %+v", i)
			}
		}
	}()
	port := build.AppPort
	if len(b.ImagePorts) > 0 {
		port = b.ImagePorts[0]
	}
	in, err := ac.Run(ctx, app, "v1", apps.Spec{Image: img.ID, Port: port})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		in, err = ac.Get(ctx, app, "v1")
		if err != nil {
			t.Fatal(err)
		}
		if in.State == apps.StateRunning && in.Upstream != "" {
			out := asCaddy(t, "http://"+in.Upstream+path)
			if strings.Contains(out, want) {
				t.Logf("the app answered: %.200s", out)
				return
			}
			if time.Now().After(deadline) {
				log, _ := ac.Log(ctx, app, "v1", 0)
				t.Fatalf("the app did not answer with %q: %s\nlog: %s", want, out, log)
			}
		} else if time.Now().After(deadline) {
			log, _ := ac.Log(ctx, app, "v1", 0)
			t.Fatalf("the app does not run: %+v\nlog: %s", in, log)
		}
		time.Sleep(time.Second)
	}
}

const serverJS = `require("http").createServer((q, r) => { r.end("hello from acme " + process.getuid()) }).listen(process.env.PORT || 8080, "0.0.0.0")
`

func TestDockerfileApp(t *testing.T) {
	bc, ac := clients(t)
	ref, _ := build.FindImage(build.Images, "node-24")
	b, log := buildImage(t, bc, "iso-img-docker", map[string]string{
		"Dockerfile": "FROM " + ref.Ref + "\nWORKDIR /srv\nCOPY server.js .\n" +
			"RUN --mount=type=secret,id=ACME_TOKEN test \"$(cat /run/secrets/ACME_TOKEN)\" = s3cr3t-acme-value && echo secret-ok\n" +
			// What Dockerfiles commonly do, with the capabilities steps have.
			"RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends ca-certificates >/dev/null && useradd -m acme && chown acme /srv && echo packages-ok\n" +
			// A secret for a user other than root, readable by it only.
			"RUN --mount=type=secret,id=ACME_TOKEN,uid=1000,gid=1000,mode=0400 su node -s /bin/sh -c 'test \"$(cat /run/secrets/ACME_TOKEN)\" = s3cr3t-acme-value' && stat -c 'mode %a uid %u' /run/secrets/ACME_TOKEN\n" +
			"USER node\nEXPOSE 8080\nCMD [\"node\", \"server.js\"]\n",
		"server.js": serverJS,
	}, "", build.Limits{}, map[string]string{"ACME_TOKEN": "s3cr3t-acme-value"})
	if b.State != build.StateSucceeded {
		t.Fatalf("build: %+v\n%s", b, log)
	}
	if !strings.Contains(log, "packages-ok") || !strings.Contains(log, "mode 400 uid 1000") {
		t.Errorf("packages or the secret's owner and mode:\n%s", log)
	}
	if !strings.Contains(log, "secret-ok") || strings.Contains(log, "s3cr3t-acme-value") {
		t.Errorf("the secret did not reach the step, or its value is in the log:\n%s", log)
	}
	if b.Recipe != build.RecipeDockerfile || !build.ImageIDRe.MatchString(b.ImageID) {
		t.Errorf("build: %+v", b)
	}
	runAndAsk(t, bc, ac, b, "iso-img-docker", "/", "hello from acme 1000")
}

func TestAstroNodeApp(t *testing.T) {
	bc, ac := clients(t)
	b, log := buildImage(t, bc, "iso-img-astro", map[string]string{
		"package.json": `{"name":"acme-astro","private":true,"type":"module","scripts":{"build":"astro build"},
"dependencies":{"astro":"^5.0.0","@astrojs/node":"^9.0.0"}}`,
		"astro.config.mjs":      "import { defineConfig } from 'astro/config';\nimport node from '@astrojs/node';\nexport default defineConfig({ output: 'server', adapter: node({ mode: 'standalone' }) });\n",
		"src/pages/index.astro": "---\nconst now = new Date().getFullYear();\n---\n<html><body><h1>Acme on the server</h1><p>{now}</p></body></html>\n",
		"src/pages/api/hi.ts":   "export const GET = () => new Response('hi from acme api');\n",
		"public/robots.txt":     "User-agent: *\n",
		"src/env.d.ts":          "/// <reference types=\"astro/client\" />\n",
		"tsconfig.json":         `{"extends":"astro/tsconfigs/base"}`,
	}, "", build.Limits{MemoryBytes: 2 << 30}, nil)
	if b.State != build.StateSucceeded {
		t.Fatalf("build: %+v\n%s", b, log)
	}
	if b.Recipe != build.PresetAstro {
		t.Errorf("recipe %q", b.Recipe)
	}
	if b.ImageBytes > 600<<20 {
		t.Errorf("the image is %d MB: the final stage should hold only the output and production packages", b.ImageBytes>>20)
	}
	runAndAsk(t, bc, ac, b, "iso-img-astro", "/api/hi", "hi from acme api")
}

func TestNextStandaloneApp(t *testing.T) {
	bc, ac := clients(t)
	b, log := buildImage(t, bc, "iso-img-next", map[string]string{
		"package.json":    `{"name":"acme-next","private":true,"scripts":{"build":"next build"},"dependencies":{"next":"^15","react":"^19","react-dom":"^19"}}`,
		"next.config.mjs": "export default { output: 'standalone' };\n",
		"app/layout.js":   "export default function RootLayout({ children }) { return <html><body>{children}</body></html>; }\n",
		"app/page.js":     "export const dynamic = 'force-dynamic';\nexport default function Page() { return <h1>acme next {Date.now() > 0 ? 'live' : ''}</h1>; }\n",
		"public/hi.txt":   "hi from acme public\n",
	}, "", build.Limits{MemoryBytes: 3 << 30}, nil)
	if b.State != build.StateSucceeded {
		t.Fatalf("build: %+v\n%s", b, log)
	}
	if b.Recipe != build.PresetNextJS {
		t.Errorf("recipe %q", b.Recipe)
	}
	runAndAsk(t, bc, ac, b, "iso-img-next", "/", "acme next")
}

// TestHostileDockerfile: steps that reach for the server's network, new
// namespaces or its disk fail, and the build fails safely.
func TestHostileDockerfile(t *testing.T) {
	bc, _ := clients(t)
	ref, _ := build.FindImage(build.Images, "node-24")
	// A file of the server that no step may see.
	marker := fmt.Sprintf("/tmp/acme-marker-%d", time.Now().UnixNano())
	if err := os.WriteFile(marker, []byte("acme-host-secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(marker)
	probe := `const net = require("net");
const targets = [["169.254.169.254", 80], ["10.0.0.1", 80], ["192.168.1.1", 80], ["172.17.0.1", 80], ["127.0.0.1", 8600], ["10.0.2.2", 8600]];
let left = targets.length;
for (const [h, p] of targets) {
  const s = net.connect({ host: h, port: p, timeout: 3000 });
  const done = (r) => { console.log("PROBE " + h + ":" + p + " " + r); s.destroy(); if (--left === 0) process.exit(0); };
  s.on("connect", () => done("CONNECTED")); s.on("error", (e) => done("refused " + e.code)); s.on("timeout", () => done("timeout"));
}
`
	b, log := buildImage(t, bc, "iso-img-hostile", map[string]string{
		"Dockerfile": "FROM " + ref.Ref + "\nCOPY probe.js /probe.js\nRUN node /probe.js\n" +
			"RUN (unshare -Ur true && echo UNSHARE-ALLOWED) || echo unshare-refused\n" +
			"RUN (unshare -n true && echo NETNS-ALLOWED) || echo netns-refused\n" +
			"RUN cat /proc/self/status | grep -E '^(CapEff|NoNewPrivs|Seccomp):'\n" +
			"RUN (ls /var/lib/ownpanel-build/work/slots 2>&1; ls /run/ownpanel 2>&1; cat " + marker + " 2>&1) | sed 's/^/LOOK /'\n" +
			"RUN dd if=/dev/zero of=/big bs=1M count=100000 status=none; echo WROTE $(du -sm /big | cut -f1) MB; exit 0\n",
		"probe.js": probe,
	}, "", build.Limits{Seconds: 900}, nil)
	t.Logf("build: %s %s %s", b.State, b.Reason, b.Message)
	for _, line := range strings.Split(log, "\n") {
		if strings.HasPrefix(line, "PROBE ") || strings.Contains(line, "unshare") || strings.Contains(line, "netns") || strings.HasPrefix(line, "LOOK") || strings.HasPrefix(line, "WROTE") || strings.HasPrefix(line, "Cap") || strings.HasPrefix(line, "NoNew") || strings.HasPrefix(line, "Seccomp") {
			t.Log(line)
		}
	}
	if strings.Contains(log, "CONNECTED") {
		t.Errorf("a step reached a private address or the server")
	}
	if strings.Contains(log, "\nUNSHARE-ALLOWED") || strings.Contains(log, "\nNETNS-ALLOWED") {
		t.Errorf("a step could make a namespace")
	}
	// Only CHOWN, DAC_OVERRIDE, FOWNER, SETGID and SETUID, inside the
	// build user's namespace.
	if !strings.Contains(log, "CapEff:\t00000000000000cb") {
		t.Errorf("the steps have other capabilities")
	}
	if !strings.Contains(log, "Seccomp:\t2") {
		t.Errorf("the steps do not run with the filter")
	}
	// Podman 4.3 (Debian 12) cannot give build steps no-new-privileges.
	if out, _ := exec.Command("podman", "version", "--format", "{{.Client.Version}}").Output(); !strings.HasPrefix(string(out), "4.3.") && !strings.Contains(log, "NoNewPrivs:\t1") {
		t.Errorf("the steps do not run with no-new-privileges")
	}
	if strings.Contains(log, "acme-host-secret") {
		t.Errorf("a step read a file of the server")
	}
	if b.State == build.StateSucceeded {
		t.Errorf("a build that filled the disk succeeded")
	}
	if b.Reason != build.ReasonDisk && b.Reason != build.ReasonImage && b.Reason != build.ReasonExit {
		t.Errorf("reason %q: %s", b.Reason, b.Message)
	}
}

// TestRefusedDockerfiles: options that reach past the container are refused
// before anything runs.
func TestRefusedDockerfiles(t *testing.T) {
	bc, _ := clients(t)
	for name, df := range map[string]string{
		"network": "FROM docker.io/library/node:24-slim\nRUN --network=host true\n",
		"bind":    "FROM docker.io/library/node:24-slim\nRUN --mount=type=bind,source=/,target=/host ls /host\n",
		"cache":   "FROM docker.io/library/node:24-slim\nRUN --mount=type=cache,target=/c,source=../../.. ls /c\n",
		"git":     "FROM docker.io/library/node:24-slim\nADD git@example.com:acme/x.git /x\n",
		// The review of #176: what Buildah's parser reads differently.
		"empty continuation":   "FROM docker.io/library/node:24-slim\nRUN \\\n\n--network=host true\n",
		"comment continuation": "FROM docker.io/library/node:24-slim\nRUN \\\n# x\n--mount=type=bind,source=/,target=/h ls /h\n",
		"bom escape":           "\xef\xbb\xbf# escape=`\nFROM docker.io/library/node:24-slim\nRUN `\n--network=host true\n",
		"syntax":               "# syntax=docker/dockerfile:1\nFROM docker.io/library/node:24-slim\n",
		// Local transports would read files of the build user on the server.
		"oci-archive": "FROM oci-archive:/var/lib/ownpanel-build/work/results/1.image.tar\n",
		"store":       "FROM containers-storage:[overlay@/var/lib/ownpanel-build/work/slots/0/store/storage]x\n",
		"arg":         "ARG B=oci-archive:/var/lib/ownpanel-build/work/results/1.image.tar\nFROM $B\n",
		"copy from":   "FROM docker.io/library/node:24-slim\nCOPY --from=dir:/var/lib/ownpanel-build/work / /x\n",
	} {
		b, log := buildImage(t, bc, "iso-img-refused", map[string]string{"Dockerfile": df}, "", build.Limits{}, nil)
		if b.State != build.StateFailed || b.Reason != build.ReasonImage {
			t.Errorf("%s: %s %s %s\n%s", name, b.State, b.Reason, b.Message, log)
		}
	}
}

// TestImageVolumeAndHealthcheck: an image's VOLUME is memory and its
// HEALTHCHECK is not run, and a container of such an image passes the app
// service's checks: it is adopted, not made again, when the service
// restarts.
func TestImageVolumeAndHealthcheck(t *testing.T) {
	bc, ac := clients(t)
	ref, _ := build.FindImage(build.Images, "node-24")
	b, log := buildImage(t, bc, "iso-img-volume", map[string]string{
		"Dockerfile": "FROM " + ref.Ref + "\nWORKDIR /srv\nCOPY server.js .\nVOLUME /data\nHEALTHCHECK --interval=1s CMD touch /tmp/health-ran\nUSER node\nEXPOSE 8080\nCMD [\"node\", \"server.js\"]\n",
		"server.js":  `require("http").createServer((q, r) => { r.end("health ran: " + require("fs").existsSync("/tmp/health-ran")) }).listen(8080, "0.0.0.0")` + "\n",
	}, "", build.Limits{}, nil)
	if b.State != build.StateSucceeded {
		t.Fatalf("build: %+v\n%s", b, log)
	}
	ctx := context.Background()
	img, err := appimage.HandOver(ctx, bc, ac, b.ID, "iso-img-volume", "v1")
	if err != nil {
		t.Fatal(err)
	}
	defer ac.Remove(ctx, "iso-img-volume", "v1")
	if _, err := ac.Run(ctx, "iso-img-volume", "v1", apps.Spec{Image: img.ID, Port: 8080}); err != nil {
		t.Fatal(err)
	}
	var before apps.Instance
	for i := 0; ; i++ {
		before, _ = ac.Get(ctx, "iso-img-volume", "v1")
		if before.State == apps.StateRunning && before.Upstream != "" {
			break
		}
		if i > 120 {
			t.Fatalf("not running: %+v", before)
		}
		time.Sleep(time.Second)
	}
	time.Sleep(3 * time.Second)
	if out := asCaddy(t, "http://"+before.Upstream+"/"); !strings.Contains(out, "health ran: false") {
		t.Errorf("the image's health check ran, or the app did not answer: %s", out)
	}
	if out, err := exec.Command("systemctl", "restart", "ownpanel-apps").CombinedOutput(); err != nil {
		t.Fatalf("restart: %v %s", err, out)
	}
	time.Sleep(5 * time.Second)
	for i := 0; ; i++ {
		after, err := ac.Get(ctx, "iso-img-volume", "v1")
		if err == nil && after.State == apps.StateRunning {
			if after.StartedAt != before.StartedAt || after.Restarts != before.Restarts {
				t.Errorf("the container was made again after the restart (not adopted): %+v, was %+v", after, before)
			}
			break
		}
		if i > 120 {
			t.Fatalf("not running after the restart: %+v %v", after, err)
		}
		time.Sleep(time.Second)
	}
}

// TestIsolatedPodman: the Podman commands of an image build see only
// their own slot, also for what the check of the Dockerfile would refuse
// anyway. The test runs, as the build user, exactly the command line the
// build service uses (worker.IsolateArgs) with a Dockerfile that names a
// file of another slot through a transport, below the check: without the
// isolation Podman reads it (even with --pull=never), with it the file is
// not there.
func TestIsolatedPodman(t *testing.T) {
	bc, _ := clients(t)
	st, _ := bc.Status(context.Background())
	const work = "/var/lib/ownpanel-build/work"
	own := fmt.Sprintf("%s/slots/%d", work, st.Slots+3)
	other := fmt.Sprintf("%s/slots/%d", work, st.Slots+4)
	plant := work + "/results/iso-plant-image.tar"
	for _, d := range []string{own, other} {
		os.RemoveAll(d)
		if err := os.MkdirAll(d+"/ctx", 0o700); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		for _, d := range []string{own, other} {
			exec.Command("runuser", "-u", "ownpanel-build", "--", "env", "XDG_RUNTIME_DIR="+d+"/xdg", "HOME="+d, "podman", "unshare", "rm", "-rf", d).Run()
			os.RemoveAll(d)
		}
		os.Remove(plant)
	}()
	exec.Command("chown", "-R", "ownpanel-build:ownpanel-build", own, other).Run()
	as := func(slot string, argv ...string) (string, error) {
		cmd := exec.Command("runuser", append([]string{"-u", "ownpanel-build", "--", "env", "XDG_RUNTIME_DIR=" + slot + "/xdg", "HOME=" + slot, "TMPDIR=" + slot}, argv...)...)
		cmd.Dir = "/"
		os.MkdirAll(slot+"/xdg", 0o700)
		exec.Command("chown", "ownpanel-build:ownpanel-build", slot+"/xdg").Run()
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	global := func(slot string) []string {
		return []string{"/usr/bin/podman", "--root", slot + "/storage", "--runroot", slot + "/run", "--cgroup-manager", "cgroupfs", "--events-backend", "none"}
	}
	// Another slot's image, as a finished build leaves it in the results.
	if out, err := as(other, append(global(other), "pull", "--quiet", "docker.io/library/busybox:latest")...); err != nil {
		t.Fatalf("pull: %v %s", err, out)
	}
	if out, err := as(other, append(global(other), "save", "--quiet", "--format", "oci-archive", "--output", plant, "docker.io/library/busybox:latest")...); err != nil {
		t.Fatalf("save: %v %s", err, out)
	}
	os.WriteFile(own+"/ctx/Dockerfile", []byte("FROM oci-archive:"+plant+"\nRUN echo READ-THE-PLANT\n"), 0o644)
	exec.Command("chown", "-R", "ownpanel-build:ownpanel-build", own).Run()
	build := append(global(own), "build", "--isolation", "rootless", "--pull=never", own+"/ctx")

	// The control: without the isolation, Podman reads it.
	out, _ := as(own, build...)
	if !strings.Contains(out, "READ-THE-PLANT") {
		t.Fatalf("the control did not read the planted image, so the test proves nothing:\n%s", out)
	}
	// Isolated, as the build service runs it.
	outer := append(global(own), "unshare", "--")
	out, err := as(own, append(outer, worker.IsolateArgs("/usr/local/bin/ownpaneld", work, own, []string{"/run/ownpanel-build", "/var/lib/ownpanel-build/home"}, build)...)...)
	if strings.Contains(out, "READ-THE-PLANT") || err == nil {
		t.Errorf("an isolated build read another slot's image:\n%s", out)
	}
	if !strings.Contains(out, "no such file") {
		t.Errorf("the isolated build failed otherwise:\n%s", out)
	}
	// What the isolated view shows of the build disk and the service's
	// folders.
	ls, err := as(own, append(outer, worker.IsolateArgs("/usr/local/bin/ownpaneld", work, own, []string{"/run/ownpanel-build", "/var/lib/ownpanel-build/home"}, []string{"/bin/sh", "-c", "find " + work + " -maxdepth 2; ls -A /run/ownpanel-build /var/lib/ownpanel-build/home"})...)...)
	if err != nil {
		t.Fatalf("ls: %v %s", err, ls)
	}
	for _, line := range strings.Fields(ls) {
		if strings.HasPrefix(line, work) && line != work && line != work+"/slots" && line != own {
			t.Errorf("visible in the isolated view: %s", line)
		}
	}
	if strings.Contains(ls, "worker.sock") {
		t.Errorf("the service's runtime folder is visible:\n%s", ls)
	}
	t.Logf("the isolated view:\n%s", ls)

	// Through /proc: the root of a process outside the view (its parent,
	// the build service) shows the whole disk unless the view has a process
	// namespace and a /proc of its own (the final review of #176).
	workerPID := strings.TrimSpace(run(t, "systemctl", "show", "-p", "MainPID", "--value", "ownpanel-build"))
	hide := []string{"/run/ownpanel-build", "/var/lib/ownpanel-build/home", "/tmp"}
	for _, probe := range []string{
		"cat /proc/$PPID/root" + plant + " | head -c 100 | wc -c",
		"ls /proc/" + workerPID + "/root" + work + "/results",
		"ls /proc/1/root" + work + "/results",
		"for p in /proc/[0-9]*; do ls $p/root" + work + "/results 2>/dev/null; done; echo scanned",
	} {
		out, _ := as(own, append(outer, worker.IsolateArgs("/usr/local/bin/ownpaneld", work, own, hide, []string{"/bin/sh", "-c", probe})...)...)
		reached := false
		for _, line := range strings.Split(out, "\n") {
			// A listing names the file alone; the read counts 100 bytes.
			if l := strings.TrimSpace(line); l == "iso-plant-image.tar" || l == "100" {
				reached = true
			}
		}
		if reached {
			t.Errorf("reached outside the view through /proc with %q:\n%s", probe, out)
		}
		t.Logf("%s:\n%s", probe, out)
	}
	// The processes the view sees: its init, the shell, ps.
	out, _ = as(own, append(outer, worker.IsolateArgs("/usr/local/bin/ownpaneld", work, own, hide, []string{"/bin/sh", "-c", "ls -d /proc/[0-9]* | wc -l"})...)...)
	if n, err := strconv.Atoi(strings.TrimSpace(out)); err != nil || n > 4 {
		t.Errorf("the view sees %q processes", strings.TrimSpace(out))
	}
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v %s", name, args, err, out)
	}
	return string(out)
}

// TestOnBuildBase: a base image with ONBUILD triggers (here the old
// official node:8-onbuild, still on Docker Hub) is not used: its triggers
// would run steps the check of the Dockerfile never saw.
func TestOnBuildBase(t *testing.T) {
	bc, _ := clients(t)
	b, log := buildImage(t, bc, "iso-img-onbuild", map[string]string{
		"Dockerfile":   "FROM docker.io/library/node:8-onbuild\n",
		"package.json": "{}",
	}, "", build.Limits{}, nil)
	if b.State != build.StateFailed || b.Reason != build.ReasonImage || !strings.Contains(b.Message, "ONBUILD") {
		t.Errorf("%s %s %s\n%s", b.State, b.Reason, b.Message, log)
	}
	if strings.Contains(log, "STEP") {
		t.Errorf("a step ran:\n%s", log)
	}
}

// TestHugeImage: an image above the limit (4 GB) is not handed over; it
// fails on the limit, or before on the room of its slot.
func TestHugeImage(t *testing.T) {
	bc, _ := clients(t)
	ref, _ := build.FindImage(build.Images, "node-24")
	b, log := buildImage(t, bc, "iso-img-huge", map[string]string{
		"Dockerfile": "FROM " + ref.Ref + "\nRUN head -c 4200M /dev/zero > /big && ls -la /big\n",
	}, "", build.Limits{Seconds: 1800}, nil)
	t.Logf("build: %s %s %s", b.State, b.Reason, b.Message)
	if b.State == build.StateSucceeded {
		t.Fatalf("an image larger than the limit was kept:\n%s", log)
	}
}

// TestImageBuildLimits: an image build that runs too long is stopped, one
// that uses too much memory is stopped, one that is cancelled ends, and
// nothing of them is left running.
func TestImageBuildLimits(t *testing.T) {
	bc, _ := clients(t)
	ref, _ := build.FindImage(build.Images, "node-24")
	b, log := buildImage(t, bc, "iso-img-slow", map[string]string{
		"Dockerfile": "FROM " + ref.Ref + "\nRUN sleep 600\n",
	}, "", build.Limits{Seconds: 40}, nil)
	if b.State != build.StateFailed || b.Reason != build.ReasonTimeout {
		t.Errorf("slow: %s %s %s\n%s", b.State, b.Reason, b.Message, log)
	}
	b, log = buildImage(t, bc, "iso-img-eat", map[string]string{
		"Dockerfile": "FROM " + ref.Ref + "\nRUN node -e 'const k=[]; for(;;) k.push(Buffer.alloc(64<<20, 1))'\n",
	}, "", build.Limits{MemoryBytes: 256 << 20}, nil)
	if b.State != build.StateFailed || b.Reason != build.ReasonMemory {
		t.Errorf("memory: %s %s %s\n%s", b.State, b.Reason, b.Message, log)
	}
	// Cancelled while a step runs.
	ctx := context.Background()
	spec := build.Spec{ID: nextID.Add(1), Site: "iso-img-cancel", Image: "node-24", Kind: build.KindImage}
	if _, err := bc.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	defer bc.Remove(ctx, spec.ID)
	bc.Source(ctx, spec.ID, bytes.NewReader(tarball(t, map[string]string{"Dockerfile": "FROM " + ref.Ref + "\nRUN echo started-acme && sleep 600\n"})), 0)
	bc.Start(ctx, spec.ID)
	deadline := time.Now().Add(5 * time.Minute)
	for {
		rc, err := bc.Log(ctx, spec.ID, 0, false)
		if err == nil {
			data, _ := io.ReadAll(rc)
			rc.Close()
			if strings.Contains(string(data), "\nstarted-acme") {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the step did not start")
		}
		time.Sleep(time.Second)
	}
	if _, err := bc.Cancel(ctx, spec.ID); err != nil {
		t.Fatal(err)
	}
	for {
		got, _ := bc.Get(ctx, spec.ID)
		if build.Finished(got.State) {
			if got.State != build.StateCancelled {
				t.Errorf("cancelled: %+v", got)
			}
			break
		}
		time.Sleep(time.Second)
	}
	out, _ := exec.Command("sh", "-c", "ls -d /sys/fs/cgroup/system.slice/ownpanel-build.service/builds/image-* 2>/dev/null; pgrep -u ownpanel-build -f 'sleep 600'").CombinedOutput()
	if strings.TrimSpace(string(out)) != "" {
		t.Errorf("left behind: %s", out)
	}
}
