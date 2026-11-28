package worker

import (
	"strings"
	"testing"
)

func TestIsolateArgs(t *testing.T) {
	argv := IsolateArgs("/usr/local/bin/ownpaneld", "/w", "/w/slots/1", []string{"/run/ownpanel-build", "/home/b"}, []string{"/usr/bin/podman", "build", "."})
	iso, err := parseIsolate(argv[2:])
	if err != nil {
		t.Fatal(err)
	}
	if argv[1] != IsolateCommand || iso.work != "/w" || iso.slot != "/w/slots/1" || len(iso.hide) != 2 || strings.Join(iso.argv, " ") != "/usr/bin/podman build ." {
		t.Errorf("%v → %+v", argv, iso)
	}
	for _, bad := range [][]string{
		{"-work", "/w", "-slot", "/w/caches/1", "--", "/usr/bin/podman"},
		{"-work", "/w", "-slot", "/w/slots/1/../2", "--", "/usr/bin/podman"},
		{"-work", "/w", "-slot", "/other/slots/1", "--", "/usr/bin/podman"},
		{"-work", "/", "-slot", "/slots/1", "--", "/usr/bin/podman"},
		{"-work", "/w", "-slot", "/w/slots/1", "--", "podman"},
		{"-work", "/w", "-slot", "/w/slots/1"},
		{"-work", "/w", "-slot", "/w/slots/1", "-hide", "/w/slots", "--", "/usr/bin/podman"},
		{"-work", "/w", "-slot", "/w/slots/1", "-hide", "/w", "--", "/usr/bin/podman"},
		{"-work", "/w", "-slot", "/w/slots/1", "-x", "--", "/usr/bin/podman"},
	} {
		if _, err := parseIsolate(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}
