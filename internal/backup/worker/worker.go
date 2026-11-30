// Package worker is the contract between the panel and the root-side
// backup worker (ownpaneld backup-worker, run by ownpanel-backup.service and
// its timer). Like updates, the panel never runs anything as root; it only
// leaves files in a directory the worker reads (root:ownpanel, mode 1770):
//
//   - job: everything the worker needs to back up on its own: the targets
//     with their settings and credentials, the schedule, the retention rule
//     and the recovery key. JSON sealed with the panel's secret.key under
//     JobPurpose, so neither credentials nor the recovery key are ever on
//     disk in the clear. Written by the panel whenever something changes.
//   - request.json: "back up now", exactly {"id":"<32 hex>","target":"<id>"}.
//   - status.json: written by the worker: the run under way and the results
//     of the last runs, which the panel takes into its database.
//
// The worker reads the job as the panel's user (it never opens a file in a
// directory the panel controls itself), opens it with secret.key (read the
// same way) and decodes it into fixed structures with unknown fields
// refused, then checks every value (Job.Validate) before it uses any.
package worker

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/panzerschrank"
)

// Files in the worker's request directory.
const (
	JobFile     = "job"
	RequestFile = "request.json"
	StatusFile  = "status.json"
)

// JobPurpose seals the job; part of the format between panel and worker.
const JobPurpose = "ownpanel/backup/worker-job"

// Limits.
const (
	MaxJobSize     = 1 << 20
	MaxRequestSize = 512
	MaxStatusSize  = 1 << 20
	MaxTargets     = 16
	MaxTimes       = 24
	MaxKeep        = 10000
	// KeepResults is how many results status.json keeps.
	KeepResults = 50
	// MaxErrorLen bounds the error text of a result.
	MaxErrorLen = 1000
	// MaxSkippedReported is how many left-out files a result names, and
	// MaxSkippedPath how long each name may be.
	MaxSkippedReported = 5
	MaxSkippedPath     = 300
)

// Triggers of a run.
const (
	TriggerSchedule = "schedule"
	TriggerManual   = "manual"
)

// Results of a run.
const (
	Succeeded = "succeeded"
	Failed    = "failed"
)

