//go:build linux

package worker

import (
	"errors"

	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// FilterGuard checks the packet filter that keeps apps away from this
// server and lets only the web server reach them
// (deploy/ownpanel-apps-setup) by trying it (sandbox.Refused). Both are
// one nftables table, set in one transaction, so one test covers both.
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
	return errors.New("the packet filter for apps is not active: a test packet to this server was not refused (is ownpanel-apps-setup running, and was the firewall flushed?)")
}

// NewDisk returns the app disk.
func NewDisk() Disk { return sandbox.QuotaDisk{Name: "app disk"} }
