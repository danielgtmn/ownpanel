package sandbox

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
)

func TestAtLeast(t *testing.T) {
	for _, tt := range []struct {
		version string
		want    bool
	}{
		{"4.3.1", true}, {"4.9.3", true}, {"5.0", true}, {"4.2.9", false}, {"3.4.4", false},
		{"4.3-dev", true}, {"", false}, {"four.three", false},
	} {
		if got := AtLeast(tt.version, [2]int{4, 3}); got != tt.want {
			t.Errorf("AtLeast(%q) = %v", tt.version, got)
		}
	}
}

func TestNear(t *testing.T) {
	if !Near(1000, 1010) || !Near(1010, 1000) || Near(900, 1000) {
		t.Error("Near is off")
	}
}

func TestLimitedBuffer(t *testing.T) {
	var b bytes.Buffer
	l := &LimitedBuffer{B: &b, N: 5}
	if n, err := l.Write([]byte("hello world")); n != 11 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	l.Write([]byte("more"))
	if b.String() != "hello" {
		t.Errorf("kept %q", b.String())
	}
}

func TestInDir(t *testing.T) {
	for path, want := range map[string]bool{
		"/w/a": true, "/w/a/b": true, "/w": false, "/w/../x": false, "/x/a": false, "/w/a/": false,
	} {
		if InDir("/w", path) != want {
			t.Errorf("InDir(/w, %q) != %v", path, want)
		}
	}
}

// The configuration files are the service's own and complete.
func TestWriteConfig(t *testing.T) {
	dir := t.TempDir()
	p := &Podman{Home: dir, RunDir: dir, Storage: dir + "/storage", TmpDir: dir + "/tmp", Service: "app service", LogDriver: "k8s-file"}
	if err := p.WriteConfig(); err != nil {
		t.Fatal(err)
	}
	env := strings.Join(p.Env(), "\n")
	for _, want := range []string{"CONTAINERS_CONF=" + dir + "/conf/containers.conf", "TMPDIR=" + dir + "/tmp", "XDG_RUNTIME_DIR=" + dir} {
		if !strings.Contains(env, want) {
			t.Errorf("env lacks %s", want)
		}
	}
	if g := strings.Join(p.Global(), " "); !strings.Contains(g, "--root "+dir+"/storage") || !strings.Contains(g, "--events-backend none") {
		t.Errorf("global options: %s", g)
	}
}

func TestWriteConfigForImageBuilds(t *testing.T) {
	dir := t.TempDir()
	p := &Podman{Home: dir, RunDir: dir, Storage: dir + "/s", TmpDir: dir + "/t", Conf: dir + "/c", RunRootDir: dir + "/r", DockerHub: true, Slirp: true}
	if err := p.WriteConfig(); err != nil {
		t.Fatal(err)
	}
	conf, _ := os.ReadFile(dir + "/c/containers.conf")
	reg, _ := os.ReadFile(dir + "/c/registries.conf")
	for _, want := range []string{`default_rootless_network_cmd = "slirp4netns"`, `network_cmd_options = ["allow_host_loopback=false"]`} {
		if !strings.Contains(string(conf), want) {
			t.Errorf("containers.conf lacks %s:\n%s", want, conf)
		}
	}
	if !strings.Contains(string(reg), `["docker.io"]`) {
		t.Errorf("registries.conf: %s", reg)
	}
	if !strings.Contains(strings.Join(p.Global(), " "), "--runroot "+dir+"/r") {
		t.Errorf("global options: %v", p.Global())
	}
	// Builds and apps: the network is their own option, nothing pinned.
	q := &Podman{Home: dir, RunDir: dir + "/x", Storage: dir + "/s", TmpDir: dir + "/t"}
	// "podman run" gets RunTmpDir as TMPDIR; every other command keeps
	// TmpDir, where loading an image unpacks (on the quota disk).
	r := &Podman{Home: dir, RunDir: dir, Storage: dir + "/s", TmpDir: dir + "/t", RunTmpDir: "/tmp"}
	tmpOf := func(env []string) string {
		for _, e := range env {
			if v, ok := strings.CutPrefix(e, "TMPDIR="); ok {
				return v
			}
		}
		return ""
	}
	if got := tmpOf(r.Command(context.Background(), "run", "--rm", "x").Env); got != "/tmp" {
		t.Errorf("run: TMPDIR=%s", got)
	}
	for _, cmd := range [][]string{{"load", "--input", "x"}, {"image", "inspect", "x"}, {"rm", "x"}, {}} {
		if got := tmpOf(r.Command(context.Background(), cmd...).Env); got != dir+"/t" {
			t.Errorf("%v: TMPDIR=%s", cmd, got)
		}
	}
	if got := tmpOf(r.Env()); got != dir+"/t" {
		t.Errorf("Env: TMPDIR=%s", got)
	}
	q.WriteConfig()
	if conf, _ := os.ReadFile(dir + "/x/conf/containers.conf"); strings.Contains(string(conf), "[network]") {
		t.Errorf("a network section for others:\n%s", conf)
	}
}
