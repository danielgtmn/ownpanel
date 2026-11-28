package panel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

type fakeApps struct {
	st  apps.Status
	err error
}

func (f *fakeApps) Status(context.Context) (apps.Status, error) { return f.st, f.err }

func TestAppAvailability(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()
	member := Actor{UserID: "2", Name: "bob", Via: ViaSession}
	if _, err := svc.AppAvailability(ctx, member); KindOf(err) != Forbidden {
		t.Errorf("a member may see it: %v", err)
	}

	got, err := svc.AppAvailability(ctx, admin)
	if err != nil || got.Available || got.Reason != apps.UnavailableNotConfigured {
		t.Errorf("not configured: %+v %v", got, err)
	}

	fa := &fakeApps{st: apps.Status{
		Available: true, Apps: 2, MaxApps: 20, Running: 3, Failing: 1, Unhealthy: 1,
		MaxLimits: apps.MaxLimits, DefaultLimits: apps.DefaultLimits, AppBytes: 128 << 20, DiskBytes: 6 << 30, FreeBytes: 5 << 30,
	}}
	svc.apps = fa
	got, _ = svc.AppAvailability(ctx, admin)
	if !got.Available || got.Apps != 2 || got.MaxApps != 20 || got.Running != 3 || got.Failing != 1 || got.Unhealthy != 1 ||
		got.MaxMemoryBytes != apps.MaxLimits.MemoryBytes || got.DefaultCPUMillis != apps.DefaultLimits.CPUMillis || got.AppBytes != 128<<20 {
		t.Errorf("ready: %+v", got)
	}

	fa.st = apps.Status{Reason: apps.UnavailableNetwork, Detail: "the filter\nis gone"}
	got, _ = svc.AppAvailability(ctx, admin)
	if got.Available || got.Reason != apps.UnavailableNetwork || got.Detail != "the filter is gone" {
		t.Errorf("network: %+v", got)
	}
	fa.st = apps.Status{Reason: "<script>"}
	if got, _ = svc.AppAvailability(ctx, admin); got.Reason != apps.UnavailableWorker {
		t.Errorf("unknown reason: %+v", got)
	}

	// The service does not answer: install.sh's record says why.
	fa.err = errors.New("connection refused")
	if got, _ = svc.AppAvailability(ctx, admin); got.Reason != apps.UnavailableWorker {
		t.Errorf("not answering: %+v", got)
	}
	state := filepath.Join(t.TempDir(), "apps")
	svc.appsStateFile = state
	os.WriteFile(state, []byte("state=unavailable\nreason=off\ndetail=turned off with install.sh --no-apps\n"), 0o644)
	got, _ = svc.AppAvailability(ctx, admin)
	if got.Reason != apps.UnavailableOff || got.Detail != "turned off with install.sh --no-apps" {
		t.Errorf("from the record: %+v", got)
	}
	os.WriteFile(state, []byte("state=ready\nreason=\ndetail=\n"), 0o644)
	if got, _ = svc.AppAvailability(ctx, admin); got.Reason != apps.UnavailableWorker {
		t.Errorf("ready record: %+v", got)
	}
}
