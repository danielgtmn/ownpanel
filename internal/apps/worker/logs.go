package worker

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// The logs of apps.
//
// The container runtime writes what a version prints into a small buffer,
// its raw log (<app>/logs/<version>.out, at most apps.RawLogBytes; the
// runtime starts a new file when it is full). The service reads every new
// line of it at once (pumpLogs), blanks out the version's secrets, removes
// what could do harm where it is shown (apps.CleanLogText), cuts long lines
// and appends it to the log it keeps (<version>.log). When that reaches half
// of the version's LogBytes, it becomes <version>.log.1 (an older one is
// dropped), so a version keeps at most LogBytes of output. Readers of the
// live log get every kept line as it is written.
//
// The raw log holds the output as the app printed it, secrets included, so
// it is kept small; it is the service's own (like the variables it keeps to
// start the app) and never leaves it.

// logPoll is how often the service looks for new output.
var logPoll = 250 * time.Millisecond

// Limits of reading the raw log: a line made of parts is kept up to
// MaxLogLine plus the longest secret (so a secret at the cut is still
// blanked out); one pass reads at most maxPumpBytes of one version.
const (
	maxPumpBytes = 4 << 20
	// followBuffer is how many lines a reader of the live log may lag
	// behind before it is let go (it then reads the log again).
	followBuffer = 1024
)

func (w *Worker) rawLogPath(app, ver string) string {
	return w.path(dirApps, app, "logs", ver+".out")
}

func (w *Worker) keptLogPath(app, ver string) string {
	return w.path(dirApps, app, "logs", ver+".log")
}

// logHub holds the state of reading every version's raw log.
type logHub struct {
	mu    sync.Mutex
	tails map[key]*logTail
}

// logTail is the reading of one version's raw log and the writing of its
// kept log.
type logTail struct {
	mu sync.Mutex
	// raw is the open raw log, ino its inode (the runtime replaces the
	// file when it is full), off how far it was read.
	raw *os.File
	ino uint64
	off int64
	// carry is a raw line not complete yet.
	carry []byte
	// parts are the lines printed in parts so far, one for standard output
	// and one for standard error (their parts may come in turns).
	parts [2]partLine
	// after, skip: raw lines before this time, and the first skip lines at
	// it (the runtime gives every line of one write the same time), were
	// kept before the service
	// restarted.
	after time.Time
	skip  int
	// kept is the kept log, open for appending; keptSize its size.
	kept     *os.File
	keptSize int64
	subs     map[chan string]struct{}
	closed   bool
}

// partLine is the text of a line printed in parts so far, at its time,
// cut whether some of it was left out.
type partLine struct {
	text []byte
	at   time.Time
	cut  bool
}

type logSource struct {
	k        key
	secrets  []string
	logBytes int64
}

func (w *Worker) hub() *logHub {
	w.logsOnce.Do(func() { w.logs = &logHub{tails: map[key]*logTail{}} })
	return w.logs
}

// logLoop takes over new output every logPoll until ctx ends.
func (w *Worker) logLoop(ctx context.Context) {
	tick := time.NewTicker(logPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			w.hub().closeAll()
			return
		case <-tick.C:
		}
		w.pumpLogs()
	}
}

// logSources lists the versions whose output is taken over, with their
// secrets and log limit.
func (w *Worker) logSources() []logSource {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]logSource, 0, len(w.versions))
	for k, v := range w.versions {
		if v.gone {
			continue
		}
		out = append(out, logSource{k: k, secrets: secretValues(v.spec), logBytes: v.spec.Limits.LogBytes})
	}
	return out
}

func secretValues(spec apps.Spec) []string {
	out := make([]string, 0, len(spec.Secrets))
	for _, s := range spec.Secrets {
		out = append(out, s)
	}
	return out
}

// pumpLogs takes over the new output of every version, and lets go of the
// logs of versions that are gone.
func (w *Worker) pumpLogs() {
	h := w.hub()
	srcs := w.logSources()
	known := map[key]bool{}
	for _, s := range srcs {
		known[s.k] = true
		w.pumpOne(s)
	}
	h.mu.Lock()
	var gone []*logTail
	for k, t := range h.tails {
		if !known[k] {
			gone = append(gone, t)
			delete(h.tails, k)
		}
	}
	h.mu.Unlock()
	for _, t := range gone {
		t.close()
	}
}

// tail returns the reading of a version's log, made when needed.
func (w *Worker) tail(k key) *logTail {
	h := w.hub()
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.tails[k]
	if t == nil {
		t = &logTail{subs: map[chan string]struct{}{}}
		dropForeignLog(w.keptLogPath(k.app, k.version))
		t.after, t.skip = lastKeptTime(w.keptLogPath(k.app, k.version))
		h.tails[k] = t
	}
	return t
}

