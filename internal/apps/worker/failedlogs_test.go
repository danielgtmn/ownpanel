package worker

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// A version let go after it failed keeps the end of its log, one per app,
// until the next one replaces it or the version is removed for good.
func TestFailedVersionKeepsLog(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	run := func(ver string) {
		t.Helper()
		e.rt.mu.Lock()
		e.rt.images[testImage] = true // pruned with the version before
		e.rt.mu.Unlock()
		if _, err := e.w.RunVersion(ctx, "shop", ver, spec()); err != nil {
			t.Fatal(err)
		}
	}
	run("v1")
	e.w.pumpLogs()
	appendRaw(t, e, "shop", "v1",
		"2026-11-28T12:00:00.000000000+00:00 stdout F starting",
		"2026-11-28T12:00:01.000000000+00:00 stderr F cannot reach the database with s3cr3t-value")
	if err := e.w.ForgetVersion(ctx, "shop", "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.w.keptLogPath("shop", "v1")); !os.IsNotExist(err) {
		t.Errorf("the version's own log stayed: %v", err)
	}
	want := "2026-11-28T12:00:00Z starting\n2026-11-28T12:00:01Z cannot reach the database with ***\n"
	if got := readLogText(t, e, "shop", "v1", 0); got != want {
		t.Errorf("failed log:\n%q\nwant\n%q", got, want)
	}
	if got := readLogText(t, e, "shop", "v1", 70); got != "2026-11-28T12:00:01Z cannot reach the database with ***\n" {
		t.Errorf("tail: %q", got)
	}
	if _, err := e.w.Get("shop", "v1"); err == nil {
		t.Error("the version is still listed")
	}

	// Through the socket, also as a live log that ends at once.
	srv := httptest.NewServer(e.w.Handler())
	defer srv.Close()
	for _, p := range []string{"/apps/shop/v1/log", "/apps/shop/v1/log/follow"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(body) != want {
			t.Errorf("%s: %d %q", p, resp.StatusCode, body)
		}
	}

	// The next failed version of the app replaces it.
	run("v2")
	appendRaw(t, e, "shop", "v2", "2026-11-28T13:00:00.000000000+00:00 stdout F out of memory")
	if err := e.w.ForgetVersion(ctx, "shop", "v2"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.w.logEnd("shop", "v1", 0, false); err == nil {
		t.Error("the older failed log stayed")
	}
	if got := readLogText(t, e, "shop", "v2", 0); !strings.Contains(got, "out of memory") {
		t.Errorf("v2: %q", got)
	}

	// A version that ran healthy keeps nothing.
	run("v3")
	appendRaw(t, e, "shop", "v3", "2026-11-28T14:00:00.000000000+00:00 stdout F fine")
	e.w.mu.Lock()
	v := e.w.versions[key{"shop", "v3"}]
	v.state, v.health.state = apps.StateRunning, apps.HealthHealthy
	e.w.mu.Unlock()
	if err := e.w.ForgetVersion(ctx, "shop", "v3"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.w.logEnd("shop", "v3", 0, false); err == nil {
		t.Error("a healthy version's log was kept")
	}
	if got := readLogText(t, e, "shop", "v2", 0); !strings.Contains(got, "out of memory") {
		t.Errorf("v2 after v3: %q", got)
	}

	// Removed for good (its release is gone): the log goes too.
	if err := e.w.RemoveVersion(ctx, "shop", "v2"); err != nil && !strings.Contains(err.Error(), "no version") {
		t.Fatal(err)
	}
	if _, _, err := e.w.logEnd("shop", "v2", 0, false); err == nil {
		t.Error("the failed log stayed after the removal")
	}
}

// The kept logs of failed versions are bounded together.
func TestFailedLogsBounded(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	dir := e.w.failedLogDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range maxFailedLogs + 5 {
		os.WriteFile(e.w.failedLogPath("app"+strings.Repeat("x", i), "v1"), []byte("x\n"), 0o600)
	}
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	appendRaw(t, e, "shop", "v1", "2026-11-28T12:00:00.000000000+00:00 stdout F "+strings.Repeat("y", 1000))
	for i := range 200 {
		appendRaw(t, e, "shop", "v1", "2026-11-28T12:00:01.000000000+00:00 stdout F line "+strings.Repeat("z", 1000)+string(rune('a'+i%26)))
	}
	if err := e.w.ForgetVersion(ctx, "shop", "v1"); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != maxFailedLogs {
		t.Errorf("%d kept logs", len(entries))
	}
	fi, err := os.Stat(e.w.failedLogPath("shop", "v1"))
	if err != nil || fi.Size() > maxFailedLogBytes {
		t.Errorf("%v %v", fi, err)
	}
}
