package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
)

// backupTargetChildCommand is the internal command that talks to the target.
// The parent (root, or the same user when not run as root) writes a
// targetRequest and then the parts on its stdin, and reads one
// targetResponse from its stdout; progress goes to stderr. For a restore,
// the response follows three sections in the same frames on stdout: a
// restoreHead in JSON, the listing (backup.WriteListing) and the content
// (repo.RestoreTar), which root writes to disk itself.
//
// The stream on stdin: the request as a 4-byte big-endian length and JSON,
// then for each part, in the order of the request, frames of one type byte
// and a 4-byte length: frameData (up to maxFrame bytes), then frameEnd, or
// frameError with a message when reading the part failed.
const backupTargetChildCommand = "backup-target-child"

// stoppedReadDelay is how long root still reads from a stopped child.
var stoppedReadDelay = 2 * time.Second

// childArgs start the child; the tests start a misbehaving one.
var childArgs = []string{backupTargetChildCommand}

const (
	frameData  = 'd'
	frameEnd   = 'e'
	frameError = 'x'

	maxFrame    = 1 << 20
	maxRequest  = 1 << 20
	maxResponse = 16 << 20
)

type targetRequest struct {
	Op       string            `json:"op"`
	Target   target.Config     `json:"target"`
	Key      string            `json:"key"`
	CacheDir string            `json:"cache_dir,omitempty"`
	Parts    []partSpec        `json:"parts,omitempty"`
	Policy   backuprepo.Policy `json:"policy"`
	DryRun   bool              `json:"dry_run,omitempty"`
	ReadData bool              `json:"read_data,omitempty"`
	ID       string            `json:"id,omitempty"`
	// Snapshot (an id or "latest") and Exclude (parts to leave out) are
	// for "restore"; Snapshot, StorageID, Folder and WorkDir for the
	// "mailbox" operation (backupmailbox.go).
	Snapshot  string   `json:"snapshot,omitempty"`
	Exclude   []string `json:"exclude,omitempty"`
	StorageID string   `json:"storage_id,omitempty"`
	Folder    string   `json:"folder,omitempty"`
	WorkDir   string   `json:"work_dir,omitempty"`
	// Site, Snapshot and Release choose the version of a site that
	// "site-versions" looks for and "restore-site-version" restores.
	Site    string `json:"site,omitempty"`
	Release string `json:"release,omitempty"`
	// Progress: "run" also writes progress lines (progressPrefix and a
	// runProgress) to stderr for the worker's status.
	Progress bool `json:"progress,omitempty"`
}

// runProgress is one progress line of "run": the part of the snapshot
// being read and the counts so far over all parts.
type runProgress struct {
	Part     string `json:"part"`
	Files    int64  `json:"files"`
	Bytes    int64  `json:"bytes"`
	NewBytes int64  `json:"new_bytes"`
	Uploaded int64  `json:"uploaded"`
}

// runProgressEvery is how often "run" writes a progress line (and at the
// start of every part).
const runProgressEvery = time.Second

// restoreHead opens the stream of a restore.
type restoreHead struct {
	ID    string   `json:"id"`
	Parts []string `json:"parts"`
}

const maxRestoreHead = 64 << 10

type partSpec struct {
	Name string `json:"name"`
	File bool   `json:"file,omitempty"`
}

