package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
)

// The root side of scheduled backups (#162), run by ownpanel-backup.service:
// by its timer every few minutes, and by its path unit when the panel asks
// for a backup now.
//
//	ownpaneld backup-worker -data /var/lib/ownpanel -dir /var/lib/ownpanel-backup-worker
//
// The panel (user ownpanel) only leaves files in <dir>/requests
// (root:ownpanel 1770, see internal/backup/worker): the sealed job and
// request.json. The worker
//
//  1. takes request.json away from the panel (renames it into its own
//     state directory, then checks it: a small regular file of the panel's
//     user, exactly {"id","target"}; anything else is refused);
//  2. reads the job as the panel's user (a child, like the parts of a
//     backup) and opens it with secret.key, read the same way; the job is
//     decoded into fixed structures and every value checked before use;
//  3. backs up each target that was asked for or whose scheduled time has
//     come, then removes old backups by its retention rule, exactly like
//     backup-target run and prune: the parts are read by children running
//     as their owners, and only a child running as ownpanel-backup talks to
//     the target;
//  4. reports the run under way and the last results in status.json, which
//     the panel reads.
//
// Its own state (when each target was last due, the last results) is in
// <dir>/state, root only.

const (
	backupWorkerCommand    = "backup-worker"
	defaultBackupWorkerDir = "/var/lib/ownpanel-backup-worker"
)

func runBackupWorker(args []string) error {
	fl := flag.NewFlagSet(backupWorkerCommand, flag.ExitOnError)
	dataDir := fl.String("data", "/var/lib/ownpanel", "data directory of the daemon")
	dir := fl.String("dir", defaultBackupWorkerDir, "the worker's directory: requests (shared with the panel) and state (its own)")
	mailData := fl.String("mail-data", "/var/lib/ownpanel-mail", "data directory of the mail service (skipped if it does not exist)")
	caddyStorage := fl.String("caddy-storage", defaultCaddyStorage, "Caddy's certificate storage; if it does not exist, caddy in the data directory")
	defCache := ""
	if os.Geteuid() == 0 {
		defCache = defaultBackupCache
	}
	cacheDir := fl.String("cache", defCache, "local cache that saves reading unchanged files again (\"\": none)")
	fl.Parse(args)
	if fl.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fl.Arg(0))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	w := &backupWorker{
		dataDir: *dataDir, requests: filepath.Join(*dir, "requests"), state: filepath.Join(*dir, "state"),
		cacheDir: *cacheDir, now: time.Now, runChild: runTargetChildProgress,
		parts: func(ctx context.Context, sel partSelection) ([]sourcePart, error) {
			return backupParts(ctx, *dataDir, *mailData, *caddyStorage, sel)
		},
	}
	if err := w.check(*dir); err != nil {
		return err
	}
	return w.run(ctx)
}

type backupWorker struct {
	dataDir, requests, state, cacheDir string
	// panelUID and panelGID are the owner of the data directory: the
	// panel's user, the only one whose files in requests count.
	panelUID, panelGID uint32
	now                func() time.Time
	// runChild runs the child that talks to the target; its progress
	// lines go to the function given (which may be nil).
	runChild func(context.Context, targetRequest, []sourcePart, func([]byte)) (targetResponse, error)
	parts    func(context.Context, partSelection) ([]sourcePart, error)
	// progressEvery is how often at most a progress goes into
	// status.json (statusProgressEvery; shorter in tests).
	progressEvery time.Duration
}

// statusProgressEvery is how often at most the worker writes the progress
// of a run into status.json.
const statusProgressEvery = 2 * time.Second

// workerState is the worker's own record (state/state.json, root only).
type workerState struct {
	// Seen is when each target was last looked at for its schedule: a
	// scheduled time after it is due.
	Seen map[string]time.Time `json:"seen"`
	Runs []worker.Result      `json:"runs"`
}

func ownerOf(fi fs.FileInfo) (uid, gid uint32, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return st.Uid, st.Gid, true
}

