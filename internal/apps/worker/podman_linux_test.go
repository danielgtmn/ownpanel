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

// Only a process without any capability, with no_new_privs and a system
// call filter is adopted (security re-review L-d).
func TestCheckStatus(t *testing.T) {
	good := "Name:\tprobe\nCapInh:\t0000000000000000\nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\nCapBnd:\t0000000000000000\nCapAmb:\t0000000000000000\nNoNewPrivs:\t1\nSeccomp:\t2\nSeccomp_filters:\t1\n"
	if err := checkStatus(good); err != nil {
		t.Fatalf("a confined process: %v", err)
	}
	for _, bad := range []struct{ from, to string }{
		{"CapBnd:\t0000000000000000", "CapBnd:\t000001ffffffffff"},
		{"CapEff:\t0000000000000000", "CapEff:\t0000000000000400"},
		{"CapPrm:\t0000000000000000", "CapPrm:\t00000000000000c0"},
		{"CapAmb:\t0000000000000000", "CapAmb:\t0000000000000001"},
		{"NoNewPrivs:\t1", "NoNewPrivs:\t0"},
		{"Seccomp:\t2", "Seccomp:\t0"},
		{"Seccomp:\t2\n", ""},
	} {
		if err := checkStatus(strings.Replace(good, bad.from, bad.to, 1)); err == nil {
			t.Errorf("accepted with %q", bad.to)
		}
	}
	if !sameSet([]string{"seccomp=/f", "no-new-privileges"}, []string{"no-new-privileges", "seccomp=/f"}) ||
		sameSet([]string{"no-new-privileges", "seccomp=/f", "label=disable"}, []string{"no-new-privileges", "seccomp=/f"}) ||
		sameSet([]string{"no-new-privileges", "seccomp=/g"}, []string{"no-new-privileges", "seccomp=/f"}) {
		t.Error("sameSet")
	}
}
