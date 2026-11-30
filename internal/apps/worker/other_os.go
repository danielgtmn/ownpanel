//go:build !linux

package worker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"os"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/apps/appdata"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// On other systems apps are unavailable; the types exist so the daemon
// builds everywhere.

// Podman is only implemented on Linux.
type Podman struct {
	Agent, Work, DataMount string
	Log                    *slog.Logger
}

var errNotLinux = unavailable(apps.UnavailableSystem, "apps only run on Linux")

// Check implements Runtime.
func (p *Podman) Check(context.Context, int) (RuntimeInfo, error) { return RuntimeInfo{}, errNotLinux }

// Containers implements Runtime.
func (p *Podman) Containers(context.Context) ([]Container, error) { return nil, errNotLinux }

// Start implements Runtime.
func (p *Podman) Start(context.Context, Start) error { return errNotLinux }

// Ended implements Runtime.
func (p *Podman) Ended(context.Context, string) (Ended, error) { return Ended{}, errNotLinux }

// Stop implements Runtime.
func (p *Podman) Stop(context.Context, string) error { return errNotLinux }

// Images implements Runtime.
func (p *Podman) Images(context.Context) ([]apps.Image, error) { return nil, errNotLinux }

// HasImage implements Runtime.
func (p *Podman) HasImage(context.Context, string) (bool, error) { return false, errNotLinux }

// PruneVolumes implements Runtime.
func (p *Podman) PruneVolumes(context.Context) error { return errNotLinux }

// Sweep implements Runtime.
func (p *Podman) Sweep(context.Context, []string) error { return errNotLinux }

// Matches implements Runtime.
func (p *Podman) Matches(Container, Start) bool { return false }

// Verify implements Runtime.
func (p *Podman) Verify(context.Context, Container, Start) error { return errNotLinux }

// RemoveImage implements Runtime.
func (p *Podman) RemoveImage(context.Context, string) error { return errNotLinux }

// SetResolvers implements Runtime.
func (p *Podman) SetResolvers(context.Context, string, []netip.Addr) error { return errNotLinux }

// RemoveTree implements Runtime.
func (p *Podman) RemoveTree(_ context.Context, dir string) error { return os.RemoveAll(dir) }

// LoadImage is only implemented on Linux.
func (p *Podman) LoadImage(context.Context, string) (string, error) { return "", errNotLinux }

// FilterGuard is only implemented on Linux.
type FilterGuard struct{}

// Protected implements Guard.
func (FilterGuard) Protected() error { return errors.New("apps only run on Linux") }

// NewDisk returns the app disk.
func NewDisk() Disk { return sandbox.QuotaDisk{Name: "app disk"} }

// PrepareData implements Runtime.
func (p *Podman) PrepareData(context.Context, string, int64) error { return errNotLinux }

// PackData implements Runtime.
func (p *Podman) PackData(context.Context, string, string, int64, appdata.PackOptions, io.Writer) error {
	return errNotLinux
}

// UnpackData implements Runtime.
func (p *Podman) UnpackData(context.Context, string, string, int64, io.Reader) error {
	return errNotLinux
}

// SwapData implements Runtime.
func (p *Podman) SwapData(context.Context, string) error { return errNotLinux }

// RepairData implements Runtime.
func (p *Podman) RepairData(context.Context, string, int64) error { return errNotLinux }

// DropData implements Runtime.
func (p *Podman) DropData(context.Context, string) error { return errNotLinux }

func checkDataMountPoint(string, string) error { return errNotLinux }

// PrepareSocket implements Runtime.
func (p *Podman) PrepareSocket(context.Context, string, int64) error { return errNotLinux }

// PrepareTLS implements Runtime.
func (p *Podman) PrepareTLS(context.Context, string, int64) error { return errNotLinux }

// Exec implements Runtime.
func (p *Podman) Exec(context.Context, string, string, string, io.Reader, io.Writer) (ExecResult, error) {
	return ExecResult{}, errNotLinux
}
