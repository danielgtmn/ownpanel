package panel

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// install.sh checks --server-ip with the rule ParseServerIPs applies, so
// it never writes an address that keeps ownpaneld from starting.
func TestInstallerServerIPRule(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	script, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	var funcs []string
	for _, name := range []string{"ipv4_public", "is_public_ip"} {
		f := regexp.MustCompile(`(?ms)^` + name + `\(\) \{\n.*?^\}\n`).Find(script)
		if f == nil {
			t.Fatalf("install.sh has no %s", name)
		}
		funcs = append(funcs, string(f))
	}
	addrs := []string{
		"1.2.3.4", "8.8.8.8", "192.168.139.204", "10.0.0.1", "172.16.0.1", "172.31.255.255", "172.32.0.1",
		"100.63.255.255", "100.64.0.1", "100.127.0.1", "100.128.0.1", "169.254.1.1", "169.253.1.1", "127.0.0.1",
		"0.1.2.3", "223.255.255.255", "224.0.0.1", "240.0.0.1", "255.255.255.255", "192.0.0.1", "192.0.2.1",
		"192.0.1.1", "192.0.3.1", "198.17.0.1", "198.18.0.1", "198.19.0.1", "198.20.0.1", "198.51.100.1",
		"198.51.101.1", "203.0.113.9", "203.0.114.9", "01.2.3.4", "1.2.3.256", "1.2.3", "1.2.3.4.5", "a.b.c.d",
		"2a01:4f8::1", "2A01:4F8::1", "2001:db8::1", "2001:db9::1", "::1", "::2", "::", "fe80::1", "febf::1",
		"fd00::1", "fc00::1", "fbff::1", "fec0::1", "feff::1", "ff02::1", "100::1", "100:0:0:1::1", "::ffff:8.8.8.8",
		"::ffff:10.0.0.1", "::ffff:c0a8:1", "::ffff:808:808", "2a01:4f8::1%eth0", "2a01::1::2", "1:2:3:4:5:6:7:8",
		"1:2:3:4:5:6:7:8:9", "1::2:3:4:5:6:7:8", "2001:db8::", "64:ff9b::1.2.3.4", "1:2:3:4:5:6:1.2.3.4",
		"1:2:3:4:5:6:7:1.2.3.4", "::1.2.3.4", ":1::2", "1::2:", "abcde::1", "4000::1", "::ffff:1.2.3.04", "1:2",
		"0.0.0.0", "::ffff:0.0.0.0", "239.1.1.1", "", " ", "x",
	}
	sh := strings.Join(funcs, "") + `for a in "$@"; do rc=0; is_public_ip "$a" || rc=$?; echo "$rc"; done` + "\n"
	out, err := exec.Command(bash, append([]string{"-euo", "pipefail", "-c", sh, "check"}, addrs...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got := strings.Fields(string(out))
	if len(got) != len(addrs) {
		t.Fatalf("%d answers for %d addresses: %s", len(got), len(addrs), out)
	}
	for i, a := range addrs {
		want := "0"
		if _, err := ParseServerIPs([]string{a}, true); err != nil || strings.TrimSpace(a) == "" {
			want = "2"
		} else if _, err := ParseServerIPs([]string{a}, false); err != nil {
			want = "1"
		}
		if got[i] != want {
			t.Errorf("%q: install.sh says %s, ownpaneld %s", a, got[i], want)
		}
	}
}
