package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// healthServer answers /health with the status in code.
func healthServer(t *testing.T, port int, code *atomic.Int32) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" || r.Header.Get("User-Agent") != "ownpanel-health-check" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(int(code.Load()))
	}))
	t.Cleanup(srv.Close)
	healthMu.Lock()
	healthAddrs[port] = strings.TrimPrefix(srv.URL, "http://")
	healthMu.Unlock()
	t.Cleanup(func() {
		healthMu.Lock()
		delete(healthAddrs, port)
		healthMu.Unlock()
	})
}

func healthSpec() apps.Spec {
	s := spec()
	s.Health = &apps.HealthCheck{Path: "/health", IntervalSeconds: 1, TimeoutSeconds: 1, StartSeconds: 5}
	return s
}

func instanceOf(t *testing.T, e *env, ver string) apps.Instance {
	t.Helper()
	in, err := e.w.Get("shop", ver)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestHealthCheck(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	var code atomic.Int32
	code.Store(503)
	healthServer(t, 20000, &code)

	in, err := e.w.RunVersion(ctx, "shop", "v1", healthSpec())
	if err != nil || in.Health != apps.HealthStarting {
		t.Fatalf("a new version: %+v %v", in, err)
	}
	// Failures within the start period do not count.
	for range 4 {
		e.clock.add(time.Second)
		time.Sleep(20 * time.Millisecond)
	}
	if in := instanceOf(t, e, "v1"); in.Health != apps.HealthStarting || in.HealthFailures == 0 || !strings.Contains(in.HealthMessage, "503") {
		t.Fatalf("within the start period: %+v", in)
	}
	// The first good answer: healthy.
	code.Store(204)
	waitFor(t, "healthy", func() bool { e.clock.add(time.Second); return instanceOf(t, e, "v1").Health == apps.HealthHealthy })
	if in := instanceOf(t, e, "v1"); in.HealthFailures != 0 || in.HealthMessage != "" {
		t.Errorf("healthy: %+v", in)
	}
	// It turns unhealthy after three failures in a row, and that is
	// reported, not acted on: the container keeps running.
	code.Store(500)
	waitFor(t, "unhealthy", func() bool { e.clock.add(time.Second); return instanceOf(t, e, "v1").Health == apps.HealthUnhealthy })
	if in := instanceOf(t, e, "v1"); in.HealthFailures < apps.HealthFailures || in.State != apps.StateRunning || in.Restarts != 0 || in.LongUnhealthy {
		t.Errorf("unhealthy: %+v", in)
	}
	if st := e.w.Status(); st.Unhealthy != 1 {
		t.Errorf("status: %+v", st)
	}
	e.clock.add(apps.UnhealthyLong)
	if in := instanceOf(t, e, "v1"); !in.LongUnhealthy {
		t.Errorf("unhealthy for long: %+v", in)
	}
	if e.rt.startCount() != 1 {
		t.Errorf("a failed health check restarted the app")
	}
	// 3xx counts by default, not with "2xx".
	code.Store(302)
	waitFor(t, "healthy on a redirect", func() bool { e.clock.add(time.Second); return instanceOf(t, e, "v1").Health == apps.HealthHealthy })

	// Changing only the check makes no new container.
	s := healthSpec()
	s.Health.Statuses = "2xx"
	if _, err := e.w.RunVersion(ctx, "shop", "v1", s); err != nil {
		t.Fatal(err)
	}
	if e.rt.startCount() != 1 {
		t.Errorf("changing the health check made a new container")
	}
	waitFor(t, "unhealthy on a redirect with 2xx", func() bool { e.clock.add(time.Second); return instanceOf(t, e, "v1").Health == apps.HealthUnhealthy })

	// Without a check there is no health, and a stopped version has none.
	if _, err := e.w.RunVersion(ctx, "shop", "v2", spec()); err != nil {
		t.Fatal(err)
	}
	if in := instanceOf(t, e, "v2"); in.Health != "" {
		t.Errorf("no check: %+v", in)
	}
	if in, _ := e.w.StopVersion(ctx, "shop", "v1"); in.Health != "" {
		t.Errorf("stopped: %+v", in)
	}
}

// A version that never answers becomes unhealthy once its start period is
// over.
func TestHealthNeverHealthy(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", healthSpec()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "unhealthy", func() bool { e.clock.add(time.Second); return instanceOf(t, e, "v1").Health == apps.HealthUnhealthy })
	if in := instanceOf(t, e, "v1"); !strings.Contains(in.HealthMessage, "does not accept connections") {
		t.Errorf("message: %q", in.HealthMessage)
	}
}

func TestHealthCheckValidate(t *testing.T) {
	for _, h := range []apps.HealthCheck{
		{Path: "health"}, {Path: "//evil.example/x"}, {Path: "/a b"}, {Path: "/\n"}, {Path: "/" + strings.Repeat("a", 600)},
		{Path: "/h", Statuses: "5xx"}, {Path: "/h", IntervalSeconds: 301}, {Path: "/h", IntervalSeconds: 2, TimeoutSeconds: 3},
		{Path: "/h", TimeoutSeconds: 61, IntervalSeconds: 100}, {Path: "/h", StartSeconds: 601}, {Path: "/h", IntervalSeconds: -1},
	} {
		if h.Validate() == nil {
			t.Errorf("%+v was accepted", h)
		}
	}
	for _, h := range []apps.HealthCheck{{Path: "/"}, {Path: "/health?full=1"}, {Path: "/api/v1/ok", Statuses: "2xx", IntervalSeconds: 30, TimeoutSeconds: 5, StartSeconds: 120}} {
		if err := h.Validate(); err != nil {
			t.Errorf("%+v: %v", h, err)
		}
	}
}
