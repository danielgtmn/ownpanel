//go:build !linux

package main

import "syscall"

// childAttr returns the process attributes of a child root starts as cred
// (nil: as ourselves): a session of its own, without a controlling terminal
// (see procattr_linux.go).
func childAttr(cred *syscall.Credential) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Credential: cred, Setsid: true}
}
