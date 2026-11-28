//go:build linux

package worker

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"
)

// Isolate is `ownpaneld build-isolate -work W -slot S [-hide D]… -- PROG ARGS…`
// (see IsolateCommand). It must run as root of a user namespace (inside
// `podman unshare`). It starts itself again in a mount namespace and a
// process namespace of their own. There, as process 1, it makes W an
// empty memory file system with only S bound back and each D empty, mounts
// a /proc of the new process namespace (so no process outside it, and none
// of another build, can be reached through /proc/PID/root), runs PROG as
// its child, collects every orphan, and ends with PROG's exit status, which
// this process passes on. It does not return.
//
// When the view cannot be made, it exits with IsolateFailed and prints a
// line without any path (the build's log shows it); the details go to
// standard error only with OWNPANEL_ISOLATE_DETAIL=1 (the build service's
// own check, whose output goes to the service's log).
func Isolate(args []string) error {
	if len(args) > 0 && args[0] == isolateInit {
		isolateInitMain(args[1:])
	}
	if _, err := parseIsolate(args); err != nil {
		isolateFail(err)
	}
	cmd := &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS | syscall.CLONE_NEWPID, Pdeathsig: syscall.SIGKILL}
	self, err := os.Executable()
	if err != nil {
		isolateFail(err)
	}
	// Pdeathsig is bound to the thread that starts the process.
	runtime.LockOSThread()
	p, err := os.StartProcess(self, append([]string{self, IsolateCommand, isolateInit}, args...), &os.ProcAttr{
		Env: os.Environ(), Files: []*os.File{os.Stdin, os.Stdout, os.Stderr}, Sys: cmd,
	})
	if err != nil {
		isolateFail(fmt.Errorf("a process namespace of its own: %w", err))
	}
	// Signals for the build go to its init, which passes them on.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		for s := range sigs {
			_ = p.Signal(s)
		}
	}()
	st, err := p.Wait()
	if err != nil {
		isolateFail(err)
	}
	os.Exit(exitStatus(st.Sys().(syscall.WaitStatus)))
	return nil
}

// IsolateFailed is the exit status of build-isolate when it could not
// make the view; the build service tells it apart from a failed build.
const IsolateFailed = 121

const isolateInit = "-init"

func isolateFail(err error) {
	fmt.Fprintln(os.Stderr, "ownpanel: the isolated view of the build could not be made")
	if os.Getenv("OWNPANEL_ISOLATE_DETAIL") == "1" {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(IsolateFailed)
}

func exitStatus(ws syscall.WaitStatus) int {
	switch {
	case ws.Exited():
		return ws.ExitStatus()
	case ws.Signaled():
		return 128 + int(ws.Signal())
	}
	return 1
}

// isolateInitMain is process 1 of the new process namespace.
func isolateInitMain(args []string) {
	iso, err := parseIsolate(args)
	if err != nil {
		isolateFail(err)
	}
	if err := makeView(iso); err != nil {
		isolateFail(err)
	}
	child, err := os.StartProcess(iso.argv[0], iso.argv, &os.ProcAttr{
		Env: os.Environ(), Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
	})
	if err != nil {
		isolateFail(err)
	}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		for s := range sigs {
			_ = child.Signal(s)
		}
	}()
	// Every process left in the namespace is a child of this one: collect
	// them all, remember the program's status. When this process ends, the
	// kernel kills whatever is still in the namespace.
	status := 1
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			break // no children left
		}
		if pid == child.Pid {
			status = exitStatus(ws)
			break
		}
	}
	os.Exit(status)
}

// makeView makes the mounts of the view, in this process's own mount
// namespace.
func makeView(iso isolation) error {
	// Nothing done here reaches the namespace it came from.
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("making the mounts private: %w", err)
	}
	// The slot, held open, so it can be bound back once W is covered. It
	// is opened in the new namespace: a bind mount's source must be one of
	// the caller's own mounts.
	slot, err := os.Open(iso.slot)
	if err != nil {
		return err
	}
	defer slot.Close()
	empty := func(dir string) error {
		return syscall.Mount("ownpanel-isolate", dir, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "mode=0700,size=1m")
	}
	if err := empty(iso.work); err != nil {
		return fmt.Errorf("hiding the build disk: %w", err)
	}
	for _, d := range iso.hide {
		if _, err := os.Lstat(d); errors.Is(err, fs.ErrNotExist) {
			continue // nothing to hide
		} else if err != nil {
			return err
		}
		if err := empty(d); err != nil {
			return fmt.Errorf("hiding %s: %w", d, err)
		}
	}
	if err := os.MkdirAll(iso.slot, 0o700); err != nil {
		return err
	}
	if err := syscall.Mount("/proc/self/fd/"+strconv.Itoa(int(slot.Fd())), iso.slot, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
		return fmt.Errorf("binding the slot back: %w", err)
	}
	// The processes of this namespace only.
	if err := syscall.Mount("proc", "/proc", "proc", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("a /proc of its own: %w", err)
	}
	return nil
}
