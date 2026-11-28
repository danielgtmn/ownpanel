package main

import "syscall"

// childAttr returns the process attributes of a child root starts as cred
// (nil: as ourselves). The child gets a session of its own, so it has no
// controlling terminal: it cannot open /dev/tty to write past the output
// cleaning or push keystrokes into root's terminal. Pdeathsig stops it when
// we die, since Ctrl-C no longer reaches it (Go sets it after changing the
// ids, so the change does not clear it). SIGTERM, not SIGKILL, so the child
// that talks to the target still releases its lock there.
func childAttr(cred *syscall.Credential) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Credential: cred, Setsid: true, Pdeathsig: syscall.SIGTERM}
}
