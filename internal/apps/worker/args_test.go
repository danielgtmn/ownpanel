package worker

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// The command line of a version is fixed: the panel's input only ever
// appears as validated names, numbers and the image ID, never as an option
// or a path, and the variables are not on it at all.
func TestSpecHash(t *testing.T) {
	a := apps.Spec{Image: testImage, Port: 3000, Env: map[string]string{"A": "1", "B": "2"}, Secrets: map[string]string{"K": "secret"}}
	b := apps.Spec{Image: testImage, Port: 3000, Env: map[string]string{"B": "2", "A": "1"}, Secrets: map[string]string{"K": "secret"}}
	h := specHash(a, 20000, 1)
	if h != specHash(b, 20000, 1) || len(h) != 64 || strings.Contains(h, "secret") {
		t.Fatalf("hash: %s", h)
	}
	b.Health = &apps.HealthCheck{Path: "/health"}
	if specHash(b, 20000, 1) != h {
		t.Error("a health check changes the container")
	}
	for _, c := range []struct {
		s    apps.Spec
		port int
		base int64
	}{
		{apps.Spec{Image: testImage, Port: 3001, Env: a.Env, Secrets: a.Secrets}, 20000, 1},
		{a, 20001, 1},
		{a, 20000, 65537},
		{apps.Spec{Image: testImage, Port: 3000, Env: a.Env, Secrets: map[string]string{"K": "other"}}, 20000, 1},
		{apps.Spec{Image: testImage, Port: 3000, Env: a.Env, Secrets: a.Secrets, Limits: apps.Limits{CPUMillis: 500}}, 20000, 1},
	} {
		if specHash(c.s, c.port, c.base) == h {
			t.Errorf("%v %d %d: same hash", c.s, c.port, c.base)
		}
	}
}

func TestRunArgs(t *testing.T) {
	s := Start{
		Name: containerName("shop", "20261128T120000.000Z-abc123"), App: "shop", Version: "20261128T120000.000Z-abc123",
		Image: testImage, Port: 3000, HostPort: 20007, IDBase: 1 + 2*IDsPerApp,
		Limits:    apps.Limits{CPUMillis: 1500, MemoryBytes: 512 << 20, Processes: 256, LogBytes: 10 << 20},
		Resolvers: []netip.Addr{netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("2001:db8::53")},
		LogPath:   "/w/apps/shop/logs/20261128T120000.000Z-abc123.log", EnvFile: "/w/state/env/shop_v.env",
		DataDir: "/w/data/shop/files",
		Spec:    strings.Repeat("ab", 32),
	}
	got := runArgs(s, "/system.slice/ownpanel-apps-runtime.service/apps/ownpanel-app-shop_20261128T120000.000Z-abc123", "/run/ownpanel-apps-runtime/podman/conf/seccomp.json")
	want := []string{
		"run", "--detach",
		"--name", "ownpanel-app-shop_20261128T120000.000Z-abc123",
		"--label", "ownpanel.app=shop", "--label", "ownpanel.version=20261128T120000.000Z-abc123",
		"--label", "ownpanel.spec=" + strings.Repeat("ab", 32),
		"--pull", "never",
		"--network", "slirp4netns:allow_host_loopback=false",
		"--publish", "127.0.0.1:20007:3000/tcp",
		"--dns", "192.0.2.53", "--dns", "2001:db8::53", "--dns-search", ".",
		"--no-hosts", "--hostname", "app", "--http-proxy=false",
		"--uidmap", "0:131073:65536", "--gidmap", "0:131073:65536",
		"--cap-drop", "all", "--security-opt", "no-new-privileges",
		"--security-opt", "seccomp=/run/ownpanel-apps-runtime/podman/conf/seccomp.json",
		"--read-only", "--read-only-tmpfs=false", "--image-volume", "tmpfs",
		"--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777,size=536870912",
		"--volume", "/w/data/shop/files:/data:rw,nosuid,nodev,noexec,rprivate",
		"--ipc", "private", "--pid", "private", "--uts", "private", "--cgroupns", "private",
		"--cgroups", "enabled", "--cgroup-parent", "/system.slice/ownpanel-apps-runtime.service/apps/ownpanel-app-shop_20261128T120000.000Z-abc123",
		"--memory", "536870912", "--memory-swap", "536870912",
		"--cpus", "1.500", "--pids-limit", "256", "--ulimit", "core=0:0", "--ulimit", "nofile=65536:65536",
		"--systemd", "false", "--restart", "no", "--no-healthcheck", "--stop-timeout", "10",
		"--log-driver", "k8s-file",
		"--log-opt", "path=/w/apps/shop/logs/20261128T120000.000Z-abc123.log",
		"--log-opt", "max-size=1048576",
		"--env-file", "/w/state/env/shop_v.env",
		strings.Repeat("1", 64),
	}
	if !slices.Equal(got, want) {
		t.Errorf("run arguments:\n%q\nwant\n%q", got, want)
	}
	// The data folder is the only mount (#147).
	if n := strings.Count(strings.Join(got, "\x00"), "--volume"); n != 1 {
		t.Errorf("%d mounts", n)
	}
	for _, a := range got {
		for _, bad := range []string{"--privileged", "--mount", "--device", "--cap-add", "--network=host", "host", "--env=", "seccomp=unconfined"} {
			if a == bad {
				t.Errorf("the command line has %s", bad)
			}
		}
	}
}

func TestNoHealthcheck(t *testing.T) {
	if !noHealthcheck(nil) || !noHealthcheck(&healthcheck{Test: []string{"NONE"}}) || !noHealthcheck(&healthcheck{}) {
		t.Error("no check refused")
	}
	if noHealthcheck(&healthcheck{Test: []string{"CMD-SHELL", "curl -f http://localhost/ || exit 1"}}) {
		t.Error("an image's check passed")
	}
}