// pumpOne takes over the new output of one version.
func (w *Worker) pumpOne(s logSource) {
	t := w.tail(s.k)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	path := w.rawLogPath(s.k.app, s.k.version)
	st, err := os.Stat(path)
	if err != nil {
		return // not started yet, or its folder is being removed
	}
	ino := inode(st)
	if t.raw != nil && ino != t.ino {
		// The runtime started a new file: the rest of the old one first.
		w.readRaw(t, s, -1)
		t.raw.Close()
		t.raw = nil
	}
	if t.raw == nil {
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return
		}
		fst, err := f.Stat()
		if err != nil {
			f.Close()
			return
		}
		t.raw, t.ino, t.off, t.carry = f, inode(fst), 0, nil
	} else if st.Size() < t.off {
		// Emptied in place: read it from the start.
		t.off, t.carry = 0, nil
	}
	w.readRaw(t, s, st.Size())
}

func inode(st os.FileInfo) uint64 {
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return uint64(sys.Ino)
	}
	return 0
}

// readRaw reads the raw log from t.off up to size (-1: to its end, at most
// maxPumpBytes) and keeps every complete line.
func (w *Worker) readRaw(t *logTail, s logSource, size int64) {
	n := int64(maxPumpBytes)
	if size >= 0 {
		n = min(n, size-t.off)
	}
	if n <= 0 {
		return
	}
	buf := make([]byte, n)
	got, err := t.raw.ReadAt(buf, t.off)
	if got <= 0 {
		if err != nil && !errors.Is(err, io.EOF) {
			w.log.Warn("reading the output of an app", "app", s.k.app, "version", s.k.version, "err", err)
		}
		return
	}
	t.off += int64(got)
	data := append(t.carry, buf[:got]...)
	t.carry = nil
	var lines []string
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			// A line not written completely yet. A runtime writes lines of
			// a few kilobytes at most; anything longer is not its format.
			if len(data) <= 64<<10 {
				t.carry = append([]byte(nil), data...)
			}
			break
		}
		if line, ok := t.record(data[:i], s.secrets); ok {
			lines = append(lines, line)
		}
		data = data[i+1:]
	}
	if len(lines) > 0 {
		w.keep(t, s, lines)
	}
}

// record takes one line of the raw log ("<time> stdout|stderr F|P <text>",
// the k8s-file format) and returns the kept line once a line is complete.
func (t *logTail) record(raw []byte, secrets []string) (string, bool) {
	f := bytes.SplitN(raw, []byte{' '}, 4)
	if len(f) < 3 || (string(f[1]) != "stdout" && string(f[1]) != "stderr") || (string(f[2]) != "F" && string(f[2]) != "P") {
		return "", false // not of the format
	}
	at, err := time.Parse(time.RFC3339Nano, string(f[0]))
	if err != nil {
		return "", false
	}
	var text []byte
	if len(f) == 4 {
		text = f[3]
	}
	p := &t.parts[0]
	if string(f[1]) == "stderr" {
		p = &t.parts[1]
	}
	if len(p.text) == 0 && !p.cut {
		p.at = at
	}
	// Enough to blank out a secret that starts before MaxLogLine.
	most := apps.MaxLogLine + longest(secrets)
	if room := most - len(p.text); room < len(text) {
		text = text[:max(room, 0)]
		p.cut = true
	}
	p.text = append(p.text, text...)
	if string(f[2]) == "P" {
		return "", false
	}
	at, part, cut := p.at, string(p.text), p.cut
	p.text, p.cut = p.text[:0], false
	if !t.after.IsZero() {
		// Kept before the service restarted?
		switch {
		case at.Before(t.after):
			return "", false
		case at.Equal(t.after) && t.skip > 0:
			t.skip--
			return "", false
		case at.After(t.after):
			t.after, t.skip = time.Time{}, 0
		}
	}
	return at.UTC().Format(time.RFC3339Nano) + " " + cleanLine(part, secrets, cut), true
}

// cleanLine blanks out the secrets of a line of output, cleans it and cuts
// it. The secrets are blanked out before and after cleaning: an escape
// sequence inside a secret's value must not keep it visible. cut says that
// the end of the line was left out: a secret that started shortly before
// that point is there only in part and matches nowhere, so the last
// longest(secrets)-1 bytes of the cleaned text are dropped (a secret's
// visible start is never longer, cleaning only removes bytes).
func cleanLine(text string, secrets []string, cut bool) string {
	text = apps.MaskSecrets(text, secrets)
	text = apps.CleanLogText(text)
	text = apps.MaskSecrets(text, secrets)
	if !cut {
		return apps.CutLogText(text)
	}
	if n := longest(secrets) - 1; n > 0 {
		end := max(len(text)-n, 0)
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
		text = text[:end]
	}
	return apps.MarkCut(text)
}

