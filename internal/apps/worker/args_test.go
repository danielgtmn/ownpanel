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
func TestRunArgs(t *testing.T) {
	s := Start{
		Name: containerName("shop", "20261128T120000.000Z-abc123"), App: "shop", Version: "20261128T120000.000Z-abc123",
		Image: testImage, Port: 3000, HostPort: 20007, IDBase: 1 + 2*IDsPerApp,
		Limits:    apps.Limits{CPUMillis: 1500, MemoryBytes: 512 << 20, Processes: 256, LogBytes: 10 << 20},
		Resolvers: []netip.Addr{netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("2001:db8::53")},
		LogPath:   "/w/apps/shop/logs/20261128T120000.000Z-abc123.log", EnvFile: "/w/state/env/shop_v.env",
	}
	got := runArgs(s, "/system.slice/ownpanel-apps.service/apps")
	want := []string{
		"run", "--detach",
		"--name", "ownpanel-app-shop_20261128T120000.000Z-abc123",
		"--label", "ownpanel.app=shop", "--label", "ownpanel.version=20261128T120000.000Z-abc123",
		"--pull", "never",
		"--network", "slirp4netns:allow_host_loopback=false",
		"--publish", "127.0.0.1:20007:3000/tcp",
		"--dns", "192.0.2.53", "--dns", "2001:db8::53", "--dns-search", ".",
		"--no-hosts", "--hostname", "app", "--http-proxy=false",
		"--uidmap", "0:131073:65536", "--gidmap", "0:131073:65536",
		"--cap-drop", "all", "--security-opt", "no-new-privileges",
		"--read-only", "--read-only-tmpfs=false",
		"--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777,size=536870912",
		"--ipc", "private", "--pid", "private", "--uts", "private", "--cgroupns", "private",
		"--cgroups", "enabled", "--cgroup-parent", "/system.slice/ownpanel-apps.service/apps",
		"--memory", "536870912", "--memory-swap", "536870912",
		"--cpus", "1.500", "--pids-limit", "256", "--ulimit", "core=0:0",
		"--systemd", "false", "--restart", "no", "--stop-timeout", "10",
		"--log-driver", "k8s-file",
		"--log-opt", "path=/w/apps/shop/logs/20261128T120000.000Z-abc123.log",
		"--log-opt", "max-size=10485760",
		"--env-file", "/w/state/env/shop_v.env",
		strings.Repeat("1", 64),
	}
	if !slices.Equal(got, want) {
		t.Errorf("run arguments:\n%q\nwant\n%q", got, want)
	}
	for _, a := range got {
		for _, bad := range []string{"--privileged", "--volume", "--mount", "--device", "--cap-add", "--network=host", "host", "--env=", "seccomp=unconfined"} {
			if a == bad {
				t.Errorf("the command line has %s", bad)
			}
		}
	}
}
