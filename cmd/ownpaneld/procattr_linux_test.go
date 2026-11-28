package main

import (
	"syscall"
	"testing"
)

func TestChildAttr(t *testing.T) {
	cred := &syscall.Credential{Uid: 1, Gid: 1}
	a := childAttr(cred)
	if !a.Setsid || a.Pdeathsig != syscall.SIGTERM || a.Credential != cred || a.Setctty || a.Noctty {
		t.Fatalf("child attributes: %+v", a)
	}
}