func longest(ss []string) int {
	n := 0
	for _, s := range ss {
		n = max(n, len(s))
	}
	return n
}

// keep appends lines to the kept log, starts a new file when the limit's
// half is reached, and hands the lines to the readers of the live log.
func (w *Worker) keep(t *logTail, s logSource, lines []string) {
	half := max(s.logBytes/2, 32<<10)
	path := w.keptLogPath(s.k.app, s.k.version)
	for _, line := range lines {
		data := line + "\n"
		if t.kept == nil {
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
			if err != nil {
				w.log.Warn("keeping the output of an app", "app", s.k.app, "version", s.k.version, "err", err)
				return
			}
			st, _ := f.Stat()
			t.kept = f
			if st != nil {
				t.keptSize = st.Size()
			}
		}
		if t.keptSize > 0 && t.keptSize+int64(len(data)) > half {
			t.kept.Close()
			t.kept = nil
			if err := os.Rename(path, path+".1"); err != nil {
				w.log.Warn("starting a new log of an app", "app", s.k.app, "version", s.k.version, "err", err)
			}
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
			if err != nil {
				w.log.Warn("keeping the output of an app", "app", s.k.app, "version", s.k.version, "err", err)
				return
			}
			t.kept, t.keptSize = f, 0
		}
		n, err := t.kept.WriteString(data)
		t.keptSize += int64(n)
		if err != nil {
			// The app's disk space is full: the line is lost, the live log
			// still gets it.
			w.log.Warn("keeping the output of an app", "app", s.k.app, "version", s.k.version, "err", err)
		}
		for ch := range t.subs {
			select {
			case ch <- line:
			default:
				// Too far behind: let it go; it reads the log again.
				delete(t.subs, ch)
				close(ch)
			}
		}
	}
}

func (t *logTail) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	if t.raw != nil {
		t.raw.Close()
		t.raw = nil
	}
	if t.kept != nil {
		t.kept.Close()
		t.kept = nil
	}
	for ch := range t.subs {
		close(ch)
	}
	t.subs = nil
}

func (h *logHub) closeAll() {
	h.mu.Lock()
	tails := h.tails
	h.tails = map[key]*logTail{}
	h.mu.Unlock()
	for _, t := range tails {
		t.close()
	}
}

// removeLogs closes the reading of a version's log and removes its files.
func (w *Worker) removeLogs(app, ver string) {
	h := w.hub()
	h.mu.Lock()
	t := h.tails[key{app, ver}]
	delete(h.tails, key{app, ver})
	h.mu.Unlock()
	if t != nil {
		t.close()
	}
	for _, p := range []string{w.rawLogPath(app, ver), w.keptLogPath(app, ver), w.keptLogPath(app, ver) + ".1"} {
		os.Remove(p)
	}
}

// dropForeignLog removes a kept log (and its older file) that does not
// start with a line of the kept format: the raw log of a version run
// before the service kept logs itself, which holds the output as printed.
func dropForeignLog(path string) {
	for _, p := range []string{path, path + ".1"} {
		f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			continue
		}
		buf := make([]byte, 128)
		n, _ := io.ReadFull(f, buf)
		f.Close()
		first, _, _ := bytes.Cut(buf[:n], []byte{'\n'})
		if n == 0 {
			continue
		}
		if _, _, ok := apps.SplitLogLine(string(first)); !ok {
			os.Remove(p)
		}
	}
}

// lastKeptTime is the time of the last line of a kept log and how many
// lines at its end have that time, or zero.
func lastKeptTime(path string) (time.Time, int) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, 0
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return time.Time{}, 0
	}
	n := min(st.Size(), 256<<10)
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, st.Size()-n); err != nil && !errors.Is(err, io.EOF) {
		return time.Time{}, 0
	}
	lines := strings.Split(strings.TrimRight(string(buf), "\n"), "\n")
	if n < st.Size() && len(lines) > 0 {
		lines = lines[1:] // read from the middle of it
	}
	var last time.Time
	count := 0
	for i := len(lines) - 1; i >= 0; i-- {
		at, _, ok := apps.SplitLogLine(lines[i])
		if !ok {
			break
		}
		t, err := time.Parse(time.RFC3339Nano, at)
		if err != nil || (count > 0 && !t.Equal(last)) {
			break
		}
		last = t
		count++
	}
	return last, count
}

