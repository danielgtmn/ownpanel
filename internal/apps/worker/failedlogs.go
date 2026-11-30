package worker

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The log of a failed version.
//
// A version that could not be made live is let go (Forget) and its log
// goes with it, so why it failed would be lost. When a version is let go
// while it is not up (not running healthy), the end of its log is kept in
// the state area as <app>_<version>.log: one per app (the newest replaces
// it), at most maxFailedLogBytes each and maxFailedLogs together, so the
// state area's small quota is never at risk. The log route of the version
// returns it until it is replaced, the version runs again or is removed
// for good (Remove, its release is gone).

const (
	maxFailedLogBytes = 64 << 10
	maxFailedLogs     = 32
)

func (w *Worker) failedLogDir() string { return w.path(dirState, "failed-logs") }

func (w *Worker) failedLogPath(app, ver string) string {
	return filepath.Join(w.failedLogDir(), app+"_"+ver+".log")
}

// keepFailedLog keeps the end of the log of a version that is being let go
// after it failed; s names it with its secrets and log limit.
func (w *Worker) keepFailedLog(s logSource) {
	// What it printed last may not have been taken over yet.
	h := w.hub()
	h.mu.Lock()
	if t := h.tails[s.k]; t != nil && t.closed {
		delete(h.tails, s.k)
	}
	h.mu.Unlock()
	w.pumpOne(s)
	n := maxFailedLogBytes
	if s.logBytes > 0 {
		n = int(min(s.logBytes, int64(n)))
	}
	text, err := w.readKept(s.k.app, s.k.version, n, s.secrets)
	if err != nil || strings.TrimSpace(text) == "" {
		return
	}
	dir := w.failedLogDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.log.Warn("keeping the log of a failed version", "app", s.k.app, "version", s.k.version, "err", err)
		return
	}
	// One per app, and the oldest go first when there are too many.
	type kept struct {
		name string
		at   time.Time
	}
	var others []kept
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), s.k.app+"_") || strings.HasSuffix(e.Name(), ".tmp") {
			os.Remove(filepath.Join(dir, e.Name()))
			continue
		}
		if info, err := e.Info(); err == nil {
			others = append(others, kept{e.Name(), info.ModTime()})
		}
	}
	if len(others) >= maxFailedLogs {
		slices.SortFunc(others, func(a, b kept) int { return a.at.Compare(b.at) })
		for _, o := range others[:len(others)-maxFailedLogs+1] {
			os.Remove(filepath.Join(dir, o.name))
		}
	}
	path := w.failedLogPath(s.k.app, s.k.version)
	if err := os.WriteFile(path+".tmp", []byte(text), 0o600); err == nil {
		err = os.Rename(path+".tmp", path)
	}
	if err != nil {
		os.Remove(path + ".tmp")
		w.log.Warn("keeping the log of a failed version", "app", s.k.app, "version", s.k.version, "err", err)
	}
}

// dropFailedLog forgets the kept log of a failed version.
func (w *Worker) dropFailedLog(app, ver string) {
	os.Remove(w.failedLogPath(app, ver))
}

// readFailedLog returns the last n bytes (from a whole line on) of the kept
// log of a failed version, and whether there is one.
func (w *Worker) readFailedLog(app, ver string, n int) (string, bool) {
	data, cut, err := readEnd(w.failedLogPath(app, ver), int64(n))
	if err != nil || data == nil {
		return "", false
	}
	if cut {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		} else {
			data = nil
		}
	}
	return string(data), true
}