type targetResponse struct {
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"` // worker.Code*
	// NothingWritten: the request failed before anything could have been
	// written to the target (reading the request, connecting, a target
	// that is set up already). Only then may init forget its key.
	NothingWritten bool                       `json:"nothing_written,omitempty"`
	Test           *testResult                `json:"test,omitempty"`
	TargetID       string                     `json:"target_id,omitempty"`
	Backup         *backuprepo.BackupSummary  `json:"backup,omitempty"`
	Snapshots      []snapshotRow              `json:"snapshots,omitempty"`
	Prune          *backuprepo.PruneSummary   `json:"prune,omitempty"`
	DryRun         bool                       `json:"dry_run,omitempty"`
	Check          *backuprepo.CheckResult    `json:"check,omitempty"`
	Restore        *backuprepo.RestoreSummary `json:"restore,omitempty"`
	Forgot         string                     `json:"forgot,omitempty"`
	Mailbox        *mailboxArchive            `json:"mailbox,omitempty"`
	// SiteVersions: what "site-versions" found, one row per version and
	// backup that holds it.
	SiteVersions []siteVersionRow `json:"site_versions,omitempty"`
	// SiteVersionsUnread: how many backups could not be read through;
	// SiteVersionsTruncated: there were more versions than were listed.
	SiteVersionsUnread    int  `json:"site_versions_unread,omitempty"`
	SiteVersionsTruncated bool `json:"site_versions_truncated,omitempty"`
	// AppData: the backups "app-data-backups" found that hold an app's
	// data (unread ones are counted in SiteVersionsUnread).
	AppData []appDataRow `json:"app_data,omitempty"`
	// Databases: the backups "database-backups" found that hold a
	// complete dump of a database (unread ones are counted in
	// SiteVersionsUnread).
	Databases []databaseRow `json:"databases,omitempty"`
}

type siteVersionRow struct {
	Snapshot     string    `json:"snapshot"`
	SnapshotTime time.Time `json:"snapshot_time"`
	Release      string    `json:"release"`
	Files        int64     `json:"files"`
	Bytes        int64     `json:"bytes"`
}

type snapshotRow struct {
	ID    string    `json:"id"`
	Time  time.Time `json:"time"`
	Host  string    `json:"host,omitempty"`
	Parts []string  `json:"parts,omitempty"`
	Files int64     `json:"files"`
	Bytes int64     `json:"bytes"`
	Error string    `json:"error,omitempty"`
	Code  string    `json:"code,omitempty"`
}

// notStartedError is returned by runTargetChild when the child did not
// start, so nothing reached the target.
type notStartedError struct{ err error }

func (e notStartedError) Error() string { return e.err.Error() }
func (e notStartedError) Unwrap() error { return e.err }

// runTargetChild starts the child (as backupUser when we are root), sends
// it req and the parts, and returns its response.
func runTargetChild(ctx context.Context, req targetRequest, parts []sourcePart) (targetResponse, error) {
	return runTargetChildIO(ctx, req, parts, nil, nil, nil)
}

// runTargetChildStream is runTargetChild for operations whose child sends
// sections before its response (a restore): consume reads them from the
// child's stdout. If consume fails, the child is stopped.
func runTargetChildStream(ctx context.Context, req targetRequest, parts []sourcePart, consume func(io.Reader) error) (targetResponse, error) {
	return runTargetChildIO(ctx, req, parts, consume, nil, nil)
}

// runTargetChildProgress is runTargetChild, with the child's progress
// lines (progressPrefix and JSON) passed to onProgress instead of stderr.
func runTargetChildProgress(ctx context.Context, req targetRequest, parts []sourcePart, onProgress func([]byte)) (targetResponse, error) {
	return runTargetChildIO(ctx, req, parts, nil, nil, onProgress)
}

// restoreFD is where the child writes what it restores (a tar stream): a
// pipe the parent hands it besides stdin, stdout and stderr.
const restoreFD = 3

// runTargetChildOut is runTargetChild that also copies what the child
// writes to restoreFD into restored. What comes through there is from the
// target: whoever reads it must not trust it.
func runTargetChildOut(ctx context.Context, req targetRequest, parts []sourcePart, restored io.Writer) (targetResponse, error) {
	return runTargetChildIO(ctx, req, parts, nil, restored, nil)
}

