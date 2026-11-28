package worker

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// appendRaw appends lines to a version's raw log as the runtime writes it.
func appendRaw(t *testing.T, e *env, app, ver string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(e.w.rawLogPath(app, ver), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := f.WriteString(l + "\n"); err != nil {
			t.Fatal(err)
		}
	}
}

func readLogText(t *testing.T, e *env, app, ver string, n int) string {
	t.Helper()
	var b strings.Builder
	if err := e.w.Log(app, ver, n, &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// What an app prints is kept cleaned, with its secrets blanked out, before
// anything is written to the kept log.
func TestLogKeepsCleanedMaskedLines(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	sp := spec()
	sp.Secrets["DB_PASSWORD"] = "hunter2-very-secret"
	sp.Secrets["SHORT"] = "abc" // too short to blank out
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", sp); err != nil {
		t.Fatal(err)
	}
	appendRaw(t, e, "shop", "v1",
		"2026-11-28T12:00:00.100000000+00:00 stdout F listening on 3000",
		"2026-11-28T12:00:01.100000000+00:00 stderr P key is s3cr3t-",
		"2026-11-28T12:00:01.200000000+00:00 stderr F value",
		"2026-11-28T12:00:02.000000000+00:00 stdout F \x1b[31mred\x1b[0m \x1b]0;title\x07bell\x07 \x1b]8;;https://evil.example\x1b\\link\x1b]8;;\x1b\\ done\r",
		"2026-11-28T12:00:03.000000000+00:00 stdout F bad \xff\xfe utf8 \u202eevil\u202c tab\there",
		"2026-11-28T12:00:04.000000000+00:00 stdout F password hunter2-very-\x1b[1msecret and abc",
		"garbage that is not of the format",
		"2026-11-28T12:00:05.000000000+00:00 stdout F ",
	)
	e.w.pumpLogs()
	kept, err := os.ReadFile(e.w.keptLogPath("shop", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	want := "2026-11-28T12:00:00.1Z listening on 3000\n" +
		"2026-11-28T12:00:01.1Z key is ***\n" +
		"2026-11-28T12:00:02Z red bell link done\n" +
		"2026-11-28T12:00:03Z bad � utf8 evil tab\there\n" +
		"2026-11-28T12:00:04Z password *** and abc\n" +
		"2026-11-28T12:00:05Z \n"
	if string(kept) != want {
		t.Errorf("kept:\n%q\nwant\n%q", kept, want)
	}
	if strings.Contains(string(kept), "s3cr3t") || strings.Contains(string(kept), "hunter2") {
		t.Error("a secret was kept")
	}
	if got := readLogText(t, e, "shop", "v1", 0); got != want {
		t.Errorf("log:\n%q\nwant\n%q", got, want)
	}
	// Only the end, from a whole line on.
	if got := readLogText(t, e, "shop", "v1", 70); got != "2026-11-28T12:00:04Z password *** and abc\n2026-11-28T12:00:05Z \n" {
		t.Errorf("tail: %q", got)
	}
}

// A line longer than MaxLogLine is cut, also when it comes in parts, and a
// secret at the cut is still blanked out.
func TestLogCutsLongLines(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	sp := spec()
	secret := strings.Repeat("S", 100)
	sp.Secrets["LONG"] = secret
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", sp); err != nil {
		t.Fatal(err)
	}
	var parts []string
	text := strings.Repeat("x", apps.MaxLogLine-50) + secret + strings.Repeat("y", 3*apps.MaxLogLine)
	for i := 0; i < len(text); i += 8 << 10 {
		end := min(i+8<<10, len(text))
		parts = append(parts, "2026-11-28T12:00:00.000000001+00:00 stdout P "+text[i:end])
	}
	parts = append(parts, "2026-11-28T12:00:00.000000002+00:00 stdout F tail", "2026-11-28T12:00:01.000000000+00:00 stdout F next")
	appendRaw(t, e, "shop", "v1", parts...)
	e.w.pumpLogs()
	lines := strings.Split(strings.TrimSuffix(readLogText(t, e, "shop", "v1", apps.MaxLogTail), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d lines", len(lines))
	}
	_, first, _ := apps.SplitLogLine(lines[0])
	if len(first) > apps.MaxLogLine || !strings.HasSuffix(first, apps.LogLineCut) || strings.Contains(first, "SSSS") {
		t.Errorf("long line: %d bytes, ends %q", len(first), first[len(first)-20:])
	}
	if lines[1] != "2026-11-28T12:00:01Z next" {
		t.Errorf("next line: %q", lines[1])
	}
}

// The kept log never grows beyond the version's LogBytes: at half of it a
// new file starts and the older one is dropped.
func TestLogRotates(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	sp := spec()
	sp.Limits.LogBytes = 64 << 10
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", sp); err != nil {
		t.Fatal(err)
	}
	for batch := range 10 {
		var lines []string
		for i := range 200 {
			lines = append(lines, fmt.Sprintf("2026-11-28T12:%02d:%02d.%09d+00:00 stdout F line %d-%d %s", batch, i/10, i+1, batch, i, strings.Repeat("z", 40)))
		}
		appendRaw(t, e, "shop", "v1", lines...)
		e.w.pumpLogs()
	}
	path := e.w.keptLogPath("shop", "v1")
	a, _ := os.Stat(path)
	b, err := os.Stat(path + ".1")
	if err != nil {
		t.Fatal("no older file:", err)
	}
	if a.Size()+b.Size() > 64<<10 {
		t.Errorf("kept %d bytes, more than 64 KB", a.Size()+b.Size())
	}
	got := readLogText(t, e, "shop", "v1", apps.MaxLogTail)
	if !strings.HasSuffix(got, "line 9-199 "+strings.Repeat("z", 40)+"\n") || strings.Contains(got, "line 0-0 ") {
		t.Errorf("log does not end with the newest line or still has the oldest")
	}
	// Both files are read, in order, from a whole line on.
	if !strings.HasPrefix(got, "2026-") || int64(len(got)) <= a.Size() {
		t.Errorf("the older file was not read: %d bytes", len(got))
	}
}

// The runtime starts a new raw file when one is full (it renames a new one
// over it) or empties it: nothing is read twice and the rest of the old
// file is not lost.
func TestLogFollowsReplacedRawFile(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	appendRaw(t, e, "shop", "v1", "2026-11-28T12:00:00.000000000+00:00 stdout F one")
	e.w.pumpLogs()
	appendRaw(t, e, "shop", "v1", "2026-11-28T12:00:01.000000000+00:00 stdout F two")
	raw := e.w.rawLogPath("shop", "v1")
	os.WriteFile(raw+".tmp", []byte("2026-11-28T12:00:02.000000000+00:00 stdout F three\n"), 0o600)
	if err := os.Rename(raw+".tmp", raw); err != nil {
		t.Fatal(err)
	}
	e.w.pumpLogs()
	os.WriteFile(raw, nil, 0o600) // emptied in place
	e.w.pumpLogs()
	appendRaw(t, e, "shop", "v1", "2026-11-28T12:00:03.000000000+00:00 stdout F four")
	e.w.pumpLogs()
	want := "2026-11-28T12:00:00Z one\n2026-11-28T12:00:01Z two\n2026-11-28T12:00:02Z three\n2026-11-28T12:00:03Z four\n"
	if got := readLogText(t, e, "shop", "v1", 0); got != want {
		t.Errorf("log:\n%q\nwant\n%q", got, want)
	}
}

// After the service restarts, output it kept already is not kept again.
func TestLogResumesAfterRestart(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	appendRaw(t, e, "shop", "v1", "2026-11-28T12:00:00.000000000+00:00 stdout F one", "2026-11-28T12:00:01.000000000+00:00 stdout F two")
	e.w.pumpLogs()
	rt := e.rt
	e.close()

	e2 := start(t, work, rt)
	appendRaw(t, e2, "shop", "v1", "2026-11-28T12:00:02.000000000+00:00 stdout F three")
	e2.w.pumpLogs()
	want := "2026-11-28T12:00:00Z one\n2026-11-28T12:00:01Z two\n2026-11-28T12:00:02Z three\n"
	if got := readLogText(t, e2, "shop", "v1", 0); got != want {
		t.Errorf("log:\n%q\nwant\n%q", got, want)
	}
}

// The live log sends the end of the log, then every new line, cleaned and
// masked; it ends when the version is removed.
func TestFollowLog(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	appendRaw(t, e, "shop", "v1", "2026-11-28T12:00:00.000000000+00:00 stdout F before")
	srv := httptest.NewServer(e.w.Handler())
	defer srv.Close()

	if resp, err := http.Get(srv.URL + "/apps/shop/nope/log/follow"); err != nil || resp.StatusCode != 404 {
		t.Fatalf("unknown version: %v %v", resp, err)
	}
	if resp, err := http.Get(srv.URL + "/apps/shop/v1/log/follow?bytes=-1"); err != nil || resp.StatusCode != 400 {
		t.Fatalf("bad bytes: %v %v", resp, err)
	}
	resp, err := http.Get(srv.URL + "/apps/shop/v1/log/follow")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("follow: %v %v", resp, err)
	}
	defer resp.Body.Close()
	lines := make(chan string, 10)
	go func() {
		_ = apps.ReadLogLines(resp.Body, func(at, text string) error {
			lines <- at + " " + text
			return nil
		})
		close(lines)
	}()
	next := func() string {
		select {
		case l := <-lines:
			return l
		case <-time.After(5 * time.Second):
			t.Fatal("no line")
		}
		return ""
	}
	if l := next(); l != "2026-11-28T12:00:00Z before" {
		t.Errorf("first: %q", l)
	}
	appendRaw(t, e, "shop", "v1", "2026-11-28T12:00:01.000000000+00:00 stderr F the key is s3cr3t-value \x1b[2J")
	e.w.pumpLogs()
	if l := next(); l != "2026-11-28T12:00:01Z the key is *** " {
		t.Errorf("live: %q", l)
	}
	if err := e.w.RemoveVersion(ctx, "shop", "v1"); err != nil {
		t.Fatal(err)
	}
	select {
	case _, open := <-lines:
		if open {
			t.Error("a line after the removal")
		}
	case <-time.After(5 * time.Second):
		t.Error("the live log did not end with the version")
	}
}

// A reader that falls too far behind is let go instead of holding lines
// in memory.
func TestFollowLogSlowReader(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	_, ch, err := e.w.logEnd("shop", "v1", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for i := range followBuffer + 10 {
		lines = append(lines, fmt.Sprintf("2026-11-28T12:00:00.%09d+00:00 stdout F %d", i+1, i))
	}
	appendRaw(t, e, "shop", "v1", lines...)
	e.w.pumpLogs()
	n := 0
	for range ch {
		n++
	}
	if n != followBuffer {
		t.Errorf("got %d lines before being let go, want %d", n, followBuffer)
	}
}

func TestReadLogLinesLimits(t *testing.T) {
	long := strings.Repeat("a", 5*apps.MaxLogLine)
	in := "2026-11-28T12:00:00Z ok\n" +
		"not a line\n" +
		"2026-11-28T12:00:01Z " + long + "\n" +
		"2026-11-28T12:00:02Z esc \x1b[31mred\n" +
		"2026-11-28T12:00:03Z no line break at the end"
	var got []string
	err := apps.ReadLogLines(strings.NewReader(in), func(at, text string) error {
		got = append(got, at+" "+text)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[0] != "2026-11-28T12:00:00Z ok" || got[2] != "2026-11-28T12:00:02Z esc red" || got[3] != "2026-11-28T12:00:03Z no line break at the end" {
		t.Fatalf("got %q", got)
	}
	if len(got[1]) > apps.MaxLogLine+64 || !strings.HasSuffix(got[1], apps.LogLineCut) {
		t.Errorf("long line: %d bytes", len(got[1]))
	}
	stop := io.ErrUnexpectedEOF
	if err := apps.ReadLogLines(bufio.NewReader(strings.NewReader(in)), func(string, string) error { return stop }); err != stop {
		t.Errorf("the callback's error: %v", err)
	}
}

// A secret cut off at the end of a long line is not left visible in part,
// also when cleaning removed so much that the cut start is far inside the
// kept text (review M1).
func TestLogCutSecretBehindEscapes(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	sp := spec()
	secret := "SUPERSECRET-0123456789"
	sp.Secrets = map[string]string{"S": secret}
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", sp); err != nil {
		t.Fatal(err)
	}
	limit := apps.MaxLogLine + len(secret) // the raw limit of a line
	escapes := strings.Repeat("\x1b[0m", (limit-10)/4)
	text := escapes + strings.Repeat("x", limit-10-len(escapes)) + secret + strings.Repeat("y", 1000)
	appendRaw(t, e, "shop", "v1", "2026-11-28T12:00:00.000000000+00:00 stdout F "+text)
	e.w.pumpLogs()
	got := readLogText(t, e, "shop", "v1", apps.MaxLogTail)
	if strings.Contains(got, "SUPERSE") || strings.Contains(got, "SUPER") {
		t.Errorf("part of the secret is visible: %q", got[max(0, len(got)-60):])
	}
	if !strings.HasSuffix(strings.TrimSuffix(got, "\n"), apps.LogLineCut) {
		t.Errorf("the line is not marked as cut: %q", got[max(0, len(got)-60):])
	}
}

// The raw log an older service left under the kept log's name (output as
// printed, secrets included) is dropped, not shown (review L1).
func TestLogDropsOldRawLog(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	old := "2026-11-28T11:00:00.000000000+00:00 stdout P key s3cr3t-\n2026-11-28T11:00:00.100000000+00:00 stdout F value\n"
	os.WriteFile(e.w.keptLogPath("shop", "v1"), []byte(old), 0o600)
	os.WriteFile(e.w.keptLogPath("shop", "v1")+".1", []byte(old), 0o600)
	// As if the service had just started: no reading of the log yet.
	h := e.w.hub()
	h.mu.Lock()
	tl := h.tails[key{"shop", "v1"}]
	delete(h.tails, key{"shop", "v1"})
	h.mu.Unlock()
	if tl != nil {
		tl.close()
	}
	appendRaw(t, e, "shop", "v1", "2026-11-28T12:00:00.000000000+00:00 stdout F new")
	e.w.pumpLogs()
	if got := readLogText(t, e, "shop", "v1", 0); got != "2026-11-28T12:00:00Z new\n" {
		t.Errorf("log: %q", got)
	}
	if _, err := os.Stat(e.w.keptLogPath("shop", "v1") + ".1"); !os.IsNotExist(err) {
		t.Error("the old file is kept")
	}
}

// Lines of one write share their time: after a restart, the ones not kept
// yet are kept, the others not again (review L4).
func TestLogResumesWithinOneTime(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	const at = "2026-11-28T12:00:00.000000000+00:00 stdout F "
	appendRaw(t, e, "shop", "v1", at+"one", at+"two")
	e.w.pumpLogs()
	rt := e.rt
	e.close()

	e2 := start(t, work, rt)
	appendRaw(t, e2, "shop", "v1", at+"three", "2026-11-28T12:00:01.000000000+00:00 stdout F four", at+"late but kept")
	e2.w.pumpLogs()
	want := "2026-11-28T12:00:00Z one\n2026-11-28T12:00:00Z two\n2026-11-28T12:00:00Z three\n2026-11-28T12:00:01Z four\n2026-11-28T12:00:00Z late but kept\n"
	if got := readLogText(t, e2, "shop", "v1", 0); got != want {
		t.Errorf("log:\n%q\nwant\n%q", got, want)
	}
}

// Parts of a line on standard output and of one on standard error that
// come in turns stay apart (review nit).
func TestLogPartsPerStream(t *testing.T) {
	e := start(t, t.TempDir(), nil)
	if _, err := e.w.RunVersion(context.Background(), "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	appendRaw(t, e, "shop", "v1",
		"2026-11-28T12:00:00.000000000+00:00 stdout P out-",
		"2026-11-28T12:00:00.100000000+00:00 stderr P err-",
		"2026-11-28T12:00:00.200000000+00:00 stdout F line",
		"2026-11-28T12:00:00.300000000+00:00 stderr F line")
	e.w.pumpLogs()
	want := "2026-11-28T12:00:00Z out-line\n2026-11-28T12:00:00.1Z err-line\n"
	if got := readLogText(t, e, "shop", "v1", 0); got != want {
		t.Errorf("log:\n%q\nwant\n%q", got, want)
	}
}
