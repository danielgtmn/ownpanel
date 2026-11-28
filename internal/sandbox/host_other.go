//go:build !linux

package sandbox

import "errors"

// On other systems nothing of this works; the types exist so the daemon
// builds everywhere.

var errNotLinux = errors.New("only available on Linux")

// QuotaDisk is only implemented on Linux.
type QuotaDisk struct{ Name string }

// Check always fails.
func (QuotaDisk) Check(string) error { return errNotLinux }

// SetProject always fails.
func (QuotaDisk) SetProject(string, uint32) error { return errNotLinux }

// Project always fails.
func (QuotaDisk) Project(string) (uint32, error) { return 0, errNotLinux }

// Usage always fails.
func (QuotaDisk) Usage(string) (Usage, error) { return Usage{}, errNotLinux }

// Refused always fails.
func Refused() (bool, error) { return false, errNotLinux }

// MemTotal is unknown.
func MemTotal() int64 { return 0 }

// Cgroups is only implemented on Linux.
type Cgroups struct{ Base, Sub, Parent string }

// DelegateCgroups always fails.
func DelegateCgroups(string, string) (*Cgroups, error) { return nil, errNotLinux }

// Kill does nothing.
func (*Cgroups) Kill(string) {}

// KillTree does nothing.
func (*Cgroups) KillTree(string) error { return nil }

// Groups lists nothing.
func (*Cgroups) Groups() []string { return nil }

// OOMKills is always 0.
func (*Cgroups) OOMKills(string) int { return 0 }

// Populated finds nothing.
func (*Cgroups) Populated(string) []string { return nil }
