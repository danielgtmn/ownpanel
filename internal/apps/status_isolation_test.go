//go:build podman && linux

package apps_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// The status, use and output of a running app (#145), against the real
// app service (see isolation_test.go for how to run these).

func init() {
	// Inside the container: an app that prints its secret, escape
	// sequences and a very long line, holds memory and prints on.
	if os.Getenv(modeEnv) == "noisy" {
		noisy()
		os.Exit(0)
	}
}

var held []byte

func noisy() {
	fmt.Println("noisy started, the secret is", os.Getenv("APP_SECRET"))
	fmt.Println("\x1b[31mred\x1b[0m \x1b]0;window title\x07 \u202eevil done")
	fmt.Println(strings.Repeat("L", 40000))
	held = make([]byte, 60<<20)
	for i := range held {
		held[i] = byte(i)
	}
	go func() {
		for i := 0; ; i++ {
			fmt.Println("tick", i)
			time.Sleep(200 * time.Millisecond)
		}
	}()
	serve()
}

func TestStatusUsageAndLogs(t *testing.T) {
	c := client(t)
	v := start(t, c, "iso-logs", "noisy", nil, apps.Limits{MemoryBytes: 256 << 20})

	// What it uses, against its limits.
	var in apps.Instance
	waitFor(t, "the usage", 30*time.Second, func() bool {
		in = v.get(t)
		return in.Usage != nil && in.Usage.MemoryBytes > 50<<20
	})
	u := in.Usage
	t.Logf("usage: %+v, limits %+v", *u, in.Limits)
	if u.MemoryBytes > in.Limits.MemoryBytes+128<<20 || u.Processes < 1 || u.CPUMillis < 0 || u.CPUMillis > 4*in.Limits.CPUMillis || u.At == "" {
		t.Errorf("usage out of range: %+v", *u)
	}

	// The kept output: secret blanked out, escapes gone, long line cut.
	waitFor(t, "the output", 15*time.Second, func() bool { return strings.Contains(v.log(t), "tick 3") })
	log := v.log(t)
	if strings.Contains(log, secretVal) || !strings.Contains(log, "the secret is ***") {
		t.Errorf("the secret is not blanked out")
	}
	if strings.ContainsAny(log, "\x1b\x07\u202e") || !strings.Contains(log, "red  evil done") {
		t.Errorf("escape sequences are left: %q", firstLine(log, "red"))
	}
	long := firstLine(log, "LLLL")
	if _, text, ok := apps.SplitLogLine(long); !ok || len(text) > apps.MaxLogLine || !strings.HasSuffix(text, apps.LogLineCut) {
		t.Errorf("the long line is not cut: %d bytes", len(long))
	}
	// On the disk too: the kept log has no secret, the raw buffer is small.
	dir := "/var/lib/ownpanel-apps/work/apps/iso-logs/logs"
	kept, err := os.ReadFile(filepath.Join(dir, v.ver+".log"))
	if err != nil || strings.Contains(string(kept), secretVal) || !strings.Contains(string(kept), "the secret is ***") {
		t.Errorf("kept log on disk: %v, has secret %v", err, strings.Contains(string(kept), secretVal))
	}
	if st, err := os.Stat(filepath.Join(dir, v.ver+".out")); err != nil || st.Size() > apps.RawLogBytes+64<<10 {
		t.Errorf("raw buffer: %v %v", st, err)
	}

	// The live log: the end first, then new lines as they come.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var lines []string
	tail := -1
	err = c.FollowLog(ctx, v.app, v.ver, 4096, func(at, text string) error {
		lines = append(lines, text)
		if tail < 0 && strings.HasPrefix(text, "tick ") {
			tail = len(lines)
		}
		if len(lines) > 40 {
			cancel()
		}
		return nil
	})
	if err != nil || len(lines) <= 40 {
		t.Errorf("live log: %v, %d lines", err, len(lines))
	}
	for _, l := range lines {
		if strings.Contains(l, secretVal) {
			t.Error("the live log has the secret")
		}
	}

	// Stopped: no use; started again: it runs.
	if in, err := c.Stop(context.Background(), v.app, v.ver); err != nil || in.State != apps.StateStopped || in.Usage != nil {
		t.Fatalf("stop: %+v %v", in, err)
	}
	if in, err := c.Start(context.Background(), v.app, v.ver); err != nil || in.State != apps.StateRunning {
		t.Fatalf("start: %+v %v", in, err)
	}
}

func firstLine(log, has string) string {
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, has) {
			return l
		}
	}
	return ""
}

// TestKeepNoisyApp leaves a noisy app running for a look through the
// panel: OWNPANEL_APPTEST_KEEP=<site>/<version> runs it as that site's app
// and keeps it (remove it with the socket's DELETE). Skipped otherwise.
func TestKeepNoisyApp(t *testing.T) {
	keep := os.Getenv("OWNPANEL_APPTEST_KEEP")
	app, ver, ok := strings.Cut(keep, "/")
	if !ok {
		t.Skip("OWNPANEL_APPTEST_KEEP=<site>/<version> is not set")
	}
	c := client(t)
	in, err := c.Run(context.Background(), app, ver, apps.Spec{Image: image(t), Port: appPort,
		Env: map[string]string{modeEnv: "noisy", idEnv: "kept"}, Secrets: map[string]string{"APP_SECRET": secretVal},
		Limits: apps.Limits{MemoryBytes: 256 << 20}})
	if err != nil || in.State != apps.StateRunning {
		t.Fatalf("run: %+v %v", in, err)
	}
}