// check makes sure the directories are what install.sh made: as root, dir
// and requests belong to root and are no links (so nothing the panel does
// can redirect what root writes), and finds the panel's user.
func (w *backupWorker) check(dir string) error {
	fi, err := os.Lstat(w.dataDir)
	if err != nil {
		return fmt.Errorf("data directory: %w", err)
	}
	uid, gid, ok := ownerOf(fi)
	if !ok || !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", w.dataDir)
	}
	w.panelUID, w.panelGID = uid, gid
	root := os.Geteuid() == 0
	if root && (uid == 0 || gid == 0) {
		return fmt.Errorf("%s belongs to root (user or group); the panel runs as its own user and group", w.dataDir)
	}
	for _, d := range []string{dir, w.requests} {
		fi, err := os.Lstat(d)
		if err != nil {
			return fmt.Errorf("%s is missing; run update.sh (or install.sh) to set up scheduled backups: %w", d, err)
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s is not a directory", d)
		}
		if u, _, _ := ownerOf(fi); root && u != 0 {
			return fmt.Errorf("%s must belong to root", d)
		}
	}
	if err := os.Mkdir(w.state, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	fi, err = os.Lstat(w.state)
	if err != nil || !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", w.state)
	}
	if u, _, _ := ownerOf(fi); u != uint32(os.Geteuid()) {
		return fmt.Errorf("%s must belong to the user running the worker", w.state)
	}
	return nil
}

type workItem struct {
	t       worker.JobTarget
	id      string
	trigger string
}

