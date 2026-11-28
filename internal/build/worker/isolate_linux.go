//go:build linux

package worker

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"syscall"
)

// Isolate is `ownpaneld build-isolate -work W -slot S [-hide D]… -- PROG ARGS…`
// (see IsolateCommand). It must run as root of a user namespace (inside
// `podman unshare`); it makes a mount namespace of its own in which W is an
// empty memory file system with only S bound back, and each D is empty
// too, then executes PROG there. It never returns on success.
func Isolate(args []string) error {
	iso, err := parseIsolate(args)
	if err != nil {
		return err
	}
	// The namespace is the calling thread's; the program replaces this
	// process from the same thread.
	runtime.LockOSThread()
	if err := syscall.Unshare(syscall.CLONE_NEWNS); err != nil {
		return fmt.Errorf("a mount namespace of its own: %w (is this inside podman unshare?)", err)
	}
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
	empty := func(dir string) error {
		return syscall.Mount("ownpanel-isolate", dir, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "mode=0700,size=1m")
	}
	if err := empty(iso.work); err != nil {
		return fmt.Errorf("hiding the build disk: %w", err)
	}
	for _, d := range iso.hide {
		if _, err := os.Lstat(d); err != nil {
			continue // nothing to hide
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
	slot.Close()
	return syscall.Exec(iso.argv[0], iso.argv, os.Environ())
}
