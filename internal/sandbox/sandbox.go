// Package sandbox holds what the build service (internal/build/worker) and
// the app service (internal/apps/worker) both need from the server to keep
// code nobody reviewed in its place: a disk of their own with kernel
// quotas (QuotaDisk), the test that root's packet filter for their user is
// in place (Refused), the control group systemd delegated to them
// (Cgroups), and rootless Podman run with configuration files of their own
// (Podman). Each service builds its own container command lines; this
// package never decides what a container may do.
package sandbox

import (
	"bytes"
	"errors"
	"os/exec"
	"strconv"
	"strings"
)

// Usage is what statfs reports for a folder of a QuotaDisk.
type Usage struct {
	TotalBytes, FreeBytes int64
	Files, FreeFiles      int64
}

// UsedBytes is TotalBytes minus FreeBytes.
func (u Usage) UsedBytes() int64 { return u.TotalBytes - u.FreeBytes }

// Near tells whether got is within 2 % of want: a file system rounds to
// blocks and keeps a little for itself, so a quota never reads back exactly.
func Near(got, want int64) bool {
	d := got - want
	if d < 0 {
		d = -d
	}
	return d <= want/50
}

// AtLeast tells whether version (e.g. "4.3.1") is at least want.
func AtLeast(version string, want [2]int) bool {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(strings.TrimFunc(parts[1], func(r rune) bool { return r < '0' || r > '9' }))
	if err1 != nil || err2 != nil {
		return false
	}
	return major > want[0] || major == want[0] && minor >= want[1]
}

// ExitCode is the exit code of a command that ran, or -1.
func ExitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// LimitedBuffer keeps the first n bytes written to it and drops the rest
// without an error, so a chatty command can never fill the memory.
type LimitedBuffer struct {
	B *bytes.Buffer
	N int
}

func (l *LimitedBuffer) Write(p []byte) (int, error) {
	if room := l.N - l.B.Len(); room > 0 {
		l.B.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
