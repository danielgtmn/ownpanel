package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/danielgtmn/panzerschrank"

	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/panel"
)

type workerEnv struct {
	w     *backupWorker
	box   *panzerschrank.Box
	now   time.Time
	reqs  []targetRequest
	fail  error
	key   string
	repo  string
	dir   string
	panel string // the requests directory
	sels  []partSelection
	// progress, if set, is called with the progress function of a run.
	progress func(func([]byte))
	summary  *backuprepo.BackupSummary
}

func newWorkerEnv(t *testing.T) *workerEnv {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	os.Mkdir(data, 0o755)
	raw, err := panzerschrank.LoadOrCreateKey(filepath.Join(data, panzerschrank.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	box, err := panzerschrank.New(raw)
	if err != nil {
		t.Fatal(err)
	}
	wdir := filepath.Join(dir, "worker")
	os.MkdirAll(filepath.Join(wdir, "requests"), 0o770)
	e := &workerEnv{box: box, now: time.Date(2026, 11, 28, 2, 0, 0, 0, time.Local), key: backuprepo.NewRecoveryKey().Reveal(),
		repo: worker.NewRunID(), dir: wdir, panel: filepath.Join(wdir, "requests")}
	e.w = &backupWorker{dataDir: data, requests: e.panel, state: filepath.Join(wdir, "state"),
		now: func() time.Time { return e.now },
		parts: func(_ context.Context, sel partSelection) ([]sourcePart, error) {
			e.sels = append(e.sels, sel)
			return []sourcePart{{name: "ownpanel.db", file: true}}, nil
		},
		runChild: func(_ context.Context, req targetRequest, _ []sourcePart, onProgress func([]byte)) (targetResponse, error) {
			e.reqs = append(e.reqs, req)
			if e.progress != nil && onProgress != nil {
				e.progress(onProgress)
			}
			if e.fail != nil && req.Op == "run" {
				return targetResponse{}, e.fail
			}
			switch req.Op {
			case "run":
				if e.summary != nil {
					return targetResponse{TargetID: e.repo, Backup: e.summary}, nil
				}
				return targetResponse{TargetID: e.repo, Backup: &backuprepo.BackupSummary{SnapshotID: "snap1", Files: 4, Bytes: 40}}, nil
			case "prune":
				return targetResponse{TargetID: e.repo, Prune: &backuprepo.PruneSummary{Removed: make([]backuprepo.SnapshotInfo, 2)}}, nil
			}
			return targetResponse{}, errors.New("unexpected " + req.Op)
		}}
	if err := e.w.check(wdir); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *workerEnv) writeJob(t *testing.T, times ...string) {
	t.Helper()
	sealed, err := worker.SealJob(e.box, worker.Job{Version: worker.JobVersion, Key: e.key, Targets: []worker.JobTarget{{
		ID: "t1", Name: "S3", RepositoryID: e.repo, Times: times, Retention: worker.Retention{Daily: 3},
		Target: target.Config{Kind: target.S3, Region: "eu", Bucket: "b", AccessKeyID: "a", SecretAccessKey: "very-secret-key"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.panel, worker.JobFile), sealed, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (e *workerEnv) status(t *testing.T) worker.Status {
	t.Helper()
	f, err := os.Open(filepath.Join(e.panel, worker.StatusFile))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, err := worker.ParseStatus(f)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (e *workerEnv) run(t *testing.T) error {
	t.Helper()
	return e.w.run(context.Background())
}

func TestBackupWorkerSchedule(t *testing.T) {
	e := newWorkerEnv(t)
	// Nothing set up: nothing to do.
	if err := e.run(t); err != nil || len(e.reqs) != 0 {
		t.Fatalf("%v %v", err, e.reqs)
	}
	e.writeJob(t, "03:00")
	// A new target waits for its first time, even if one passed today.
	e.now = e.now.Add(2 * time.Hour) // 04:00
	if err := e.run(t); err != nil || len(e.reqs) != 0 {
		t.Fatalf("%v %v", err, e.reqs)
	}
	e.now = e.now.Add(22 * time.Hour) // 02:00 next day
	e.run(t)
	if len(e.reqs) != 0 {
		t.Fatal("ran before its time")
	}
	e.now = e.now.Add(65 * time.Minute) // 03:05
	if err := e.run(t); err != nil {
		t.Fatal(err)
	}
	if len(e.reqs) != 2 || e.reqs[0].Op != "run" || e.reqs[1].Op != "prune" || e.reqs[1].Policy.Daily != 3 ||
		e.reqs[0].Key != e.key || e.reqs[0].Target.SecretAccessKey != "very-secret-key" || len(e.reqs[0].Parts) != 1 {
		t.Fatalf("%+v", e.reqs)
	}
	st := e.status(t)
	if st.Running != nil || len(st.Runs) != 1 {
		t.Fatalf("%+v", st)
	}
	r := st.Runs[0]
	if r.Status != worker.Succeeded || r.Trigger != worker.TriggerSchedule || r.SnapshotID != "snap1" || r.Files != 4 || r.Pruned != 2 || r.Error != "" {
		t.Fatalf("%+v", r)
	}
	raw, _ := os.ReadFile(filepath.Join(e.panel, worker.StatusFile))
	if strings.Contains(string(raw), "very-secret-key") || strings.Contains(string(raw), e.key) {
		t.Fatal("secret in the status")
	}
	// Once per time.
	e.now = e.now.Add(5 * time.Minute)
	e.run(t)
	if len(e.reqs) != 2 {
		t.Fatal("ran twice for one time")
	}

	// A failure is reported without secrets or control characters.
	e.fail = errors.New("upload failed\x1b[2J")
	e.now = e.now.Add(24 * time.Hour)
	e.run(t)
	st = e.status(t)
	if len(st.Runs) != 2 || st.Runs[1].Status != worker.Failed || !strings.Contains(st.Runs[1].Error, "upload failed") ||
		strings.ContainsRune(st.Runs[1].Error, 0x1b) {
		t.Fatalf("%+v", st.Runs)
	}
}

func TestBackupWorkerRequests(t *testing.T) {
	e := newWorkerEnv(t)
	e.writeJob(t)
	req := filepath.Join(e.panel, worker.RequestFile)

	id := worker.NewRunID()
	body, _ := worker.FormatRequest(id, "t1")
	os.WriteFile(req, body, 0o640)
	if err := e.run(t); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(req); err == nil {
		t.Fatal("request left in place")
	}
	st := e.status(t)
	if len(st.Runs) != 1 || st.Runs[0].ID != id || st.Runs[0].Trigger != worker.TriggerManual || st.Runs[0].Status != worker.Succeeded {
		t.Fatalf("%+v", st)
	}

	// Anything but the exact form is refused and removed.
	for _, bad := range []string{`{"id":"` + id + `","target":"t1","x":1}`, "garbage", `{"id":"` + id + `","target":"../t1"}`} {
		os.WriteFile(req, []byte(bad), 0o640)
		e.run(t)
		if _, err := os.Lstat(req); err == nil {
			t.Fatal("bad request left in place")
		}
	}
	// A link is taken away without being followed.
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte(`{"id":"`+worker.NewRunID()+`","target":"t1"}`), 0o600)
	os.Symlink(secret, req)
	e.run(t)
	if len(e.status(t).Runs) != 1 {
		t.Fatal("followed a link")
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatal("the link's target was touched")
	}

	// A removed target fails the request.
	id2 := worker.NewRunID()
	body, _ = worker.FormatRequest(id2, "gone")
	os.WriteFile(req, body, 0o640)
	e.run(t)
	st = e.status(t)
	if len(st.Runs) != 2 || st.Runs[1].ID != id2 || st.Runs[1].Status != worker.Failed {
		t.Fatalf("%+v", st.Runs)
	}

	// A job that does not open fails the request and the run.
	os.WriteFile(filepath.Join(e.panel, worker.JobFile), []byte("not sealed"), 0o600)
	id3 := worker.NewRunID()
	body, _ = worker.FormatRequest(id3, "t1")
	os.WriteFile(req, body, 0o640)
	if err := e.run(t); err == nil {
		t.Fatal("ran with a broken job")
	}
	st = e.status(t)
	if len(st.Runs) != 3 || st.Runs[2].Status != worker.Failed || !strings.Contains(st.Runs[2].Error, "settings could not be read") {
		t.Fatalf("%+v", st.Runs)
	}
	// The status keeps a bounded number of results.
	var ws workerState
	data, _ := os.ReadFile(e.w.statePath())
	if err := json.Unmarshal(data, &ws); err != nil || len(ws.Runs) != 3 {
		t.Fatalf("%v %d", err, len(ws.Runs))
	}
}

// A target that holds another repository: no clean-up there, and the
// run fails so the admins are told.
func TestBackupWorkerOtherRepository(t *testing.T) {
	e := newWorkerEnv(t)
	e.writeJob(t)
	e.repo = worker.NewRunID() // the child now reports another id
	body, _ := worker.FormatRequest(worker.NewRunID(), "t1")
	os.WriteFile(filepath.Join(e.panel, worker.RequestFile), body, 0o640)
	if err := e.run(t); err != nil {
		t.Fatal(err)
	}
	for _, r := range e.reqs {
		if r.Op == "prune" {
			t.Fatal("pruned another repository")
		}
	}
	st := e.status(t)
	if len(st.Runs) != 1 || st.Runs[0].Status != worker.Failed || st.Runs[0].Code != worker.CodeOtherBackups {
		t.Fatalf("%+v", st.Runs)
	}
}

// Errors are reported and logged without the target's secrets or the
// recovery key.
func TestBackupWorkerScrubsErrors(t *testing.T) {
	e := newWorkerEnv(t)
	e.writeJob(t)
	e.fail = errors.New("PUT failed: signature very-secret-key; key " + e.key)
	var logged bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(old)
	body, _ := worker.FormatRequest(worker.NewRunID(), "t1")
	os.WriteFile(filepath.Join(e.panel, worker.RequestFile), body, 0o640)
	e.run(t)
	st := e.status(t)
	if len(st.Runs) != 1 || !strings.Contains(st.Runs[0].Error, "PUT failed") {
		t.Fatalf("%+v", st.Runs)
	}
	raw, _ := os.ReadFile(filepath.Join(e.panel, worker.StatusFile))
	for _, out := range []string{string(raw), logged.String()} {
		if strings.Contains(out, "very-secret-key") || strings.Contains(out, e.key) {
			t.Fatalf("secret in %q", out)
		}
	}
	if !strings.Contains(logged.String(), "[hidden]") {
		t.Fatalf("log %q", logged.String())
	}
}

// A folder (holding a link) in place of request.json is refused and
// removed without following the link.
func TestBackupWorkerRequestFolder(t *testing.T) {
	e := newWorkerEnv(t)
	e.writeJob(t)
	secretDir := t.TempDir()
	secret := filepath.Join(secretDir, "keep")
	os.WriteFile(secret, []byte("x"), 0o600)
	req := filepath.Join(e.panel, worker.RequestFile)
	os.Mkdir(req, 0o750)
	os.Symlink(secretDir, filepath.Join(req, "link"))
	os.WriteFile(filepath.Join(req, "f"), []byte("y"), 0o600)
	if err := e.run(t); err != nil {
		t.Fatal(err)
	}
	if len(e.reqs) != 0 {
		t.Fatal("ran for a folder")
	}
	if _, err := os.Lstat(req); err == nil {
		t.Fatal("folder left in the requests")
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatal("followed the link")
	}
	left, _ := filepath.Glob(filepath.Join(e.w.state, "request.*"))
	if len(left) != 0 {
		t.Fatalf("left %v in the state", left)
	}
}

type fakeFileInfo struct {
	fs.FileInfo
	mode fs.FileMode
	size int64
	uid  uint32
}

func (f fakeFileInfo) Mode() fs.FileMode { return f.mode }
func (f fakeFileInfo) Size() int64       { return f.size }
func (f fakeFileInfo) Sys() any          { return &syscall.Stat_t{Uid: f.uid} }

func TestCheckJobFile(t *testing.T) {
	for _, c := range []struct {
		fi   fakeFileInfo
		root bool
		ok   bool
	}{
		{fakeFileInfo{size: 10, uid: 1000}, true, true},
		{fakeFileInfo{size: 10, uid: 0}, true, false},    // root's own file is refused
		{fakeFileInfo{size: 10, uid: 1001}, true, false}, // someone else's
		{fakeFileInfo{size: 10, uid: 1001}, false, true}, // not root: the user's own files
		{fakeFileInfo{mode: fs.ModeSymlink, uid: 1000}, true, false},
		{fakeFileInfo{size: worker.MaxJobSize + 1, uid: 1000}, true, false},
	} {
		if err := checkJobFile(c.fi, c.root, 1000); (err == nil) != c.ok {
			t.Errorf("%+v root=%v: %v", c.fi, c.root, err)
		}
	}
}

func TestAsUserRefusesRoot(t *testing.T) {
	if _, err := asUser(context.Background(), 0, 0, "reading"); err == nil {
		t.Fatal("ran a child as root")
	}
	if _, err := asUser(context.Background(), 1000, 0, "reading"); err == nil {
		t.Fatal("ran a child with the root group")
	}
}

// Reading this server's data fails: never blamed on the target, even when
// the error reads like a target's (permission denied).
func TestBackupWorkerReadDataCode(t *testing.T) {
	e := newWorkerEnv(t)
	e.writeJob(t)
	e.w.parts = func(context.Context, partSelection) ([]sourcePart, error) {
		return nil, fmt.Errorf("open /var/lib/ownpanel/sites: %w", syscall.EACCES)
	}
	body, _ := worker.FormatRequest(worker.NewRunID(), "t1")
	os.WriteFile(filepath.Join(e.panel, worker.RequestFile), body, 0o640)
	if err := e.run(t); err != nil {
		t.Fatal(err)
	}
	st := e.status(t)
	if len(st.Runs) != 1 || st.Runs[0].Status != worker.Failed || st.Runs[0].Code != worker.CodeReadData {
		t.Fatalf("%+v", st.Runs)
	}
}

// The panel's side, through the real child process (the test binary
// stands in for ownpaneld), on a local directory.
func TestChildTargets(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	c := target.Config{Kind: target.Local, Dir: dir}
	key := backuprepo.NewRecoveryKey().Reveal()
	var ct panel.BackupTargets = childTargets{}

	res, err := ct.Test(ctx, c, key)
	if err != nil || res.SetUp || res.Opens {
		t.Fatalf("%+v %v", res, err)
	}
	id, err := ct.Init(ctx, c, key)
	if err != nil || len(id) != 32 {
		t.Fatalf("%q %v", id, err)
	}
	if _, err := ct.Init(ctx, c, key); worker.CodeOf(err) != worker.CodeExists {
		t.Fatalf("second init: %v", err)
	}
	res, err = ct.Test(ctx, c, key)
	if err != nil || !res.SetUp || !res.Opens || res.RepositoryID != id {
		t.Fatalf("%+v %v", res, err)
	}
	res, err = ct.Test(ctx, c, backuprepo.NewRecoveryKey().Reveal())
	if err != nil || !res.SetUp || res.Opens {
		t.Fatalf("other key: %+v %v", res, err)
	}
	if _, err := ct.Snapshots(ctx, c, backuprepo.NewRecoveryKey().Reveal()); worker.CodeOf(err) != worker.CodeWrongKey {
		t.Fatalf("list with another key: %v", err)
	}
	list, err := ct.Snapshots(ctx, c, key)
	if err != nil || len(list) != 0 {
		t.Fatalf("%+v %v", list, err)
	}
	// The test leaves nothing behind.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "ownpanel-test-") {
			t.Fatalf("left %s", e.Name())
		}
	}
	if _, err := ct.Test(ctx, target.Config{Kind: target.Local, Dir: filepath.Join(dir, "missing")}, ""); err == nil {
		t.Fatal("a missing directory passed the test")
	}
}