// runTargetChildIO runs the child; consume (when not nil) reads what it
// sends on stdout before its response, restored (when not nil) gets what it
// writes to restoreFD, onProgress (when not nil) gets its progress lines.
func runTargetChildIO(ctx context.Context, req targetRequest, parts []sourcePart, consume func(io.Reader) error, restored io.Writer, onProgress func([]byte)) (targetResponse, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	self, err := os.Executable()
	if err != nil {
		return targetResponse{}, notStartedError{err}
	}
	cmd := exec.CommandContext(ctx, self, childArgs...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 30 * time.Second
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "TMPDIR=/tmp"}
	var cred *syscall.Credential
	if os.Geteuid() == 0 {
		var home string
		if cred, home, err = backupUserCredential(); err != nil {
			return targetResponse{}, notStartedError{err}
		}
		cmd.Env = append(cmd.Env, "HOME="+home)
	}
	// A session of its own: no terminal to write to past cleanWriter.
	cmd.SysProcAttr = childAttr(cred)
	var out bytes.Buffer
	var stdout io.ReadCloser
	if consume == nil {
		cmd.Stdout = &limitWriter{w: &out, n: maxResponse}
	} else if stdout, err = cmd.StdoutPipe(); err != nil {
		return targetResponse{}, err
	}
	var stderr io.Writer = &cleanWriter{w: os.Stderr}
	if onProgress != nil {
		stderr = &progressSplitter{onProgress: onProgress, rest: stderr}
	}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return targetResponse{}, notStartedError{err}
	}
	var outR, outW *os.File
	if restored != nil {
		if outR, outW, err = os.Pipe(); err != nil {
			return targetResponse{}, notStartedError{err}
		}
		defer outR.Close()
		cmd.ExtraFiles = []*os.File{outW} // restoreFD
	}
	if err := cmd.Start(); err != nil {
		if outW != nil {
			outW.Close()
		}
		return targetResponse{}, notStartedError{fmt.Errorf("start the backup process: %w", err)}
	}
	if consume != nil || restored != nil {
		// When the run is stopped, the child is too, but a process it
		// started may hold its stdout (or restoreFD) open and never send:
		// close our end after a moment, so we do not wait for it.
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-done:
				return
			case <-ctx.Done():
			}
			t := time.NewTimer(stoppedReadDelay)
			defer t.Stop()
			select {
			case <-done:
			case <-t.C:
				if stdout != nil {
					stdout.Close()
				}
				if outR != nil {
					outR.Close()
				}
			}
		}()
	}
	copied := make(chan error, 1)
	if restored != nil {
		outW.Close()
		go func() {
			_, err := io.Copy(restored, outR)
			if err != nil {
				// Whoever reads gave up: the child's writes fail from now on.
				outR.Close()
				cancel()
			}
			copied <- err
		}()
	} else {
		copied <- nil
	}
	sendErr := sendRequest(stdin, req, parts)
	stdin.Close()
	var consumeErr error
	if consume != nil {
		br := bufio.NewReaderSize(stdout, 64<<10)
		if consumeErr = consume(br); consumeErr == nil {
			if _, err := io.Copy(&limitWriter{w: &out, n: maxResponse}, br); err != nil {
				consumeErr = fmt.Errorf("read the result of the backup process: %w", err)
			}
		}
		if consumeErr != nil {
			// Not read to the end: the child could send forever. Stop it and
			// close our end, so it cannot block on a full pipe either.
			// (When the child failed first, consume got its message in a
			// frameError.)
			cancel()
			stdout.Close()
		}
	}
	waitErr := cmd.Wait()
	copyErr := <-copied
	if consumeErr != nil {
		return targetResponse{}, consumeErr
	}
	if copyErr != nil {
		// Whoever read what the child restored gave up first; what the
		// child then reports follows from that.
		return targetResponse{}, copyErr
	}
	var resp targetResponse
	if jerr := json.Unmarshal(out.Bytes(), &resp); jerr != nil {
		if waitErr != nil {
			return targetResponse{}, fmt.Errorf("the backup process failed: %w", waitErr)
		}
		return targetResponse{}, errors.New("the backup process gave no valid result")
	}
	if resp.Error != "" {
		return resp, &worker.TargetError{Code: resp.Code, Msg: clean(resp.Error)}
	}
	if waitErr != nil {
		return resp, fmt.Errorf("the backup process failed: %w", waitErr)
	}
	if sendErr != nil {
		return resp, sendErr
	}
	return resp, nil
}