func (w *backupWorker) run(ctx context.Context) error {
	lock, err := os.OpenFile(filepath.Join(w.state, "lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		slog.Info("another backup worker runs; nothing to do")
		return nil
	}
	st := w.loadState()

	reqID, reqTarget, asked := w.takeRequest()
	job, jobErr := w.readJob(ctx)
	now := w.now()
	var todo []workItem
	if jobErr != nil {
		slog.Error("could not read the backup job", "err", jobErr)
		if asked {
			w.addResult(&st, worker.Result{ID: reqID, Target: reqTarget, Trigger: worker.TriggerManual, Status: worker.Failed,
				StartedAt: now, FinishedAt: now, Code: worker.CodeJobUnreadable,
				Error: truncate("the backup settings could not be read: "+clean(jobErr.Error()), worker.MaxErrorLen)})
		}
		w.saveState(st)
		w.writeStatus(st, nil)
		return jobErr
	}
	if asked {
		if t, ok := job.Find(reqTarget); ok {
			todo = append(todo, workItem{t: t, id: reqID, trigger: worker.TriggerManual})
		} else {
			w.addResult(&st, worker.Result{ID: reqID, Target: reqTarget, Trigger: worker.TriggerManual, Status: worker.Failed,
				StartedAt: now, FinishedAt: now, Code: worker.CodeTargetRemoved, Error: "the target was removed before the backup started"})
		}
	}
	seen := map[string]time.Time{}
	for _, t := range job.Targets {
		last, known := st.Seen[t.ID]
		seen[t.ID] = now
		if !known {
			// A new target waits for its first scheduled time.
			continue
		}
		slot := worker.LastSlot(t.Times, now)
		if slot.IsZero() || !slot.After(last) {
			continue
		}
		if asked && t.ID == reqTarget {
			continue
		}
		todo = append(todo, workItem{t: t, id: worker.NewRunID(), trigger: worker.TriggerSchedule})
	}
	st.Seen = seen
	// Saved before the work, so a crash does not run the same slot again.
	w.saveState(st)
	w.writeStatus(st, nil)

	for _, it := range todo {
		if ctx.Err() != nil {
			break
		}
		res := w.backUp(ctx, job, it, &st)
		w.addResult(&st, res)
		w.saveState(st)
		w.writeStatus(st, nil)
		slog.Info("backup finished", "target", it.t.ID, "trigger", it.trigger, "status", res.Status, "code", res.Code, "err", res.Error, "skipped", res.Skipped)
	}
	return nil
}

// backUp runs one backup and the clean-up after it.
func (w *backupWorker) backUp(ctx context.Context, job worker.Job, it workItem, st *workerState) worker.Result {
	key := job.Key
	res := worker.Result{ID: it.id, Target: it.t.ID, Trigger: it.trigger, StartedAt: w.now().UTC()}
	running := &worker.Running{ID: it.id, Target: it.t.ID, Trigger: it.trigger, StartedAt: res.StartedAt}
	w.writeStatus(*st, running)
	// Errors are scrubbed of the target's secrets and the recovery key
	// before they are logged or reported: a library may quote them.
	scrub := func(text string) string { return worker.Scrub(text, it.t.Target, key) }
	fail := func(err error) worker.Result {
		res.Status, res.FinishedAt = worker.Failed, w.now().UTC()
		res.Error, res.Code = scrub(err.Error()), worker.CodeOf(err)
		if ctx.Err() != nil {
			res.Error, res.Code = "stopped before it was done (the service was stopped or ran out of time)", worker.CodeStopped
		}
		return res
	}
	sel := partSelection{parts: it.t.Parts, excludeSites: job.ExcludeSites, excludeMailboxes: job.ExcludeMailboxes}
	parts, err := w.parts(ctx, sel)
	if err != nil {
		// Reading this server's data is never the target's fault, even
		// when the error looks like one (a permission denied, a full disk).
		res := fail(err)
		if res.Code != worker.CodeStopped {
			res.Code = worker.CodeReadData
		}
		return res
	}
	req := targetRequest{Op: "run", Target: it.t.Target, Key: key, CacheDir: w.cacheDir, Progress: true}
	names := make([]string, 0, len(parts))
	for _, p := range parts {
		req.Parts = append(req.Parts, partSpec{Name: p.name, File: p.file})
		names = append(names, p.name)
	}
	pt := &progressTracker{names: names, now: w.now, every: w.progressEvery, write: func(p worker.Progress) {
		r := *running
		r.Progress = &p
		w.writeStatus(*st, &r)
	}}
	if pt.every == 0 {
		pt.every = statusProgressEvery
	}
	resp, err := w.runChild(ctx, req, parts, pt.line)
	if err != nil {
		return fail(err)
	}
	if resp.Backup == nil {
		return fail(errors.New("no result from the backup"))
	}
	s := resp.Backup
	res.Status = worker.Succeeded
	res.SnapshotID = truncate(clean(s.SnapshotID), 200)
	res.Files, res.Bytes, res.NewBytes, res.Uploaded = s.Files, s.Bytes, s.NewBytes, s.Uploaded
	res.Skipped, res.SkippedFirst = s.Skipped, worker.SkippedOf(s.SkippedFirst)
	res.Parts = partResults(s.Parts, names)
	res.ExcludedSites, res.ExcludedMailboxes = sel.excludedSites(), sel.excludedMailboxes()
	if resp.TargetID != it.t.RepositoryID {
		// Not this target's backups: its retention rule is not applied
		// to them, and the run counts as failed, so the admins hear of it.
		res.Status = worker.Failed
		res.Error = "the target holds other backups than when it was set up (were its settings changed?)"
		res.Code = worker.CodeOtherBackups
		res.FinishedAt = w.now().UTC()
		return res
	}

	presp, err := w.runChild(ctx, targetRequest{Op: "prune", Target: it.t.Target, Key: key, Policy: it.t.Retention.Policy()}, nil, nil)
	switch {
	case err != nil:
		res.Error = scrub("the backup worked, but removing old backups failed: " + err.Error())
		res.Code, res.Cause = worker.CodePruneFailed, worker.CodeOf(err)
	case presp.Prune != nil:
		res.Pruned = len(presp.Prune.Removed)
	}
	res.FinishedAt = w.now().UTC()
	return res
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func (w *backupWorker) addResult(st *workerState, r worker.Result) {
	st.Runs = append(st.Runs, r)
	if len(st.Runs) > worker.KeepResults {
		st.Runs = st.Runs[len(st.Runs)-worker.KeepResults:]
	}
}

// takeRequest moves request.json out of the panel's reach and checks it.
// The move comes first, so the panel cannot swap the file after the check.
func (w *backupWorker) takeRequest() (id, target string, ok bool) {
	src := filepath.Join(w.requests, worker.RequestFile)
	if _, err := os.Lstat(src); err != nil {
		return "", "", false
	}
	dst := filepath.Join(w.state, "request."+worker.NewRunID())
	if err := os.Rename(src, dst); err != nil {
		slog.Error("could not take the backup request", "err", err)
		return "", "", false
	}
	// RemoveAll does not follow links, also inside a folder put there in
	// place of the request.
	defer func() {
		if err := os.RemoveAll(dst); err != nil {
			slog.Error("could not remove a backup request that was taken", "path", dst, "err", err)
		}
	}()
	fi, err := os.Lstat(dst)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > worker.MaxRequestSize {
		slog.Warn("refused a backup request that is not valid")
		return "", "", false
	}
	if uid, _, _ := ownerOf(fi); os.Geteuid() == 0 && uid != w.panelUID {
		slog.Warn("refused a backup request that the panel did not write")
		return "", "", false
	}
	f, err := os.OpenFile(dst, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", "", false
	}
	defer f.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(&limitReader{f: f, n: worker.MaxRequestSize + 1}); err != nil {
		return "", "", false
	}
	id, target, err = worker.ParseRequest(buf.Bytes())
	if err != nil {
		// The content is never logged: it may be anything.
		slog.Warn("refused a backup request that is not valid")
		return "", "", false
	}
	return id, target, true
}

type limitReader struct {
	f interface{ Read([]byte) (int, error) }
	n int64
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, errors.New("too large")
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.f.Read(p)
	l.n -= int64(n)
	return n, err
}

// readJob reads the sealed job as the panel's user and opens it with the
// panel's secret.key. No job means nothing is set up.
func (w *backupWorker) readJob(ctx context.Context) (worker.Job, error) {
	path := filepath.Join(w.requests, worker.JobFile)
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return worker.Job{Version: worker.JobVersion}, nil
	}
	if err != nil {
		return worker.Job{}, err
	}
	root := os.Geteuid() == 0
	if err := checkJobFile(fi, root, w.panelUID); err != nil {
		return worker.Job{}, err
	}
	var buf bytes.Buffer
	out := &limitWriter{w: &buf, n: worker.MaxJobSize}
	if root {
		// Read by a child running as the panel's user, whoever owns the
		// file by now: root never opens a file in the panel's directory.
		run, err := asUser(ctx, w.panelUID, w.panelGID, "reading the backup job as the panel's user", backupReadCommand, "-path", path)
		if err == nil {
			err = run(out)
		}
		if err != nil {
			return worker.Job{}, fmt.Errorf("read the backup job: %w", err)
		}
	} else if err := readPath(out, path, "", nil); err != nil {
		return worker.Job{}, fmt.Errorf("read the backup job: %w", err)
	}
	box, err := panelBox(ctx, w.dataDir)
	if err != nil {
		return worker.Job{}, err
	}
	return worker.OpenJob(box, buf.Bytes())
}

// checkJobFile refuses a job that is not a regular file of a sane size
// and, as root, one the panel's user does not own (root's own included).
func checkJobFile(fi fs.FileInfo, root bool, panelUID uint32) error {
	if !fi.Mode().IsRegular() || fi.Size() > worker.MaxJobSize {
		return errors.New("the backup job is not a regular file of a sane size")
	}
	if !root {
		return nil
	}
	uid, _, ok := ownerOf(fi)
	switch {
	case !ok:
		return errors.New("the owner of the backup job is unknown")
	case uid == 0:
		return errors.New("the backup job belongs to root, not to the panel's user; refused")
	case uid != panelUID:
		return errors.New("the backup job does not belong to the panel's user")
	}
	return nil
}

func (w *backupWorker) statePath() string { return filepath.Join(w.state, "state.json") }

func (w *backupWorker) loadState() workerState {
	st := workerState{Seen: map[string]time.Time{}}
	data, err := os.ReadFile(w.statePath())
	if err != nil {
		return st
	}
	if json.Unmarshal(data, &st) != nil {
		slog.Warn("the backup worker's state is damaged; starting afresh")
		return workerState{Seen: map[string]time.Time{}}
	}
	if st.Seen == nil {
		st.Seen = map[string]time.Time{}
	}
	return st
}

func (w *backupWorker) saveState(st workerState) {
	data, err := json.Marshal(st)
	if err == nil {
		err = writeReplace(w.state, "state.json", data, 0o600, -1)
	}
	if err != nil {
		slog.Error("could not save the backup worker's state", "err", err)
	}
}

// writeStatus reports to the panel: status.json, readable by its group.
func (w *backupWorker) writeStatus(st workerState, running *worker.Running) {
	data, err := json.Marshal(worker.Status{Running: running, Runs: st.Runs})
	if err == nil {
		gid := -1
		if os.Geteuid() == 0 {
			gid = int(w.panelGID)
		}
		err = writeReplace(w.requests, worker.StatusFile, data, 0o640, gid)
	}
	if err != nil {
		slog.Error("could not write the backup status", "err", err)
	}
}

// writeReplace writes dir/name through a new temporary file (created
// exclusively under a random name) and a rename, which replaces whatever
// is at name without following it. In the panel's directory the sticky bit
// keeps the panel from touching root's temporary file.
func writeReplace(dir, name string, data []byte, mode os.FileMode, gid int) error {
	f, err := os.CreateTemp(dir, "."+name+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if gid >= 0 {
		if err := f.Chown(0, gid); err != nil {
			f.Close()
			return err
		}
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, name))
}

// progressTracker turns the progress lines of the child into the progress
// in status.json. The lines come from the child that talks to the network,
// so each is decoded strictly and checked: the part must be one that was
// sent, the counts may not be negative. Lines that are not are ignored.
type progressTracker struct {
	names []string // the parts sent to the child, in order
	now   func() time.Time
	every time.Duration
	write func(worker.Progress)

	mu   sync.Mutex
	last time.Time
}

// maxProgressCount bounds the counts of a progress line (8 EiB would do,
// but nothing real comes near this).
const maxProgressCount = 1 << 60

func (t *progressTracker) line(b []byte) {
	var p runProgress
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || dec.More() {
		return
	}
	i := slices.Index(t.names, p.Part)
	if i < 0 {
		return
	}
	for _, n := range []int64{p.Files, p.Bytes, p.NewBytes, p.Uploaded} {
		if n < 0 || n > maxProgressCount {
			return
		}
	}
	part := worker.PartOf(p.Part)
	done := []string{}
	for _, n := range t.names[:i] {
		if d := worker.PartOf(n); d != part && !slices.Contains(done, d) {
			done = append(done, d)
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if !t.last.IsZero() && now.Sub(t.last) < t.every {
		return
	}
	t.last = now
	t.write(worker.Progress{Part: part, Done: done, Files: p.Files, Bytes: p.Bytes, NewBytes: p.NewBytes,
		Uploaded: p.Uploaded, UpdatedAt: now.UTC()})
}

// partResults sums the sizes of the parts of a snapshot by the parts
// people choose, with the data of apps and the databases apart
// (worker.ResultParts), in their order. The sizes come from the child: if any
// names a part that was not sent or has a negative size, none are kept.
func partResults(list []backuprepo.PartSummary, sent []string) []worker.PartResult {
	sums := map[string]*worker.PartResult{}
	for i, p := range list {
		if !slices.Contains(sent, p.Name) || slices.ContainsFunc(list[:i], func(q backuprepo.PartSummary) bool { return q.Name == p.Name }) ||
			p.Files < 0 || p.Bytes < 0 || p.NewBytes < 0 || p.Files > maxProgressCount || p.Bytes > maxProgressCount || p.NewBytes > maxProgressCount {
			return nil
		}
		name := worker.ResultPartOf(p.Name)
		r := sums[name]
		if r == nil {
			r = &worker.PartResult{Name: name}
			sums[name] = r
		}
		r.Files += p.Files
		r.Bytes += p.Bytes
		r.NewBytes += p.NewBytes
	}
	var out []worker.PartResult
	for _, name := range worker.ResultParts {
		if r := sums[name]; r != nil {
			out = append(out, *r)
		}
	}
	return out
}
