//go:build linux

package worker

import (
	"errors"

	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// QuotaDisk is the build disk as set up by deploy/ownpanel-build-setup: an
// ext4 file system of its own, mounted with nosuid, nodev and project
// quotas (see sandbox.QuotaDisk).
type QuotaDisk struct{}

var buildDisk = sandbox.QuotaDisk{Name: "build disk"}

// Check implements Disk.
func (QuotaDisk) Check(dir string) error { return buildDisk.Check(dir) }

// SetProject implements Disk.
func (QuotaDisk) SetProject(dir string, id uint32) error { return buildDisk.SetProject(dir, id) }

// Project implements Disk.
func (QuotaDisk) Project(dir string) (uint32, error) { return buildDisk.Project(dir) }

// Usage implements Disk.
func (QuotaDisk) Usage(dir string) (Usage, error) { return buildDisk.Usage(dir) }

// FilterGuard checks the packet filter that keeps builds away from this
// server (deploy/ownpanel-build-setup) by trying it (sandbox.Refused).
type FilterGuard struct{}

// Protected implements Guard.
func (FilterGuard) Protected() error {
	refused, err := sandbox.Refused()
	if err != nil {
		return err
	}
	if refused {
		return nil
	}
	return errors.New("the packet filter for builds is not active: a test packet to this server was not refused (is ownpanel-build-setup running, and was the firewall flushed?)")
}