// backupUserCredential returns the ids of backupUser, with no extra groups.
func backupUserCredential() (*syscall.Credential, string, error) {
	u, err := user.Lookup(backupUser)
	if err != nil {
		return nil, "", fmt.Errorf("the user %s is missing (run update.sh, or install.sh, to create it): %w", backupUser, err)
	}
	uid, err1 := strconv.ParseUint(u.Uid, 10, 32)
	gid, err2 := strconv.ParseUint(u.Gid, 10, 32)
	if err1 != nil || err2 != nil || uid == 0 || gid == 0 {
		return nil, "", fmt.Errorf("the user %s has unexpected ids", backupUser)
	}
	return &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{}}, u.HomeDir, nil
}

// sendRequest writes the request and then each part's stream as frames.
// When reading a part fails, the child learns it from a frameError and
// stops; the parent stops sending.
func sendRequest(w io.Writer, req targetRequest, parts []sourcePart) error {
	bw := bufio.NewWriterSize(w, 64<<10)
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(data)))
	if _, err := bw.Write(n[:]); err != nil {
		return err
	}
	if _, err := bw.Write(data); err != nil {
		return err
	}
	for _, p := range parts {
		fw := &frameWriter{w: bw}
		if err := p.write(fw); err != nil {
			if fw.err == nil {
				// The source failed (not the pipe to the child): tell it.
				writeFrame(bw, frameError, []byte(err.Error()))
				bw.Flush()
			}
			return fmt.Errorf("%s: %w", p.name, err)
		}
		if err := writeFrame(bw, frameEnd, nil); err != nil {
			return err
		}
	}
	return bw.Flush()
}

func writeFrame(w io.Writer, typ byte, p []byte) error {
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(p)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(p)
	return err
}

// frameWriter cuts what is written into data frames.
type frameWriter struct {
	w   io.Writer
	err error // a write to the child failed
}

