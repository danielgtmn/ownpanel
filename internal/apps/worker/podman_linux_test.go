//go:build linux

package worker

import (
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// A container made with another system call filter (an update of Podman's
// default, or of ownpanel's changes to it) is not kept: its label differs.
func TestContainerHashNamesTheFilter(t *testing.T) {
	s := Start{
		Name: containerName("alpha", "v1"), App: "alpha", Version: "v1",
		Image: "sha256:" + strings.Repeat("0", 63) + "1",
		Port:  8080, HostPort: 20000, IDBase: 65537, Limits: apps.DefaultLimits,
		LogPath: "/w/apps/alpha/logs/v1.log", EnvFile: "/w/state/env/x", Spec: "spec",
	}
	p := &Podman{parent: "system.slice/x/apps", seccomp: "/run/ownpanel-apps-setup/seccomp.json", seccompSum: "aaaa"}
	label := p.containerHash(s)
	c := Container{Name: s.Name, Spec: label}
	if !p.Matches(c, s) {
		t.Fatal("a container made with the same filter does not match")
	}
	p.seccompSum = "bbbb"
	if p.containerHash(s) == label || p.Matches(c, s) {
		t.Fatal("a container made with another filter still matches")
	}
	p.seccompSum = ""
	if p.Matches(c, s) {
		t.Fatal("a container matches while the filter is unknown")
	}
}