// readKept returns the last n bytes of a version's kept log, from a whole
// line on; secrets is blanked out once more (the secrets may have changed
// since a line was kept).
func (w *Worker) readKept(app, ver string, n int, secrets []string) (string, error) {
	path := w.keptLogPath(app, ver)
	var parts []string
	left := int64(n)
	for _, p := range []string{path, path + ".1"} {
		if left <= 0 {
			break
		}
		data, cut, err := readEnd(p, left)
		if err != nil {
			return "", err
		}
		if cut {
			if i := bytes.IndexByte(data, '\n'); i >= 0 {
				data = data[i+1:]
			} else {
				data = nil
			}
		}
		parts = append([]string{string(data)}, parts...)
		left -= int64(len(data))
		if cut {
			break
		}
	}
	text := strings.Join(parts, "")
	if len(secrets) > 0 {
		text = apps.MaskSecrets(text, secrets)
	}
	return text, nil
}

// readEnd reads at most n bytes of the end of a file; cut tells whether
// there was more.
func readEnd(path string, n int64) ([]byte, bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	size := st.Size()
	start := max(size-n, 0)
	buf := make([]byte, size-start)
	if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	return buf, start > 0, nil
}

// Log writes the last n bytes of a version's log to out (lines of "<time>
// <text>", see apps.MaxLogLine), with the values of its secrets blanked
// out.
func (w *Worker) Log(app, ver string, n int, out io.Writer) error {
	text, _, err := w.logEnd(app, ver, n, false)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, text)
	return err
}

// logEnd takes over the version's newest output, then returns the end of
// its log and, with follow, a channel of the lines kept from then on.
func (w *Worker) logEnd(app, ver string, n int, follow bool) (string, chan string, error) {
	if err := checkNames(app, ver); err != nil {
		return "", nil, err
	}
	if n <= 0 {
		n = apps.DefaultLogTail
	}
	n = min(n, apps.MaxLogTail)
	w.mu.Lock()
	v, err := w.getLocked(app, ver)
	var src logSource
	if err == nil {
		src = logSource{k: key{app, ver}, secrets: secretValues(v.spec), logBytes: v.spec.Limits.LogBytes}
	}
	w.mu.Unlock()
	if err != nil {
		return "", nil, err
	}
	w.pumpOne(src)
	t := w.tail(src.k)
	t.mu.Lock()
	defer t.mu.Unlock()
	text, err := w.readKept(app, ver, n, src.secrets)
	if err != nil || !follow {
		return text, nil, err
	}
	if t.closed {
		return "", nil, errorf(statusNotFound, "there is no version %s of the app %s", ver, app)
	}
	ch := make(chan string, followBuffer)
	t.subs[ch] = struct{}{}
	return text, ch, nil
}

// unfollow stops handing lines to ch.
func (w *Worker) unfollow(app, ver string, ch chan string) {
	h := w.hub()
	h.mu.Lock()
	t := h.tails[key{app, ver}]
	h.mu.Unlock()
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.subs[ch]; ok {
		delete(t.subs, ch)
		close(ch)
	}
}

// logRoutes adds the endpoints of the logs to the service's socket.
func (w *Worker) logRoutes(mux *http.ServeMux) {
	one := apps.PathApps + "/{app}/{version}"
	mux.HandleFunc("GET "+one+"/log", func(rw http.ResponseWriter, r *http.Request) {
		n, ok := logBytesParam(rw, r)
		if !ok {
			return
		}
		text, _, err := w.logEnd(r.PathValue("app"), r.PathValue("version"), n, false)
		if err != nil {
			writeError(rw, err)
			return
		}
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.WriteString(rw, text)
	})
	mux.HandleFunc("GET "+one+apps.PathFollowLog, func(rw http.ResponseWriter, r *http.Request) {
		n, ok := logBytesParam(rw, r)
		if !ok {
			return
		}
		app, ver := r.PathValue("app"), r.PathValue("version")
		text, ch, err := w.logEnd(app, ver, n, true)
		if err != nil {
			writeError(rw, err)
			return
		}
		defer w.unfollow(app, ver, ch)
		rc := http.NewResponseController(rw)
		_ = rc.SetWriteDeadline(time.Time{})
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		bw := bufio.NewWriter(rw)
		if _, err := bw.WriteString(text); err != nil {
			return
		}
		for {
			if bw.Flush() != nil || rc.Flush() != nil {
				return
			}
			var line string
			var open bool
			select {
			case <-r.Context().Done():
				return
			case line, open = <-ch:
			}
			if !open {
				return
			}
			bw.WriteString(line + "\n")
			// Whatever else is there already goes out together.
			for more := true; more; {
				select {
				case l, open := <-ch:
					if !open {
						bw.Flush()
						return
					}
					bw.WriteString(l + "\n")
				default:
					more = false
				}
			}
		}
	})
}

func logBytesParam(rw http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("bytes")
	if v == "" {
		return 0, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		writeError(rw, errorf(statusBadRequest, "bytes must be a number"))
		return 0, false
	}
	return n, true
}