func (f *frameWriter) Write(p []byte) (int, error) {
	if f.err != nil {
		return 0, f.err
	}
	written := 0
	for len(p) > 0 {
		n := min(len(p), maxFrame)
		if err := writeFrame(f.w, frameData, p[:n]); err != nil {
			f.err = fmt.Errorf("the backup process stopped reading: %w", err)
			return written, f.err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

// errFromChild marks an error the other side sent in a frameError; its
// text is empty, the message follows it.
var errFromChild = errors.New("")

// frameReader reads the data frames of one part, up to its end.
type frameReader struct {
	r    io.Reader
	left int
	done bool
}

func (f *frameReader) Read(p []byte) (int, error) {
	for f.left == 0 {
		if f.done {
			return 0, io.EOF
		}
		var hdr [5]byte
		if _, err := io.ReadFull(f.r, hdr[:]); err != nil {
			return 0, fmt.Errorf("stream from the parent ended early: %w", err)
		}
		n := binary.BigEndian.Uint32(hdr[1:])
		if n > maxFrame {
			return 0, errors.New("stream from the parent: frame too large")
		}
		switch hdr[0] {
		case frameData:
			f.left = int(n)
		case frameEnd:
			if n != 0 {
				return 0, errors.New("stream from the parent: bad frame")
			}
			f.done = true
		case frameError:
			msg := make([]byte, n)
			if _, err := io.ReadFull(f.r, msg); err != nil {
				return 0, err
			}
			return 0, fmt.Errorf("%w%s", errFromChild, clean(string(msg)))
		default:
			return 0, errors.New("stream from the parent: bad frame")
		}
	}
	p = p[:min(len(p), f.left)]
	n, err := f.r.Read(p)
	f.left -= n
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// runBackupTargetChild is the child: it reads the request, does the work
// and writes the response. It is the only part that talks to the target.
func runBackupTargetChild(args []string) error {
	if len(args) > 0 {
		return errors.New("backup-target-child takes no arguments (it is started by backup-target)")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	in := bufio.NewReaderSize(os.Stdin, 64<<10)
	resp, err := serveTargetRequest(ctx, in, os.Stdout, os.Stderr)
	if err != nil {
		resp.Error, resp.Code = err.Error(), worker.CodeFor(err)
	}
	if jerr := json.NewEncoder(os.Stdout).Encode(resp); jerr != nil && err == nil {
		err = jerr
	}
	if err != nil {
		os.Exit(1)
	}
	return nil
}

func readRequest(r io.Reader) (targetRequest, error) {
	var n [4]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return targetRequest{}, fmt.Errorf("read the request: %w", err)
	}
	size := binary.BigEndian.Uint32(n[:])
	if size > maxRequest {
		return targetRequest{}, errors.New("the request is too large")
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return targetRequest{}, fmt.Errorf("read the request: %w", err)
	}
	var req targetRequest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return targetRequest{}, errors.New("the request is not valid")
	}
	clear(data)
	return req, nil
}

// serveTargetRequest does the work of one request; out gets the sections
// of a restore (the response is written by the caller).
func serveTargetRequest(ctx context.Context, in io.Reader, out, progress io.Writer) (resp targetResponse, err error) {
	req, err := readRequest(in)
	if err != nil {
		resp.NothingWritten = true
		return resp, err
	}
	if req.Op == "test" {
		return serveTest(ctx, req)
	}
	if req.Op == "restore" {
		// The parent reads the sections first: an error before them (a
		// wrong key, no such backup) goes there.
		cw := &countWriter{w: out}
		out = cw
		defer func() {
			if err != nil && cw.n == 0 {
				writeFrame(cw, frameError, []byte(err.Error()))
			}
		}()
	}
	key, err := backuprepo.ParseRecoveryKey(req.Key)
	req.Key = ""
	if err != nil {
		resp.NothingWritten = true
		return resp, err
	}
	store, err := req.Target.Open(ctx)
	if err != nil {
		resp.NothingWritten = true
		return resp, err
	}
	defer store.Close()

	opts := backuprepo.Options{}
	if req.CacheDir != "" {
		if err := os.MkdirAll(req.CacheDir, 0o700); err != nil {
			fmt.Fprintf(progress, "Warning: no local cache (%v); every file is read in full\n", err)
		} else {
			opts.CacheDir = req.CacheDir
		}
	}

	var r *backuprepo.Repo
	if req.Op == "init" {
		r, err = backuprepo.Init(ctx, store, key, opts)
		// Any other error of Init may come after the config was stored
		// (an answer lost on the way back).
		resp.NothingWritten = errors.Is(err, backuprepo.ErrExists)
	} else {
		r, err = backuprepo.Open(ctx, store, key, opts)
	}
	if err != nil {
		return resp, err
	}
	resp.TargetID = r.ID()
	if req.Op == "run" || req.Op == "prune" {
		// Leftovers of uploads a crash cut off; only a matter of space.
		if n, err := target.RemoveTemp(ctx, store); err != nil {
			fmt.Fprintf(progress, "Warning: could not remove leftovers of interrupted uploads: %v\n", err)
		} else if n > 0 {
			fmt.Fprintf(progress, "Removed %d leftovers of interrupted uploads.\n", n)
		}
	}

	switch req.Op {
	case "init":
	case "run":
		parts := make([]backuprepo.Part, len(req.Parts))
		for i, p := range req.Parts {
			fr := &frameReader{r: in}
			copyPart := func(w io.Writer) error {
				_, err := io.Copy(w, fr)
				return err
			}
			parts[i] = backuprepo.Part{Name: p.Name}
			if p.File {
				parts[i].File = copyPart
			} else {
				parts[i].Tar = copyPart
			}
		}
		pr := &progressPrinter{w: progress, every: 10 * time.Second}
		report := pr.print
		if req.Progress {
			lines := &progressLines{w: progress, every: runProgressEvery}
			report = func(b backuprepo.BackupProgress) {
				pr.print(b)
				lines.print(b)
			}
		}
		sum, err := r.Backup(ctx, parts, backuprepo.BackupOptions{Progress: report})
		if err != nil {
			return resp, err
		}
		resp.Backup = &sum
	case "list":
		infos, err := r.Snapshots(ctx)
		if err != nil {
			return resp, err
		}
		resp.Snapshots = []snapshotRow{}
		for _, info := range infos {
			row := snapshotRow{ID: info.ID, Time: info.Time}
			s, err := r.Snapshot(ctx, info.ID)
			if err != nil {
				if ctx.Err() != nil {
					return resp, ctx.Err()
				}
				row.Error, row.Code = err.Error(), worker.CodeFor(err)
			} else {
				row.Host, row.Parts, row.Files, row.Bytes = s.Host, s.Parts, s.Files, s.Bytes
			}
			resp.Snapshots = append(resp.Snapshots, row)
		}
	case "prune":
		sum, err := r.Prune(ctx, req.Policy, backuprepo.PruneOptions{DryRun: req.DryRun})
		if err != nil {
			if ctx.Err() == nil && strings.Contains(err.Error(), "forget it") {
				err = fmt.Errorf("%w; to forget it: ownpaneld backup-target forget <id>", err)
			}
			return resp, err
		}
		resp.Prune, resp.DryRun = &sum, req.DryRun
	case "forget":
		if err := r.Forget(ctx, req.ID); err != nil {
			return resp, err
		}
		resp.Forgot = req.ID
	case "mailbox":
		res, err := serveMailbox(ctx, r, req, progress)
		if err != nil {
			return resp, err
		}
		resp.Mailbox = res
	case "site-versions":
		scan, err := siteVersions(ctx, r, req.Site)
		if err != nil {
			return resp, err
		}
		resp.SiteVersions, resp.SiteVersionsUnread, resp.SiteVersionsTruncated = scan.Rows, scan.Unread, scan.Truncated
	case "restore-site-version":
		if err := restoreSiteVersion(ctx, r, req); err != nil {
			return resp, err
		}
	case "app-data-backups":
		rows, unread, err := appDataBackups(ctx, r, req.Site, req.Snapshot)
		if err != nil {
			return resp, err
		}
		resp.AppData, resp.SiteVersionsUnread = rows, unread
	case "restore-app-data":
		if err := restoreAppData(ctx, r, req); err != nil {
			return resp, err
		}
	case "database-backups":
		rows, unread, err := databaseBackups(ctx, r, req.Site, req.Snapshot)
		if err != nil {
			return resp, err
		}
		resp.Databases, resp.SiteVersionsUnread = rows, unread
	case "restore-database":
		if err := restoreDatabase(ctx, r, req); err != nil {
			return resp, err
		}
	case "check":
		pr := &progressPrinter{w: progress, every: 10 * time.Second}
		res, err := r.Check(ctx, backuprepo.CheckOptions{ReadData: req.ReadData, Progress: pr.check})
		resp.Check = &res
		if err != nil && !errors.Is(err, backuprepo.ErrCheckFailed) {
			return resp, err
		}
	case "restore":
		sum, err := sendRestore(ctx, out, r, req)
		if err != nil {
			return resp, err
		}
		resp.Restore = &sum
	default:
		return resp, fmt.Errorf("unknown operation %q", clean(req.Op))
	}
	return resp, nil
}

// sendRestore writes the sections of a restore to out: the snapshot's id
// and parts, its listing and its content. A section that fails ends in a
// frameError, so root stops reading.
func sendRestore(ctx context.Context, out io.Writer, r *backuprepo.Repo, req targetRequest) (backuprepo.RestoreSummary, error) {
	var sum backuprepo.RestoreSummary
	id := req.Snapshot
	if id == "latest" {
		snaps, err := r.Snapshots(ctx)
		if err != nil {
			return sum, err
		}
		if len(snaps) == 0 {
			return sum, errors.New("the target holds no backups")
		}
		id = snaps[0].ID
	}
	s, err := r.Snapshot(ctx, id)
	if err != nil {
		return sum, err
	}
	filter := backup.Without(req.Exclude...)
	bw := bufio.NewWriterSize(out, 64<<10)
	section := func(write func(io.Writer) error) error {
		fw := &frameWriter{w: bw}
		if err := write(fw); err != nil {
			if fw.err == nil {
				writeFrame(bw, frameError, []byte(err.Error()))
				bw.Flush()
			}
			return err
		}
		return writeFrame(bw, frameEnd, nil)
	}
	err = section(func(w io.Writer) error {
		return json.NewEncoder(w).Encode(restoreHead{ID: s.ID, Parts: s.Parts})
	})
	if err == nil {
		err = section(func(w io.Writer) error { return backup.WriteListing(ctx, w, s, filter) })
	}
	if err == nil {
		err = section(func(w io.Writer) error {
			var err error
			sum, err = r.RestoreTar(ctx, s.ID, w, backuprepo.RestoreOptions{Filter: filter})
			return err
		})
	}
	if ferr := bw.Flush(); err == nil {
		err = ferr
	}
	return sum, err
}

// progressPrinter writes a progress line at most every so often.
type progressPrinter struct {
	w     io.Writer
	every time.Duration
	mu    sync.Mutex
	last  time.Time
}

func (p *progressPrinter) due() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if p.last.IsZero() {
		p.last = now
		return false
	}
	if now.Sub(p.last) < p.every {
		return false
	}
	p.last = now
	return true
}

func (p *progressPrinter) print(b backuprepo.BackupProgress) {
	if p.due() {
		fmt.Fprintf(p.w, "… %s: %d files, %s read, %s new, %s uploaded\n", b.Part, b.Files, size(b.Bytes), size(b.NewBytes), size(b.Uploaded))
	}
}

func (p *progressPrinter) check(c backuprepo.CheckProgress) {
	if p.due() {
		fmt.Fprintf(p.w, "… read %d of %d pieces\n", c.Read, c.Total)
	}
}

// progressLines writes progress lines for the worker: at the start of
// every part and at most every so often within one.
type progressLines struct {
	w     io.Writer
	every time.Duration
	mu    sync.Mutex
	part  string
	last  time.Time
}

func (p *progressLines) print(b backuprepo.BackupProgress) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if b.Part == p.part && now.Sub(p.last) < p.every {
		return
	}
	p.part, p.last = b.Part, now
	line, err := json.Marshal(runProgress{Part: b.Part, Files: b.Files, Bytes: b.Bytes, NewBytes: b.NewBytes, Uploaded: b.Uploaded})
	if err == nil {
		fmt.Fprintf(p.w, "%s%s\n", progressPrefix, line)
	}
}

// countWriter counts what is written through it.
type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// progressSplitter passes lines that start with progressPrefix to
// onProgress (without the prefix) and the rest to rest. Lines longer than
// maxProgressLine are passed to rest in pieces.
type progressSplitter struct {
	onProgress func([]byte)
	rest       io.Writer
	buf        []byte
}

const maxProgressLine = 4096

func (p *progressSplitter) Write(b []byte) (int, error) {
	n := len(b)
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			p.buf = append(p.buf, b...)
			if len(p.buf) > maxProgressLine {
				p.rest.Write(p.buf)
				p.buf = p.buf[:0]
			}
			break
		}
		line := append(p.buf, b[:i+1]...)
		p.buf = p.buf[:0]
		b = b[i+1:]
		if rest, ok := bytes.CutPrefix(line, []byte(progressPrefix)); ok {
			p.onProgress(bytes.TrimRight(rest, "\n"))
			continue
		}
		p.rest.Write(line)
	}
	return n, nil
}

// cleanWriter passes text on with control characters other than newline
// and tab replaced, so the child cannot steer the terminal.
type cleanWriter struct{ w io.Writer }

func (c *cleanWriter) Write(p []byte) (int, error) {
	q := bytes.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return '?'
		}
		return r
	}, p)
	if _, err := c.w.Write(q); err != nil {
		return 0, err
	}
	return len(p), nil
}