var (
	idRe      = regexp.MustCompile(`^[0-9a-z]{1,64}$`)
	runIDRe   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	timeRe    = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)$`)
	requestRe = regexp.MustCompile(`^\{"id":"([0-9a-f]{32})","target":"([0-9a-z]{1,64})"\}$`)
)

// Retention is which backups prune keeps (see backuprepo.Policy).
type Retention struct {
	Last    int `json:"last"`
	Daily   int `json:"daily"`
	Weekly  int `json:"weekly"`
	Monthly int `json:"monthly"`
}

// DefaultRetention keeps 7 daily, 4 weekly and 6 monthly backups.
var DefaultRetention = Retention{Daily: 7, Weekly: 4, Monthly: 6}

// Policy is the rule for backuprepo.Prune.
func (r Retention) Policy() backuprepo.Policy {
	return backuprepo.Policy{Last: r.Last, Daily: r.Daily, Weekly: r.Weekly, Monthly: r.Monthly}
}

// Validate checks the numbers: none negative or huge, at least one set.
func (r Retention) Validate() error {
	for _, n := range []int{r.Last, r.Daily, r.Weekly, r.Monthly} {
		if n < 0 || n > MaxKeep {
			return fmt.Errorf("the numbers of backups to keep must be between 0 and %d", MaxKeep)
		}
	}
	if r.Last+r.Daily+r.Weekly+r.Monthly == 0 {
		return errors.New("keep at least one backup")
	}
	return nil
}

// Job is what the panel hands the worker.
type Job struct {
	Version int    `json:"version"`
	Key     string `json:"key"`
	// Targets are backed up on their schedule or when asked.
	Targets []JobTarget `json:"targets"`
	// ExcludeSites are the names of the sites left out of every backup.
	ExcludeSites []string `json:"exclude_sites,omitempty"`
	// RetiredExcludeMailboxes is in jobs of versions with e-mail (the
	// mailboxes left out); OpenJob accepts and drops it, nothing writes it.
	RetiredExcludeMailboxes []string `json:"exclude_mailboxes,omitempty"`
}

// JobVersion is the version of Job written here.
const JobVersion = 1

// JobTarget is one target in the job.
type JobTarget struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	Target       target.Config `json:"target"`
	RepositoryID string        `json:"repository_id"`
	// Times are the daily times of backups ("03:00"), server time.
	Times     []string  `json:"times"`
	Retention Retention `json:"retention"`
	// Parts are what is backed up, as NormalizeParts returns them; nil
	// (a job of an older panel) is every part.
	Parts []string `json:"parts,omitempty"`
}

// Find returns the target with the id.
func (j Job) Find(id string) (JobTarget, bool) {
	for _, t := range j.Targets {
		if t.ID == id {
			return t, true
		}
	}
	return JobTarget{}, false
}

// Validate checks every value of the job.
func (j Job) Validate() error {
	if j.Version != JobVersion {
		return fmt.Errorf("backup job: unknown version %d", j.Version)
	}
	if len(j.Targets) > MaxTargets {
		return errors.New("backup job: too many targets")
	}
	if len(j.Targets) > 0 {
		if _, err := backuprepo.ParseRecoveryKey(j.Key); err != nil {
			return errors.New("backup job: the recovery key is not valid")
		}
	}
	if !validExclusions(j.ExcludeSites, ValidSiteName) || len(j.RetiredExcludeMailboxes) > 0 {
		return errExclusions
	}
	seen := map[string]bool{}
	for i, t := range j.Targets {
		if !idRe.MatchString(t.ID) || seen[t.ID] {
			return fmt.Errorf("backup job: target %d has no valid id", i+1)
		}
		seen[t.ID] = true
		if t.Name == "" || len(t.Name) > 200 || !runIDRe.MatchString(t.RepositoryID) {
			return fmt.Errorf("backup job: target %s is not valid", t.ID)
		}
		if t.Target.Kind == target.Local || t.Target.PrivateKeyFile != "" {
			return fmt.Errorf("backup job: target %s: only S3 and SFTP targets with the key inline", t.ID)
		}
		if err := t.Target.Validate(); err != nil {
			return fmt.Errorf("backup job: target %s: %w", t.ID, err)
		}
		if _, err := ParseTimes(strings.Join(t.Times, " ")); err != nil {
			return fmt.Errorf("backup job: target %s: %w", t.ID, err)
		}
		if err := t.Retention.Validate(); err != nil {
			return fmt.Errorf("backup job: target %s: %w", t.ID, err)
		}
		if !canonicalParts(t.Parts) {
			return fmt.Errorf("backup job: target %s: the parts to back up are not valid", t.ID)
		}
	}
	return nil
}

// SealJob checks the job and seals it with the panel's key.
func SealJob(box *panzerschrank.Box, j Job) ([]byte, error) {
	if err := j.Validate(); err != nil {
		return nil, err
	}
	plain, err := json.Marshal(j)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	return box.Seal(plain, JobPurpose), nil
}

// OpenJob opens a sealed job, decodes it strictly and checks it.
func OpenJob(box *panzerschrank.Box, sealed []byte) (Job, error) {
	if len(sealed) > MaxJobSize {
		return Job{}, errors.New("backup job: too large")
	}
	plain, err := box.Open(sealed, JobPurpose)
	if err != nil {
		return Job{}, errors.New("backup job: does not open with the panel's secret key")
	}
	defer clear(plain)
	var j Job
	dec := json.NewDecoder(bytes.NewReader(plain))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&j); err != nil {
		return Job{}, errors.New("backup job: not valid")
	}
	if dec.More() {
		return Job{}, errors.New("backup job: unexpected data after it")
	}
	// A job written by a version with e-mail: the mail part and the
	// mailboxes left out are no more.
	j.RetiredExcludeMailboxes = nil
	for i := range j.Targets {
		j.Targets[i].Parts = DropRetiredParts(j.Targets[i].Parts)
	}
	if err := j.Validate(); err != nil {
		return Job{}, err
	}
	return j, nil
}

// NewRunID returns a random run id (32 hex digits).
func NewRunID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// FormatRequest is the content of request.json for "back up now".
func FormatRequest(id, targetID string) ([]byte, error) {
	b := []byte(`{"id":"` + id + `","target":"` + targetID + `"}`)
	if !requestRe.Match(b) {
		return nil, errors.New("backup request: not a valid id")
	}
	return b, nil
}

// ParseRequest accepts exactly what FormatRequest writes (white space
// around it aside) and nothing else.
func ParseRequest(b []byte) (id, targetID string, err error) {
	if len(b) > MaxRequestSize {
		return "", "", errors.New("backup request: too large")
	}
	m := requestRe.FindSubmatch(bytes.TrimSpace(b))
	if m == nil {
		return "", "", errors.New("backup request: not valid")
	}
	return string(m[1]), string(m[2]), nil
}

// Status is what the worker reports in status.json.
type Status struct {
	// Running is the run under way, nil if none.
	Running *Running `json:"running"`
	// Runs are the results of the last runs, newest last.
	Runs []Result `json:"runs"`
}

// Running is a run under way.
type Running struct {
	ID        string    `json:"id"`
	Target    string    `json:"target"`
	Trigger   string    `json:"trigger"`
	StartedAt time.Time `json:"started_at"`
	// Progress is how far it is; nil until the first report.
	Progress *Progress `json:"progress"`
}

// Result is a finished run. Error has no secrets: the worker cleans it, the
// panel removes the target's credentials from it again before it stores it.
type Result struct {
	ID         string    `json:"id"`
	Target     string    `json:"target"`
	Trigger    string    `json:"trigger"`
	Status     string    `json:"status"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	SnapshotID string    `json:"snapshot_id,omitempty"`
	Files      int64     `json:"files"`
	Bytes      int64     `json:"bytes"`
	NewBytes   int64     `json:"new_bytes"`
	Uploaded   int64     `json:"uploaded"`
	Pruned     int       `json:"pruned"`
	// Error is the error text, for the server log only; Code (Code*) is
	// what people are told. With CodePruneFailed, Cause is the code of
	// why removing old backups failed.
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`
	Cause string `json:"cause,omitempty"`
	// Skipped is how many files the backup left out (they could not be
	// read, or are special files); SkippedFirst names the first of them.
	Skipped      int64         `json:"skipped,omitempty"`
	SkippedFirst []SkippedFile `json:"skipped_first,omitempty"`
	// Parts are the sizes of the parts backed up, in the order of
	// ResultParts; ExcludedSites how many sites were left out of it.
	Parts         []PartResult `json:"parts,omitempty"`
	ExcludedSites int          `json:"excluded_sites,omitempty"`
}

// SkippedFile is a file a backup left out. Path is cut to MaxSkippedPath
// bytes and made valid UTF-8.
type SkippedFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// SkippedOf converts the skipped entries of a backup summary for a result:
// at most MaxSkippedReported, with paths cut and valid UTF-8.
func SkippedOf(first []backuprepo.SkippedEntry) []SkippedFile {
	var out []SkippedFile
	for _, e := range first {
		if len(out) == MaxSkippedReported {
			break
		}
		p := e.Path
		if len(p) > MaxSkippedPath {
			p = p[:MaxSkippedPath] + "…"
		}
		r := e.Reason
		if len(r) > MaxSkippedPath {
			r = r[:MaxSkippedPath]
		}
		out = append(out, SkippedFile{Path: strings.ToValidUTF8(p, "\ufffd"), Reason: strings.ToValidUTF8(r, "")})
	}
	return out
}

// Valid tells whether a result is well-formed.
func (r Result) Valid() bool {
	return runIDRe.MatchString(r.ID) && idRe.MatchString(r.Target) &&
		(r.Trigger == TriggerSchedule || r.Trigger == TriggerManual) &&
		(r.Status == Succeeded || r.Status == Failed) && !r.StartedAt.IsZero() && !r.FinishedAt.IsZero()
}

// ParseStatus reads status.json; results that are not well-formed are left
// out, and so are parts of them that are not (the sizes of the parts, a
// progress that does not make sense).
func ParseStatus(r io.Reader) (Status, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxStatusSize+1))
	if err != nil {
		return Status{}, err
	}
	if len(data) > MaxStatusSize {
		return Status{}, errors.New("backup status: too large")
	}
	var st Status
	if err := json.Unmarshal(data, &st); err != nil {
		return Status{}, errors.New("backup status: not valid")
	}
	st.Runs = slices.DeleteFunc(st.Runs, func(r Result) bool { return !r.Valid() })
	for i := range st.Runs {
		r := &st.Runs[i]
		// Runs of versions with e-mail have the size of the mail part.
		r.Parts = slices.DeleteFunc(r.Parts, func(p PartResult) bool { return p.Name == retiredPartMail })
		if !validPartResults(r.Parts) {
			r.Parts = nil
		}
		if r.ExcludedSites < 0 || r.ExcludedSites > MaxExcluded {
			r.ExcludedSites = 0
		}
	}
	if r := st.Running; r != nil {
		switch {
		case !runIDRe.MatchString(r.ID) || !idRe.MatchString(r.Target):
			st.Running = nil
		case r.Progress != nil && !r.Progress.Valid():
			r.Progress = nil
		}
	}
	return st, nil
}

// ParseTimes reads daily times separated by spaces or commas ("03:00
// 15:30"), sorted and without repeats; "" is none.
func ParseTimes(s string) ([]string, error) {
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' })
	if len(fields) > MaxTimes {
		return nil, fmt.Errorf("at most %d times a day", MaxTimes)
	}
	out := []string{}
	for _, f := range fields {
		if len(f) == 4 && f[1] == ':' {
			f = "0" + f
		}
		if !timeRe.MatchString(f) {
			return nil, fmt.Errorf("%q is not a time like 03:00", f)
		}
		out = append(out, f)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func minutes(t string) int {
	h, _ := strconv.Atoi(t[:2])
	m, _ := strconv.Atoi(t[3:])
	return h*60 + m
}

func at(day time.Time, t string) time.Time {
	m := minutes(t)
	return time.Date(day.Year(), day.Month(), day.Day(), m/60, m%60, 0, 0, day.Location())
}

// LastSlot is the newest scheduled time at or before now (today or
// yesterday); zero without times.
func LastSlot(times []string, now time.Time) time.Time {
	var last time.Time
	for _, day := range []time.Time{now.AddDate(0, 0, -1), now} {
		for _, t := range times {
			if s := at(day, t); !s.After(now) && s.After(last) {
				last = s
			}
		}
	}
	return last
}

// NextSlot is the first scheduled time after now; zero without times.
func NextSlot(times []string, now time.Time) time.Time {
	for _, day := range []time.Time{now, now.AddDate(0, 0, 1)} {
		for _, t := range times {
			if s := at(day, t); s.After(now) {
				return s
			}
		}
	}
	return time.Time{}
}
