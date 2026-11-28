//go:build linux

package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// TestMain lets the test binary act as ownpaneld build-isolate: Isolate
// starts itself again through os.Executable.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == IsolateCommand {
		_ = Isolate(os.Args[2:])
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// TestIsolate runs build-isolate in a user namespace of its own (as
// podman unshare would) on a layout like the build disk, and looks at the
// view from inside: only its own slot, the hidden folder empty, only its
// own processes, no way out through /proc. It needs unprivileged user
// namespaces and skips without them.
func TestIsolate(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	own := filepath.Join(work, "slots", "1")
	for _, d := range []string{own, filepath.Join(work, "slots", "2"), filepath.Join(work, "results"), filepath.Join(dir, "hidden")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(own, "mine"), []byte("own-slot-file\n"), 0o600)
	os.WriteFile(filepath.Join(work, "slots", "2", "secret"), []byte("acme-other-slot\n"), 0o600)
	os.WriteFile(filepath.Join(work, "results", "1.image.tar"), []byte("acme-result\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "hidden", "sock"), []byte("acme-hidden\n"), 0o600)

	script := strings.Join([]string{
		"find " + work,
		"cat " + own + "/mine",
		"cat " + work + "/slots/2/secret " + work + "/results/1.image.tar " + dir + "/hidden/sock 2>/dev/null",
		"for p in /proc/[0-9]*; do cat $p/root" + work + "/slots/2/secret 2>/dev/null; done",
		"echo pids $(ls -d /proc/[0-9]* | wc -l)",
		"exit 7",
	}, "; ")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	argv := IsolateArgs(self, work, own, []string{filepath.Join(dir, "hidden")}, []string{"/bin/sh", "-c", script})
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil && cmd.ProcessState == nil {
		t.Skipf("no user namespaces here: %v", err)
	}
	if strings.Contains(text, "could not be made") {
		t.Skipf("this system does not allow the view (no user namespaces for unprivileged users?): %s", text)
	}
	if code := cmd.ProcessState.ExitCode(); code != 7 {
		t.Errorf("exit status %d, want the program's 7:\n%s", code, text)
	}
	if !strings.Contains(text, "own-slot-file") {
		t.Errorf("the own slot is not there:\n%s", text)
	}
	for _, secret := range []string{"acme-other-slot", "acme-result", "acme-hidden", filepath.Join(work, "results"), filepath.Join(work, "slots", "2")} {
		if strings.Contains(text, secret) {
			t.Errorf("visible in the view: %s\n%s", secret, text)
		}
	}
	// The view's init, the shell, its subshell, ls and wc.
	for _, line := range strings.Split(text, "\n") {
		if n, ok := strings.CutPrefix(line, "pids "); ok {
			if c, _ := strconv.Atoi(strings.TrimSpace(n)); c == 0 || c > 6 {
				t.Errorf("the view sees %s processes", n)
			}
		}
	}
}
