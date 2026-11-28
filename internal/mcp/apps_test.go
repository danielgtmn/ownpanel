package mcp

import (
	"context"
	"sync"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/panel"
)

// The tools of apps.go and their annotations (see TestToolsAndAnnotations).
var _ = expectTools(map[string]toolWant{
	"get_site_app":      {readOnly: true, idempotent: true},
	"read_site_app_log": {readOnly: true, idempotent: true},
	"restart_site_app":  {},
	"stop_site_app":     {destructive: true, idempotent: true},
	"list_apps":         {readOnly: true, idempotent: true},
})

// fakeApps runs the app of the site "shop".
type fakeApps struct {
	mu sync.Mutex
	in apps.Instance
}

func (f *fakeApps) Status(context.Context) (apps.Status, error) {
	return apps.Status{Available: true}, nil
}

func (f *fakeApps) List(context.Context) ([]apps.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []apps.Instance{f.in}, nil
}

func (f *fakeApps) set(app, version, state, desired string) (apps.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if app != f.in.App || version != f.in.Version {
		return apps.Instance{}, &apps.Error{Status: 404, Message: "no such version"}
	}
	f.in.State, f.in.Desired = state, desired
	return f.in, nil
}

func (f *fakeApps) Stop(_ context.Context, app, version string) (apps.Instance, error) {
	return f.set(app, version, apps.StateStopped, apps.DesiredStopped)
}

func (f *fakeApps) Start(_ context.Context, app, version string) (apps.Instance, error) {
	return f.set(app, version, apps.StateRunning, apps.DesiredRunning)
}

func (f *fakeApps) Log(context.Context, string, string, int) (string, error) {
	return "2026-11-28T12:00:00Z listening\n2026-11-28T12:00:01Z key ***\x1b[0m\n", nil
}

func (f *fakeApps) FollowLog(context.Context, string, string, int, func(at, text string) error) error {
	return nil
}

func TestAppTools(t *testing.T) {
	fa := &fakeApps{in: apps.Instance{App: "shop", Version: "v1", State: apps.StateRunning, Desired: apps.DesiredRunning,
		Limits: apps.DefaultLimits, Usage: &apps.Usage{MemoryBytes: 80 << 20, CPUMillis: 30, Processes: 5, At: "2026-11-28T12:00:05Z"}}}
	e := newEnvWith(t, "panel.example.com", func(c *panel.Config) { c.Apps = fa })
	ctx := context.Background()
	for _, name := range []string{"shop", "blog"} {
		if _, err := e.svc.SaveSite(ctx, e.admin, name, nil); err != nil {
			t.Fatal(err)
		}
	}
	shopOnly := e.token(t, "write", "shop-only", []string{"blog"})
	cs := e.connect(t, e.write)
	rcs := e.connect(t, e.read)

	var app siteAppOutput
	ok(t, call_(t, rcs, "get_site_app", map[string]any{"site": "shop"}), &app)
	if len(app.Versions) != 1 || app.Versions[0].State != "running" || app.Versions[0].Usage == nil || app.Versions[0].Usage.MemoryBytes != 80<<20 {
		t.Errorf("app: %+v", app)
	}
	refused(t, call_(t, rcs, "get_site_app", map[string]any{"site": "blog"}), "not found")
	refused(t, call_(t, rcs, "get_site_app", map[string]any{"site": "missing"}), "not found")
	refused(t, call_(t, e.connect(t, shopOnly), "get_site_app", map[string]any{"site": "shop"}), "not found")

	var log appLogOutput
	ok(t, call_(t, rcs, "read_site_app_log", map[string]any{"site": "shop"}), &log)
	if log.Version != "v1" || len(log.Lines) != 2 || log.Lines[1].Text != "key ***" {
		t.Errorf("log: %+v", log)
	}
	refused(t, call_(t, rcs, "read_site_app_log", map[string]any{"site": "blog"}), "not found")

	refused(t, call_(t, rcs, "stop_site_app", map[string]any{"site": "shop"}), "only read")
	var v appVersionInfo
	ok(t, call_(t, cs, "stop_site_app", map[string]any{"site": "shop"}), &v)
	if v.State != "stopped" || !v.Stopped {
		t.Errorf("stop: %+v", v)
	}
	ok(t, call_(t, cs, "restart_site_app", map[string]any{"site": "shop", "version": "v1"}), &v)
	if v.State != "running" {
		t.Errorf("restart: %+v", v)
	}
	refused(t, call_(t, cs, "restart_site_app", map[string]any{"site": "shop", "version": "v9"}), "not found")

	var all appsOverviewOutput
	ok(t, call_(t, cs, "list_apps", map[string]any{}), &all)
	if len(all.Apps) != 1 || all.Apps[0].Site != "shop" || !all.Apps[0].Known {
		t.Errorf("overview: %+v", all)
	}
	refused(t, call_(t, rcs, "list_apps", map[string]any{}), "")
}
