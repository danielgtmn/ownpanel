package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// Scheduled backups to targets off the server (#162). Admins add targets
// (S3 or S3-compatible storage, SFTP), set when backups run and which are
// kept, and can start one at once. The panel itself never backs up: like
// updates, it leaves files for the root-side worker (ownpanel-backup.service
// and its timer, see internal/backup/worker and deploy/):
//
//   - the job: targets, credentials, schedule, retention and the recovery
//     key, sealed with secret.key; rewritten on every change;
//   - request.json for "back up now";
//   - status.json comes back with the run under way and the results, which
//     the panel records (runs, activity log) and mails admins about.
//
// Setting a target up, testing it and listing its backups need a
// connection to the target; the panel does that through the same process
// the worker uses (ownpaneld backup-target-child), run as its own user,
// behind BackupTargets.
//
// The recovery key opens every backup. It is made when the first target
// is set up and handed out (by AddBackupTarget, and by RecoveryKey) until
// an admin confirms it is kept safe (ConfirmRecoveryKey); otherwise it is
// kept only sealed: in the database and inside the sealed job.

// Purposes of sealed values; part of the stored format, never change them.
const (
	backupCredentialsPurpose = "ownpanel/backup/target-credentials"
	backupKeyPurpose         = "ownpanel/backup/recovery-key"
)

const (
	// backupKeepRuns is how many runs of each target the panel keeps.
	backupKeepRuns = 100
	// backupDefaultTime is when new targets are backed up.
	backupDefaultTime = "03:00"
	// backupDefaultAlertDays: mail the admins after this many days without
	// a backup that worked.
	backupDefaultAlertDays = 3
	backupMaxAlertDays     = 365
	// backupRunningStale: a run reported as under way for longer than this
	// died without reporting (the service's time limit is shorter).
	backupRunningStale = 25 * time.Hour
	// backupRequestStale: a "back up now" not taken up for this long,
	// while no backup runs, is replaced by a new one.
	backupRequestStale = 15 * time.Minute
	// backupFailMailGap: at most one failure mail per target this often.
	backupFailMailGap = 12 * time.Hour
	// backupTimeout bounds what the panel does on a target itself.
	backupTimeout     = 2 * time.Minute
	backupListTimeout = 5 * time.Minute
	maxBackupName     = 100
	maxBackupSetting  = 4096
	maxBackupKey      = 64 << 10
	maxBackupHostKeys = 32
)

// BackupTargets connects to backup targets for the panel. key is the
// recovery key in its written form. Errors carry a worker.Code* (see
// worker.CodeOf) for the known cases; their text has no secrets.
type BackupTargets interface {
	// Init sets an empty target up and returns its repository id.
	Init(ctx context.Context, t target.Config, key string) (string, error)
	// Test writes, reads and deletes a small object, then tells whether
	// the target is set up and, with key, whether key opens it.
	Test(ctx context.Context, t target.Config, key string) (BackupTest, error)
	// Snapshots lists the backups on the target.
	Snapshots(ctx context.Context, t target.Config, key string) ([]BackupSnapshot, error)
	// SiteVersions lists the versions of a site in every backup on the
	// target (one entry per version and backup).
	SiteVersions(ctx context.Context, t target.Config, key, site string) (BackupSiteScan, error)
	// RestoreSiteVersion writes the files of a version of a site in a
	// backup to w as an uncompressed tar stream, with names relative to
	// the version's folder. Untrusted, like an upload. Errors with
	// worker.CodeNotFound: no such backup, or the version is not in it.
	RestoreSiteVersion(ctx context.Context, t target.Config, key, backup, site, version string, w io.Writer) error
}

// BackupTest is what BackupTargets.Test found.
type BackupTest struct {
	// SetUp: the target holds backups (a config).
	SetUp bool
	// Opens: the key opens them; RepositoryID is then their id.
	Opens        bool
	RepositoryID string
}

// BackupConfig tells the panel how backups are run.
type BackupConfig struct {
	// Dir is the root-side worker's request directory (see
	// internal/backup/worker); "" means scheduled backups are not set up
	// (the panel was not installed with install.sh).
	Dir string
	// Targets connects to targets; nil means targets cannot be added or
	// tested here.
	Targets BackupTargets
}

type backups struct {
	cfg BackupConfig
	// mu serializes changes to targets, the recovery key and the job.
	mu sync.Mutex
	// recordMu serializes taking in results and the overdue check; no
	// mail is sent while it is held.
	recordMu sync.Mutex
	// failMu guards failMailed, when the last failure mail per target
	// went out.
	failMu     sync.Mutex
	failMailed map[string]time.Time
}

func newBackups(cfg BackupConfig) *backups {
	return &backups{cfg: cfg, failMailed: map[string]time.Time{}}
}

// supported: the worker's directory exists (install.sh made it).
func (b *backups) supported() bool {
	if b.cfg.Dir == "" {
		return false
	}
	st, err := os.Stat(b.cfg.Dir)
	return err == nil && st.IsDir()
}

func (b *backups) path(name string) string { return filepath.Join(b.cfg.Dir, name) }

// ---- types ----

// BackupTargetSettings are a target's settings (see internal/backup/target
// for each). The secret ones (secret_access_key, password, private_key,
// private_key_passphrase) are only ever written: they never come back, and
// left empty when changing a target, the stored ones stay.
type BackupTargetSettings struct {
	Type                 string   `json:"type"`
	Endpoint             string   `json:"endpoint,omitempty"`
	Region               string   `json:"region,omitempty"`
	Bucket               string   `json:"bucket,omitempty"`
	Prefix               string   `json:"prefix,omitempty"`
	PathStyle            bool     `json:"path_style,omitempty"`
	AccessKeyID          string   `json:"access_key_id,omitempty"`
	SecretAccessKey      string   `json:"secret_access_key,omitempty"`
	Addr                 string   `json:"addr,omitempty"`
	User                 string   `json:"user,omitempty"`
	Password             string   `json:"password,omitempty"`
	PrivateKey           string   `json:"private_key,omitempty"`
	PrivateKeyPassphrase string   `json:"private_key_passphrase,omitempty"`
	HostKeys             []string `json:"host_keys,omitempty"`
	Root                 string   `json:"root,omitempty"`
}

// BackupSchedule is when a target is backed up: daily at Times (server
// time, "03:00"; none: only when asked), and after how many days without a
// backup that worked the admins get a mail (0: never).
type BackupSchedule struct {
	Times          []string `json:"times"`
	AlertAfterDays int      `json:"alert_after_days"`
}

// BackupRetention is which backups are kept after each backup: the newest
// Last, and the newest of each of the last Daily days, Weekly weeks and
// Monthly months.
type BackupRetention = worker.Retention

// BackupTargetInput adds a target. Schedule, Retention and Parts are
// optional (daily at 03:00, mail after 3 days; 7 daily, 4 weekly, 6
// monthly; every part).
type BackupTargetInput struct {
	Name      string
	Settings  BackupTargetSettings
	Schedule  *BackupSchedule
	Retention *BackupRetention
	// Parts are what is backed up (worker.Part*); "panel" is always
	// added.
	Parts []string
}

// BackupTargetChange changes a target's name, settings or parts; nil
// fields stay.
type BackupTargetChange struct {
	Name     *string
	Settings *BackupTargetSettings
	Parts    *[]string
}

// BackupProgress is how far a backup under way is: the part being backed
// up, the parts done before it, and the counts so far over all parts.
type BackupProgress = worker.Progress

// BackupRunPart is the size of one part of a backup run.
type BackupRunPart = store.BackupRunPart

// BackupRun is one backup run to a target.
type BackupRun struct {
	ID         string    `json:"id"`
	Trigger    string    `json:"trigger"`
	Status     string    `json:"status"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	SnapshotID string    `json:"snapshot_id"`
	Files      int64     `json:"files"`
	Bytes      int64     `json:"bytes"`
	NewBytes   int64     `json:"new_bytes"`
	Uploaded   int64     `json:"uploaded"`
	Pruned     int       `json:"pruned"`
	Error      string    `json:"error"`
	// Skipped is how many files the backup left out (they could not be
	// read, or are special files such as sockets); the rest is saved.
	// SkippedFirst names the first few.
	Skipped      int64           `json:"skipped"`
	SkippedFirst []BackupSkipped `json:"skipped_first"`
	// Parts are the sizes of the parts it backed up (empty for a run that
	// failed or is older than this record); ExcludedSites and
	// ExcludedMailboxes how many sites and mailboxes were left out.
	Parts             []BackupRunPart `json:"parts"`
	ExcludedSites     int             `json:"excluded_sites"`
	ExcludedMailboxes int             `json:"excluded_mailboxes"`
}

// BackupSkipped is a file a backup left out, and why.
type BackupSkipped struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// BackupRunning is a run under way. Progress is nil until the backup
// service first reports it; ExpectedFiles is how many files the last
// backup that worked held (nil if none did), to show how far it is.
type BackupRunning struct {
	Trigger       string          `json:"trigger"`
	StartedAt     time.Time       `json:"started_at"`
	Progress      *BackupProgress `json:"progress"`
	ExpectedFiles *int64          `json:"expected_files"`
}

// BackupTarget is what callers see of a target. Credentials never leave
// the panel: CredentialsSet only names which are stored.
type BackupTarget struct {
	ID             string               `json:"id"`
	Name           string               `json:"name"`
	Type           string               `json:"type"`
	Description    string               `json:"description"`
	Settings       BackupTargetSettings `json:"settings"`
	CredentialsSet []string             `json:"credentials_set"`
	RepositoryID   string               `json:"repository_id"`
	Schedule       BackupSchedule       `json:"schedule"`
	Retention      BackupRetention      `json:"retention"`
	// Parts are what is backed up, in the order of worker.AllParts;
	// always with "panel".
	Parts []string `json:"parts"`
	// NextRun is the next scheduled backup (nil without times or when
	// scheduled backups are not set up).
	NextRun     *time.Time `json:"next_run"`
	LastRun     *BackupRun `json:"last_run"`
	LastSuccess *BackupRun `json:"last_success"`
	// Overdue: no backup worked for longer than AlertAfterDays.
	Overdue bool `json:"overdue"`
	// Running is the run under way; Requested: "back up now" waits for
	// the worker.
	Running   *BackupRunning `json:"running"`
	Requested bool           `json:"requested"`
	// RequestStuck: the "back up now" waited for more than 15 minutes
	// while no backup ran, so the server's backup service does not take
	// it up; asking again replaces it.
	RequestStuck bool       `json:"request_stuck"`
	CheckedAt    *time.Time `json:"checked_at"`
	CheckError   string     `json:"check_error"`
	CreatedBy    string     `json:"created_by"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// BackupStatus is everything the backup page shows.
type BackupStatus struct {
	// Scheduled: the root-side worker is set up, so schedules and "back up
	// now" work (false when the panel was not installed with install.sh).
	Scheduled bool `json:"scheduled"`
	// CanConnect: targets can be added and tested here.
	CanConnect bool `json:"can_connect"`
	// RecoveryKeySet: a recovery key is in use (a target was set up with
	// it, or it was confirmed). One made by a first try that failed does
	// not count.
	RecoveryKeySet bool `json:"recovery_key_set"`
	// RecoveryKeyUnconfirmed: targets use the recovery key, but no admin
	// confirmed yet that it is kept safe; RecoveryKey still hands it out.
	RecoveryKeyUnconfirmed bool           `json:"recovery_key_unconfirmed"`
	Targets                []BackupTarget `json:"targets"`
}

// BackupTargetAdded is a new target. RecoveryKey is set while no admin
// confirmed the recovery key (ConfirmRecoveryKey): keep it somewhere other
// than the server, then confirm; after that it is never shown again.
type BackupTargetAdded struct {
	Target      BackupTarget `json:"target"`
	RecoveryKey string       `json:"recovery_key,omitempty"`
}

// BackupTestResult is the result of testing a target's connection. State
// is "empty" (nothing set up there), "ours" (set up, and this server's
// recovery key opens it) or "other" (set up with another recovery key).
type BackupTestResult struct {
	OK    bool   `json:"ok"`
	State string `json:"state,omitempty"`
	Error string `json:"error,omitempty"`
}

// BackupSnapshot is one backup on a target.
type BackupSnapshot struct {
	ID    string    `json:"id"`
	Time  time.Time `json:"time"`
	Host  string    `json:"host"`
	Parts []string  `json:"parts"`
	Files int64     `json:"files"`
	Bytes int64     `json:"bytes"`
	// Error: the backup's list of files could not be read.
	Error string `json:"error,omitempty"`
	// Code is the worker.Code* of Error, from BackupTargets; the panel
	// replaces Error with words for people.
	Code string `json:"-"`
}

// ---- permissions and plumbing ----

// needBackups: only admins see or change backups.
func (s *Service) needBackups(a Actor) error {
	if err := needAdmin(a); err != nil {
		return err
	}
	if s.secrets == nil {
		return errorf(Internal, "backups need the server's secret key")
	}
	return nil
}

func (s *Service) needBackupTargets() (BackupTargets, error) {
	if s.backups.cfg.Targets == nil {
		return nil, errorf(Conflict, "backup targets cannot be set up on this server")
	}
	return s.backups.cfg.Targets, nil
}

// backupCredentials are the secret settings, sealed together.
type backupCredentials struct {
	SecretAccessKey      string `json:"secret_access_key,omitempty"`
	Password             string `json:"password,omitempty"`
	PrivateKey           string `json:"private_key,omitempty"`
	PrivateKeyPassphrase string `json:"private_key_passphrase,omitempty"`
}

// backupConfigOf builds and checks a target's settings; secrets left empty
// come from old (nil: none) when the type stays.
func backupConfigOf(in BackupTargetSettings, old *target.Config) (target.Config, error) {
	c := target.Config{
		Kind: target.Kind(strings.TrimSpace(in.Type)), Endpoint: strings.TrimSpace(in.Endpoint),
		Region: strings.TrimSpace(in.Region), Bucket: strings.TrimSpace(in.Bucket), Prefix: strings.TrimSpace(in.Prefix),
		PathStyle: in.PathStyle, AccessKeyID: strings.TrimSpace(in.AccessKeyID), SecretAccessKey: in.SecretAccessKey,
		Addr: strings.TrimSpace(in.Addr), User: strings.TrimSpace(in.User), Password: in.Password,
		PrivateKey: in.PrivateKey, PrivateKeyPassphrase: in.PrivateKeyPassphrase, Root: strings.TrimSpace(in.Root),
	}
	for _, k := range in.HostKeys {
		if k = strings.TrimSpace(k); k != "" {
			c.HostKeys = append(c.HostKeys, k)
		}
	}
	if old != nil && old.Kind == c.Kind {
		if c.SecretAccessKey == "" {
			c.SecretAccessKey = old.SecretAccessKey
		}
		if c.Password == "" && c.PrivateKey == "" {
			c.Password, c.PrivateKey = old.Password, old.PrivateKey
			if c.PrivateKeyPassphrase == "" {
				c.PrivateKeyPassphrase = old.PrivateKeyPassphrase
			}
		}
	}
	switch c.Kind {
	case target.S3:
		c.Addr, c.User, c.Password, c.PrivateKey, c.PrivateKeyPassphrase, c.HostKeys, c.Root = "", "", "", "", "", nil, ""
	case target.SFTP:
		c.Endpoint, c.Region, c.Bucket, c.Prefix, c.PathStyle, c.AccessKeyID, c.SecretAccessKey = "", "", "", "", false, "", ""
	case target.Local:
		return target.Config{}, errorf(Invalid, "backups to a folder on this server can only be set up on the server itself; choose cloud storage or another server")
	case "":
		return target.Config{}, errorf(Invalid, "choose where the backups go")
	default:
		return target.Config{}, errorf(Invalid, "choose cloud storage or another server for the backups")
	}
	for _, v := range []string{c.Endpoint, c.Region, c.Bucket, c.Prefix, c.AccessKeyID, c.SecretAccessKey, c.Addr,
		c.User, c.Password, c.PrivateKeyPassphrase, c.Root} {
		if len(v) > maxBackupSetting {
			return target.Config{}, errorf(Invalid, "a setting is too long")
		}
	}
	if len(c.PrivateKey) > maxBackupKey {
		return target.Config{}, errorf(Invalid, "the private key is too long")
	}
	if len(c.HostKeys) > maxBackupHostKeys {
		return target.Config{}, errorf(Invalid, "at most %d server fingerprints", maxBackupHostKeys)
	}
	for _, k := range c.HostKeys {
		if len(k) > maxBackupSetting {
			return target.Config{}, errorf(Invalid, "a server fingerprint is too long")
		}
	}
	if err := c.Validate(); err != nil {
		return target.Config{}, errorf(Invalid, "%s", backupSettingsProblem(err))
	}
	return c, nil
}

// backupSettingsProblems words the problems target.Config.Validate finds
// for people, after the fields of the panel's form; its own text names
// settings of the command line. TestBackupSettingsProblems makes every
// problem it can find appear here.
var backupSettingsProblems = map[string]string{
	"region is missing": "enter the region",
	"bucket is missing": "enter the bucket",
	"region may only hold lower-case letters, digits and '-' (such as fsn1 or eu-central-1)": "the region may only contain lower-case letters, digits and '-', such as fsn1 or eu-central-1",
	"access_key_id and secret_access_key are required":                                       "enter the access key and the secret key",
	"prefix is not a valid name (letters, digits, '-', '_', '.', '/')":                       "the folder in the bucket may only contain letters, digits, '-', '_', '.' and '/'",
	"endpoint must be a base URL such as https://fsn1.your-objectstorage.com":                "the storage address must be a web address such as https://fsn1.your-objectstorage.com, without a path",
	"endpoint must use https (http only on a loopback address, for testing)":                 "the storage address must start with https://",
	"endpoint must use https":                  "the storage address must start with https://",
	"addr is missing":                          "enter the server",
	"user is missing":                          "enter the user name",
	"password or private_key_file is required": "enter a password or a private key",
	"host_keys is required: the server's public key (see ssh-keyscan)": "enter the server fingerprint, so the panel knows it talks to the right server",
	"addr must be host or host:port":                                   "the server must be a host name or address, optionally with a port",
	"root is not a valid directory name":                               "the folder is not a valid folder name",
}

// backupSettingsProblem is what people are told about invalid settings.
func backupSettingsProblem(err error) string {
	if msg, ok := backupSettingsProblems[strings.TrimPrefix(err.Error(), "backup target: ")]; ok {
		return msg
	}
	slog.Warn("backup target settings refused", "err", err)
	return "the settings are not complete or not valid; check each field"
}

// splitBackupConfig returns the settings without secrets (JSON) and the
// sealed secrets.
func (s *Service) splitBackupConfig(c target.Config) (string, []byte, error) {
	pub := c
	pub.SecretAccessKey, pub.Password, pub.PrivateKey, pub.PrivateKeyPassphrase = "", "", "", ""
	pj, err := json.Marshal(pub)
	if err != nil {
		return "", nil, err
	}
	cj, err := json.Marshal(backupCredentials{SecretAccessKey: c.SecretAccessKey, Password: c.Password,
		PrivateKey: c.PrivateKey, PrivateKeyPassphrase: c.PrivateKeyPassphrase})
	if err != nil {
		return "", nil, err
	}
	defer clear(cj)
	return string(pj), s.secrets.Seal(cj, backupCredentialsPurpose), nil
}

// backupConfig puts a stored target's settings and secrets together.
func (s *Service) backupConfig(t store.BackupTarget) (target.Config, error) {
	var c target.Config
	dec := json.NewDecoder(strings.NewReader(t.Settings))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return target.Config{}, fmt.Errorf("backup target %s: stored settings: %w", t.ID, err)
	}
	plain, err := s.secrets.Open(t.Credentials, backupCredentialsPurpose)
	if err != nil {
		return target.Config{}, fmt.Errorf("backup target %s: the credentials do not open (the server's secret key changed?)", t.ID)
	}
	defer clear(plain)
	var cr backupCredentials
	if err := json.Unmarshal(plain, &cr); err != nil {
		return target.Config{}, fmt.Errorf("backup target %s: stored credentials: %w", t.ID, err)
	}
	c.SecretAccessKey, c.Password, c.PrivateKey, c.PrivateKeyPassphrase = cr.SecretAccessKey, cr.Password, cr.PrivateKey, cr.PrivateKeyPassphrase
	return c, nil
}

// backupRecoveryKey returns the recovery key and whether it was shown;
// with create, it makes and stores one if there is none.
func (s *Service) backupRecoveryKey(ctx context.Context, create bool) (backuprepo.RecoveryKey, bool, error) {
	sealed, shown, err := s.store.BackupKey(ctx)
	if errors.Is(err, store.ErrNotFound) && create {
		k := backuprepo.NewRecoveryKey()
		plain := []byte(k.Reveal())
		defer clear(plain)
		if err := s.store.PutBackupKey(ctx, s.secrets.Seal(plain, backupKeyPurpose)); err != nil {
			return backuprepo.RecoveryKey{}, false, err
		}
		return k, false, nil
	}
	if err != nil {
		return backuprepo.RecoveryKey{}, false, err
	}
	plain, err := s.secrets.Open(sealed, backupKeyPurpose)
	if err != nil {
		return backuprepo.RecoveryKey{}, false, errors.New("the recovery key does not open (the server's secret key changed?)")
	}
	defer clear(plain)
	k, err := backuprepo.ParseRecoveryKey(string(plain))
	if err != nil {
		return backuprepo.RecoveryKey{}, false, errors.New("the stored recovery key is damaged")
	}
	return k, shown, nil
}

// backupName checks a target's name.
func backupName(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", errorf(Invalid, "give the target a name")
	case !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxBackupName:
		return "", errorf(Invalid, "the name is too long (at most %d characters)", maxBackupName)
	case strings.IndexFunc(name, unicode.IsControl) >= 0:
		return "", errorf(Invalid, "the name must not contain control characters")
	}
	return name, nil
}

func backupSchedule(in BackupSchedule) (BackupSchedule, error) {
	times, err := worker.ParseTimes(strings.Join(in.Times, " "))
	if err != nil {
		return BackupSchedule{}, errorf(Invalid, "%s", err)
	}
	if in.AlertAfterDays < 0 || in.AlertAfterDays > backupMaxAlertDays {
		return BackupSchedule{}, errorf(Invalid, "the days without a backup before the admins are told must be between 0 (never) and %d", backupMaxAlertDays)
	}
	return BackupSchedule{Times: times, AlertAfterDays: in.AlertAfterDays}, nil
}

// scrubBackupError makes text from a target safe to keep and show: no
// secrets of c or the recovery key, no control characters, not too long.
func scrubBackupError(text string, c target.Config, key string) string {
	return worker.Scrub(text, c, key)
}

// backupFailure turns an error of BackupTargets into one for people: a
// plain description of the problem (targetProblem). The error text itself
// is technical (addresses, library messages) and only goes to the server
// log, without the target's secrets.
func backupFailure(err error, c target.Config, key string) *Error {
	code := worker.CodeOf(err)
	if code == "" && errors.Is(err, context.DeadlineExceeded) {
		code = worker.CodeTimeout
	}
	logTargetError("could not use a backup target", code, err.Error(), c, key)
	kind, msg := targetProblem(code)
	return &Error{Kind: kind, Msg: msg, Code: "backup_target"}
}

// logTargetError writes the technical text of a problem with a target to
// the server log, without the target's secrets.
func logTargetError(what, code, text string, c target.Config, key string, args ...any) {
	slog.Warn(what, append([]any{"target", c.String(), "code", code, "err", scrubBackupError(text, c, key)}, args...)...)
}

// backupRunMessage is what people are told about a run: nothing for a run
// without problems, else targetProblem of its code.
// A problem without a code (backupUnknownCode) is not blamed on the target.
func backupRunMessage(code, cause string) string {
	switch code {
	case "":
		return ""
	case backupUnknownCode:
		return "the backup failed; the server log has the details"
	case worker.CodePruneFailed:
		if _, known := targetProblems[cause]; !known {
			return "the backup worked, but old backups could not be removed; the server log has the details"
		}
		_, msg := targetProblem(cause)
		return "the backup worked, but old backups could not be removed: " + msg
	}
	_, msg := targetProblem(code)
	return msg
}

// backupUnknownCode marks a run whose problem came without a code.
const backupUnknownCode = "unknown"

// ---- views ----

func backupRunView(r *store.BackupRun) *BackupRun {
	if r == nil {
		return nil
	}
	parts := slices.Clone(r.Parts)
	if parts == nil {
		parts = []BackupRunPart{}
	}
	return &BackupRun{ID: r.ID, Trigger: r.Trigger, Status: r.Status, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
		SnapshotID: r.SnapshotID, Files: r.Files, Bytes: r.Bytes, NewBytes: r.NewBytes, Uploaded: r.Uploaded,
		Pruned: r.Pruned, Error: r.Error, Skipped: r.Skipped, SkippedFirst: skippedView(r),
		Parts: parts, ExcludedSites: r.ExcludedSites, ExcludedMailboxes: r.ExcludedMailboxes}
}

// targetParts are the parts of a stored target: every part for one from
// before parts could be chosen.
func targetParts(t store.BackupTarget) []string {
	p, err := worker.NormalizeParts(t.Parts)
	if err != nil {
		// Not written by the panel; back up everything rather than less.
		return slices.Clone(worker.AllParts)
	}
	return p
}

// backupParts checks a choice of parts.
func backupParts(in []string) ([]string, error) {
	p, err := worker.NormalizeParts(in)
	if err != nil {
		return nil, errorf(Invalid, "%s", err)
	}
	return p, nil
}

func skippedView(r *store.BackupRun) []BackupSkipped {
	out := []BackupSkipped{}
	for i, p := range r.SkippedPaths {
		e := BackupSkipped{Path: p}
		if i < len(r.SkippedReasons) {
			e.Reason = r.SkippedReasons[i]
		}
		out = append(out, e)
	}
	return out
}

// backupWorkerState is what the worker's files say right now.
type backupWorkerState struct {
	status    worker.Status
	requested string // target of a waiting "back up now"
	// stuck: the request waited longer than backupRequestStale while no
	// backup ran, so the worker does not pick it up; a new one replaces it.
	stuck bool
}

func (b *backups) readState(now time.Time) backupWorkerState {
	var st backupWorkerState
	if b.cfg.Dir == "" {
		return st
	}
	// The request is read and its age taken from the same open file: the
	// worker may take it away at any moment, and a time from another file
	// (or none) must not count as a stuck request.
	var requestedAt time.Time
	if f, err := os.Open(b.path(worker.RequestFile)); err == nil {
		data, rerr := io.ReadAll(io.LimitReader(f, worker.MaxRequestSize+1))
		fi, serr := f.Stat()
		f.Close()
		if rerr == nil {
			if _, t, err := worker.ParseRequest(data); err == nil {
				st.requested = t
				if serr == nil {
					requestedAt = fi.ModTime()
				}
			}
		}
	}
	st.status = b.readStatus(now)
	// A request waits while another backup runs; without one, the worker
	// takes it within seconds.
	st.stuck = st.requested != "" && !requestedAt.IsZero() && st.status.Running == nil && now.Sub(requestedAt) > backupRequestStale
	return st
}

func (b *backups) readStatus(now time.Time) worker.Status {
	f, err := os.Open(b.path(worker.StatusFile))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("could not read the backup status", "err", err)
		}
		return worker.Status{}
	}
	defer f.Close()
	status, err := worker.ParseStatus(f)
	if err != nil {
		slog.Warn("could not read the backup status", "err", err)
		return worker.Status{}
	}
	if r := status.Running; r != nil && now.Sub(r.StartedAt) > backupRunningStale {
		status.Running = nil
	}
	return status
}

func (s *Service) backupTargetView(t store.BackupTarget, last, lastOK *store.BackupRun, ws backupWorkerState, now time.Time) BackupTarget {
	v := BackupTarget{ID: t.ID, Name: t.Name, Type: t.Kind, RepositoryID: t.RepositoryID,
		Schedule:  BackupSchedule{Times: strings.Fields(t.Schedule), AlertAfterDays: t.AlertDays},
		Retention: BackupRetention{Last: t.KeepLast, Daily: t.KeepDaily, Weekly: t.KeepWeekly, Monthly: t.KeepMonthly},
		Parts:     targetParts(t),
		LastRun:   backupRunView(last), LastSuccess: backupRunView(lastOK), CheckedAt: t.CheckedAt, CheckError: t.CheckError,
		CreatedBy: t.CreatedBy, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, CredentialsSet: []string{}}
	if v.Schedule.Times == nil {
		v.Schedule.Times = []string{}
	}
	var c target.Config
	if json.Unmarshal([]byte(t.Settings), &c) == nil {
		v.Description = c.String()
		v.Settings = BackupTargetSettings{Type: string(c.Kind), Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket,
			Prefix: c.Prefix, PathStyle: c.PathStyle, AccessKeyID: c.AccessKeyID, Addr: c.Addr, User: c.User,
			HostKeys: c.HostKeys, Root: c.Root}
	}
	if full, err := s.backupConfig(t); err == nil {
		for _, f := range []struct {
			name string
			set  bool
		}{{"secret_access_key", full.SecretAccessKey != ""}, {"password", full.Password != ""},
			{"private_key", full.PrivateKey != ""}, {"private_key_passphrase", full.PrivateKeyPassphrase != ""}} {
			if f.set {
				v.CredentialsSet = append(v.CredentialsSet, f.name)
			}
		}
	}
	if s.backups.supported() {
		if next := worker.NextSlot(v.Schedule.Times, now); !next.IsZero() {
			v.NextRun = &next
		}
	}
	if r := ws.status.Running; r != nil && r.Target == t.ID {
		v.Running = &BackupRunning{Trigger: r.Trigger, StartedAt: r.StartedAt}
		if r.Progress != nil {
			p := *r.Progress
			p.Done = slices.Clone(p.Done)
			v.Running.Progress = &p
		}
		if lastOK != nil {
			n := lastOK.Files
			v.Running.ExpectedFiles = &n
		}
	}
	v.Requested = ws.requested == t.ID
	v.RequestStuck = v.Requested && ws.stuck
	v.Overdue = backupOverdue(t, lastOK, now)
	return v
}

// backupOverdue: no backup worked for longer than the target's alert days.
func backupOverdue(t store.BackupTarget, lastOK *store.BackupRun, now time.Time) bool {
	if t.AlertDays <= 0 {
		return false
	}
	since := t.CreatedAt
	if lastOK != nil {
		since = lastOK.FinishedAt
	}
	return now.Sub(since) > time.Duration(t.AlertDays)*24*time.Hour
}

func (s *Service) backupTargetByID(ctx context.Context, id string) (store.BackupTarget, error) {
	t, err := s.store.BackupTarget(ctx, id)
	if err != nil {
		return store.BackupTarget{}, storeError(err)
	}
	return t, nil
}

func (s *Service) oneBackupTargetView(ctx context.Context, t store.BackupTarget) (BackupTarget, error) {
	last, lastOK, err := s.store.LastBackupRuns(ctx, []string{t.ID})
	if err != nil {
		return BackupTarget{}, storeError(err)
	}
	now := s.now()
	return s.backupTargetView(t, last[t.ID], lastOK[t.ID], s.backups.readState(now), now), nil
}

// ---- operations ----

// BackupStatus returns the targets with their schedule, retention, last
// runs and what runs now.
func (s *Service) BackupStatus(ctx context.Context, a Actor) (BackupStatus, error) {
	if err := s.needBackups(a); err != nil {
		return BackupStatus{}, err
	}
	s.takeBackupResults(ctx)
	list, err := s.store.BackupTargets(ctx)
	if err != nil {
		return BackupStatus{}, storeError(err)
	}
	ids := make([]string, 0, len(list))
	for _, t := range list {
		ids = append(ids, t.ID)
	}
	last, lastOK, err := s.store.LastBackupRuns(ctx, ids)
	if err != nil {
		return BackupStatus{}, storeError(err)
	}
	_, confirmed, kerr := s.store.BackupKey(ctx)
	if kerr != nil && !errors.Is(kerr, store.ErrNotFound) {
		return BackupStatus{}, storeError(kerr)
	}
	now := s.now()
	ws := s.backups.readState(now)
	inUse := kerr == nil && (confirmed || len(list) > 0)
	out := BackupStatus{Scheduled: s.backups.supported(), CanConnect: s.backups.cfg.Targets != nil,
		RecoveryKeySet: inUse, RecoveryKeyUnconfirmed: inUse && !confirmed, Targets: []BackupTarget{}}
	for _, t := range list {
		out.Targets = append(out.Targets, s.backupTargetView(t, last[t.ID], lastOK[t.ID], ws, now))
	}
	return out, nil
}

// BackupTarget returns one target.
func (s *Service) BackupTarget(ctx context.Context, a Actor, id string) (BackupTarget, error) {
	if err := s.needBackups(a); err != nil {
		return BackupTarget{}, err
	}
	t, err := s.backupTargetByID(ctx, id)
	if err != nil {
		return BackupTarget{}, err
	}
	return s.oneBackupTargetView(ctx, t)
}

// TestBackupSettings checks settings before a target is added: it writes,
// reads and deletes a small object there and tells whether backups are
// there already. A failed connection is a result, not an error.
func (s *Service) TestBackupSettings(ctx context.Context, a Actor, in BackupTargetSettings) (BackupTestResult, error) {
	if err := s.needBackups(a); err != nil {
		return BackupTestResult{}, err
	}
	targets, err := s.needBackupTargets()
	if err != nil {
		return BackupTestResult{}, err
	}
	c, err := backupConfigOf(in, nil)
	if err != nil {
		return BackupTestResult{}, err
	}
	key := ""
	if k, _, err := s.backupRecoveryKey(ctx, false); err == nil {
		key = k.Reveal()
	} else if !errors.Is(err, store.ErrNotFound) {
		return BackupTestResult{}, newError(Internal, err)
	}
	return s.testBackup(ctx, targets, c, key), nil
}

func (s *Service) testBackup(ctx context.Context, targets BackupTargets, c target.Config, key string) BackupTestResult {
	ctx, cancel := context.WithTimeout(ctx, backupTimeout)
	defer cancel()
	res, err := targets.Test(ctx, c, key)
	if err != nil {
		return BackupTestResult{Error: backupFailure(err, c, key).Msg}
	}
	out := BackupTestResult{OK: true, State: "empty"}
	if res.SetUp {
		out.State = "other"
		if res.Opens {
			out.State = "ours"
		}
	}
	return out
}

// TestBackupTarget tests a stored target's connection and remembers the
// result. A target that no longer holds its backups fails the test.
func (s *Service) TestBackupTarget(ctx context.Context, a Actor, id string) (BackupTestResult, error) {
	if err := s.needBackups(a); err != nil {
		return BackupTestResult{}, err
	}
	targets, err := s.needBackupTargets()
	if err != nil {
		return BackupTestResult{}, err
	}
	t, err := s.backupTargetByID(ctx, id)
	if err != nil {
		return BackupTestResult{}, err
	}
	c, err := s.backupConfig(t)
	if err != nil {
		return BackupTestResult{}, newError(Internal, err)
	}
	k, _, err := s.backupRecoveryKey(ctx, false)
	if err != nil {
		return BackupTestResult{}, newError(Internal, err)
	}
	res := s.testBackup(ctx, targets, c, k.Reveal())
	if res.OK && res.State != "ours" {
		res = BackupTestResult{State: res.State, Error: "the connection works, but this target's backups are not there"}
	}
	now := s.now()
	if _, err := s.store.UpdateBackupTarget(ctx, id, func(t *store.BackupTarget) error {
		t.CheckedAt, t.CheckError = &now, res.Error
		return nil
	}); err != nil {
		return BackupTestResult{}, storeError(err)
	}
	return res, nil
}

// AddBackupTarget sets an empty target up and adds it. The first target
// makes the recovery key, which comes back in the result until an admin
// confirms it is kept safe (ConfirmRecoveryKey). Once the target is added,
// it answers no error, so the key is never lost in a failed answer. A
// target that holds backups made with this server's recovery key (one that
// was removed and is added again) is taken as it is.
func (s *Service) AddBackupTarget(ctx context.Context, a Actor, in BackupTargetInput) (BackupTargetAdded, error) {
	if err := s.needBackups(a); err != nil {
		return BackupTargetAdded{}, err
	}
	targets, err := s.needBackupTargets()
	if err != nil {
		return BackupTargetAdded{}, err
	}
	name, err := backupName(in.Name)
	if err != nil {
		return BackupTargetAdded{}, err
	}
	c, err := backupConfigOf(in.Settings, nil)
	if err != nil {
		return BackupTargetAdded{}, err
	}
	sched := BackupSchedule{Times: []string{backupDefaultTime}, AlertAfterDays: backupDefaultAlertDays}
	if in.Schedule != nil {
		if sched, err = backupSchedule(*in.Schedule); err != nil {
			return BackupTargetAdded{}, err
		}
	}
	ret := worker.DefaultRetention
	if in.Retention != nil {
		if err := in.Retention.Validate(); err != nil {
			return BackupTargetAdded{}, errorf(Invalid, "%s", err)
		}
		ret = *in.Retention
	}
	parts, err := backupParts(in.Parts)
	if err != nil {
		return BackupTargetAdded{}, err
	}

	b := s.backups
	b.mu.Lock()
	defer b.mu.Unlock()
	if n, err := s.store.BackupTargets(ctx); err != nil {
		return BackupTargetAdded{}, storeError(err)
	} else if len(n) >= worker.MaxTargets {
		return BackupTargetAdded{}, errorf(Conflict, "at most %d backup targets", worker.MaxTargets)
	}
	k, shown, err := s.backupRecoveryKey(ctx, true)
	if err != nil {
		return BackupTargetAdded{}, newError(Internal, err)
	}
	key := k.Reveal()
	// Measured with ids as long as the ones the target gets, before the
	// place is set up.
	if err := s.backupJobFits(ctx, func(j *worker.Job) {
		j.Key = key
		j.Targets = append(j.Targets, jobTarget(store.BackupTarget{ID: strings.Repeat("0", 26), Name: name,
			RepositoryID: strings.Repeat("0", 32), Schedule: strings.Join(sched.Times, " "), KeepLast: ret.Last,
			KeepDaily: ret.Daily, KeepWeekly: ret.Weekly, KeepMonthly: ret.Monthly, Parts: parts}, c))
	}); err != nil {
		return BackupTargetAdded{}, err
	}
	ictx, cancel := context.WithTimeout(ctx, backupTimeout)
	defer cancel()
	repoID, err := targets.Init(ictx, c, key)
	adopted := false
	if worker.CodeOf(err) == worker.CodeExists {
		res, terr := targets.Test(ictx, c, key)
		if terr != nil {
			return BackupTargetAdded{}, backupFailure(terr, c, key)
		}
		if !res.Opens {
			return BackupTargetAdded{}, errorf(Conflict, "this place holds backups made with another recovery key; choose an empty place (another bucket or folder)")
		}
		repoID, err, adopted = res.RepositoryID, nil, true
	}
	if err != nil {
		return BackupTargetAdded{}, backupFailure(err, c, key)
	}
	pub, sealed, err := s.splitBackupConfig(c)
	if err != nil {
		return BackupTargetAdded{}, newError(Internal, err)
	}
	now := s.now()
	t, err := s.store.AddBackupTarget(ctx, store.BackupTarget{Name: name, Kind: string(c.Kind), Settings: pub, Credentials: sealed,
		RepositoryID: repoID, Schedule: strings.Join(sched.Times, " "), KeepLast: ret.Last, KeepDaily: ret.Daily,
		KeepWeekly: ret.Weekly, KeepMonthly: ret.Monthly, AlertDays: sched.AlertAfterDays, CheckedAt: &now, Parts: parts}, a.UserID)
	if err != nil {
		return BackupTargetAdded{}, storeError(err)
	}
	out := BackupTargetAdded{}
	// Only a password sign-in gets the key here, like from RecoveryKey: an
	// access token could otherwise read it by adding a target. An admin
	// sees it at the next password sign-in instead.
	if !shown && a.Via == ViaSession {
		out.RecoveryKey = key
	}
	detail := c.String() + "; backs up " + strings.Join(parts, ", ")
	if adopted {
		detail += ", with the backups already there"
	}
	if !shown && out.RecoveryKey == "" {
		detail += "; the recovery key is shown at an administrator's next password sign-in"
	}
	if out.RecoveryKey != "" {
		detail += "; the recovery key was handed out and waits to be confirmed as kept safe"
	}
	s.record(ctx, a, "backup.target_add", name, detail)
	s.writeBackupJobLocked(ctx)
	if out.Target, err = s.oneBackupTargetView(ctx, t); err != nil {
		// The target is added and the key may be in the answer: show it
		// without its last runs rather than fail.
		slog.Warn("could not read the new backup target's runs", "target", t.ID, "err", err)
		now := s.now()
		out.Target = s.backupTargetView(t, nil, nil, s.backups.readState(now), now)
	}
	return out, nil
}

// RecoveryKey hands out the recovery key while no admin confirmed that it
// is kept safe; after that, or for anyone but an admin, it is not found.
// Only a password sign-in gets it, not an access token, and every time it
// is handed out the activity log says so (never the key).
func (s *Service) RecoveryKey(ctx context.Context, a Actor) (string, error) {
	if err := s.needRecoveryKey(a); err != nil {
		return "", err
	}
	if err := needSession(a, "showing the recovery key"); err != nil {
		return "", err
	}
	k, confirmed, err := s.backupRecoveryKey(ctx, false)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", errorf(NotFound, "no recovery key was made yet")
	case err != nil:
		return "", newError(Internal, err)
	case confirmed:
		return "", errorf(NotFound, "the recovery key was confirmed as kept safe and is not shown again")
	}
	s.record(ctx, a, "backup.recovery_key_shown", "recovery key", "shown; nobody confirmed yet that it is kept safe")
	return k.Reveal(), nil
}

// ConfirmRecoveryKey records that an admin keeps the recovery key safe;
// from then on it is never handed out again. Confirming again changes
// nothing.
func (s *Service) ConfirmRecoveryKey(ctx context.Context, a Actor) error {
	if err := s.needRecoveryKey(a); err != nil {
		return err
	}
	// Whoever cannot see the key may not declare it kept safe: after that it
	// is never shown again.
	if err := needSession(a, "confirming the recovery key"); err != nil {
		return err
	}
	b := s.backups
	b.mu.Lock()
	defer b.mu.Unlock()
	_, confirmed, err := s.store.BackupKey(ctx)
	if err != nil {
		return storeError(err)
	}
	if confirmed {
		return nil
	}
	if err := s.store.MarkBackupKeyShown(ctx); err != nil {
		return storeError(err)
	}
	s.record(ctx, a, "backup.recovery_key_confirmed", "recovery key", "confirmed as kept safe; it is not shown again")
	return nil
}

// needRecoveryKey: the recovery key is for admins only; anyone else is
// told there is none.
func (s *Service) needRecoveryKey(a Actor) error {
	err := s.needBackups(a)
	var e *Error
	if errors.As(err, &e) && e.Kind == Forbidden {
		return errorf(NotFound, "no recovery key to show")
	}
	return err
}

// UpdateBackupTarget renames a target or changes its settings (new
// credentials, another address). New settings must still lead to this
// target's backups.
func (s *Service) UpdateBackupTarget(ctx context.Context, a Actor, id string, ch BackupTargetChange) (BackupTarget, error) {
	if err := s.needBackups(a); err != nil {
		return BackupTarget{}, err
	}
	b := s.backups
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := s.backupTargetByID(ctx, id)
	if err != nil {
		return BackupTarget{}, err
	}
	name := t.Name
	if ch.Name != nil {
		if name, err = backupName(*ch.Name); err != nil {
			return BackupTarget{}, err
		}
	}
	oldParts, parts := targetParts(t), targetParts(t)
	if ch.Parts != nil {
		if parts, err = backupParts(*ch.Parts); err != nil {
			return BackupTarget{}, err
		}
	}
	var newCfg *target.Config
	if ch.Settings != nil {
		targets, err := s.needBackupTargets()
		if err != nil {
			return BackupTarget{}, err
		}
		old, err := s.backupConfig(t)
		if err != nil {
			return BackupTarget{}, newError(Internal, err)
		}
		c, err := backupConfigOf(*ch.Settings, &old)
		if err != nil {
			return BackupTarget{}, err
		}
		k, _, err := s.backupRecoveryKey(ctx, false)
		if err != nil {
			return BackupTarget{}, newError(Internal, err)
		}
		tctx, cancel := context.WithTimeout(ctx, backupTimeout)
		res, err := targets.Test(tctx, c, k.Reveal())
		cancel()
		if err != nil {
			return BackupTarget{}, backupFailure(err, c, k.Reveal())
		}
		if !res.Opens || res.RepositoryID != t.RepositoryID {
			return BackupTarget{}, errorf(Conflict, "the connection works, but these settings do not lead to this target's backups")
		}
		newCfg = &c
	}
	var pub string
	var sealed []byte
	if newCfg != nil {
		if pub, sealed, err = s.splitBackupConfig(*newCfg); err != nil {
			return BackupTarget{}, newError(Internal, err)
		}
	}
	if err := s.backupJobFits(ctx, changeJobTarget(id, func(jt *worker.JobTarget) {
		jt.Name, jt.Parts = name, parts
		if newCfg != nil {
			jt.Target = *newCfg
		}
	})); err != nil {
		return BackupTarget{}, err
	}
	now := s.now()
	t, err = s.store.UpdateBackupTarget(ctx, id, func(row *store.BackupTarget) error {
		row.Name, row.Parts = name, parts
		if newCfg != nil {
			row.Kind, row.Settings, row.Credentials = string(newCfg.Kind), pub, sealed
			row.CheckedAt, row.CheckError = &now, ""
		}
		return nil
	})
	if err != nil {
		return BackupTarget{}, storeError(err)
	}
	var changes []string
	if ch.Name != nil {
		changes = append(changes, "name "+name)
	}
	if newCfg != nil {
		changes = append(changes, "settings: "+newCfg.String())
	}
	if !slices.Equal(oldParts, parts) {
		changes = append(changes, "backs up "+strings.Join(parts, ", "))
	}
	if len(changes) > 0 {
		s.record(ctx, a, "backup.target_update", name, strings.Join(changes, "; "))
	}
	s.writeBackupJobLocked(ctx)
	return s.oneBackupTargetView(ctx, t)
}

// SetBackupSchedule sets when a target is backed up and when the admins
// hear that no backup worked.
func (s *Service) SetBackupSchedule(ctx context.Context, a Actor, id string, in BackupSchedule) (BackupTarget, error) {
	if err := s.needBackups(a); err != nil {
		return BackupTarget{}, err
	}
	sched, err := backupSchedule(in)
	if err != nil {
		return BackupTarget{}, err
	}
	b := s.backups
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.backupJobFits(ctx, changeJobTarget(id, func(jt *worker.JobTarget) { jt.Times = sched.Times })); err != nil {
		return BackupTarget{}, err
	}
	t, err := s.store.UpdateBackupTarget(ctx, id, func(t *store.BackupTarget) error {
		t.Schedule, t.AlertDays = strings.Join(sched.Times, " "), sched.AlertAfterDays
		return nil
	})
	if err != nil {
		return BackupTarget{}, storeError(err)
	}
	detail := "only when asked"
	if len(sched.Times) > 0 {
		detail = "daily at " + strings.Join(sched.Times, ", ")
	}
	if sched.AlertAfterDays > 0 {
		detail += fmt.Sprintf("; mail after %d days without a backup", sched.AlertAfterDays)
	}
	s.record(ctx, a, "backup.schedule", t.Name, detail)
	s.writeBackupJobLocked(ctx)
	return s.oneBackupTargetView(ctx, t)
}

// SetBackupRetention sets which backups of a target are kept.
func (s *Service) SetBackupRetention(ctx context.Context, a Actor, id string, r BackupRetention) (BackupTarget, error) {
	if err := s.needBackups(a); err != nil {
		return BackupTarget{}, err
	}
	if err := r.Validate(); err != nil {
		return BackupTarget{}, errorf(Invalid, "%s", err)
	}
	b := s.backups
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.backupJobFits(ctx, changeJobTarget(id, func(jt *worker.JobTarget) {
		jt.Retention = worker.Retention{Last: r.Last, Daily: r.Daily, Weekly: r.Weekly, Monthly: r.Monthly}
	})); err != nil {
		return BackupTarget{}, err
	}
	t, err := s.store.UpdateBackupTarget(ctx, id, func(t *store.BackupTarget) error {
		t.KeepLast, t.KeepDaily, t.KeepWeekly, t.KeepMonthly = r.Last, r.Daily, r.Weekly, r.Monthly
		return nil
	})
	if err != nil {
		return BackupTarget{}, storeError(err)
	}
	s.record(ctx, a, "backup.retention", t.Name, fmt.Sprintf("keep the newest %d, %d daily, %d weekly, %d monthly", r.Last, r.Daily, r.Weekly, r.Monthly))
	s.writeBackupJobLocked(ctx)
	return s.oneBackupTargetView(ctx, t)
}

// RemoveBackupTarget removes a target from the panel. The backups on it
// stay there.
func (s *Service) RemoveBackupTarget(ctx context.Context, a Actor, id string) error {
	if err := s.needBackups(a); err != nil {
		return err
	}
	b := s.backups
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := s.backupTargetByID(ctx, id)
	if err != nil {
		return err
	}
	if err := s.store.DeleteBackupTarget(ctx, id); err != nil {
		return storeError(err)
	}
	s.record(ctx, a, "backup.target_remove", t.Name, "the backups on it were kept")
	s.writeBackupJobLocked(ctx)
	return nil
}

// RunBackupNow asks the worker to back up to a target now. It refuses
// while a request waits or a backup to that target runs.
func (s *Service) RunBackupNow(ctx context.Context, a Actor, id string) (BackupTarget, error) {
	if err := s.needBackups(a); err != nil {
		return BackupTarget{}, err
	}
	b := s.backups
	if !b.supported() {
		return BackupTarget{}, errorf(Conflict, "This panel was not set up with the installer, so it cannot start backups by itself. Back up from the server's command line instead (see the backup guide).")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := s.backupTargetByID(ctx, id)
	if err != nil {
		return BackupTarget{}, err
	}
	ws := b.readState(s.now())
	if ws.requested != "" && !ws.stuck {
		return BackupTarget{}, errorf(Conflict, "a backup was asked for already and has not started yet")
	}
	if r := ws.status.Running; r != nil && r.Target == id {
		return BackupTarget{}, errorf(Conflict, "a backup to this target is under way")
	}
	body, err := worker.FormatRequest(worker.NewRunID(), id)
	if err != nil {
		return BackupTarget{}, newError(Internal, err)
	}
	if err := writeFileAtomic(b.cfg.Dir, worker.RequestFile, body, 0o640); err != nil {
		return BackupTarget{}, newError(Internal, fmt.Errorf("write backup request: %w", err))
	}
	detail := ""
	if ws.stuck {
		// The server log says which one, for whoever looks into why the
		// backup service did not start.
		slog.Warn("replaced a backup request the backup service did not take up", "target", ws.requested)
		detail = "it replaces an earlier request that had not started"
	}
	s.record(ctx, a, "backup.run_request", t.Name, detail)
	return s.oneBackupTargetView(ctx, t)
}

// BackupSnapshots lists the backups on a target, newest first.
func (s *Service) BackupSnapshots(ctx context.Context, a Actor, id string) ([]BackupSnapshot, error) {
	if err := s.needBackups(a); err != nil {
		return nil, err
	}
	targets, err := s.needBackupTargets()
	if err != nil {
		return nil, err
	}
	t, err := s.backupTargetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	c, err := s.backupConfig(t)
	if err != nil {
		return nil, newError(Internal, err)
	}
	k, _, err := s.backupRecoveryKey(ctx, false)
	if err != nil {
		return nil, newError(Internal, err)
	}
	lctx, cancel := context.WithTimeout(ctx, backupListTimeout)
	defer cancel()
	list, err := targets.Snapshots(lctx, c, k.Reveal())
	if err != nil {
		return nil, backupFailure(err, c, k.Reveal())
	}
	for i := range list {
		if list[i].Error != "" {
			logTargetError("a backup on a target cannot be read", list[i].Code, list[i].Error, c, k.Reveal(), "backup", list[i].ID)
			_, msg := targetProblem(list[i].Code)
			if list[i].Code == "" {
				msg = "this backup cannot be read; the server log has the details"
			}
			list[i].Error = msg
		}
		if list[i].Parts == nil {
			list[i].Parts = []string{}
		}
	}
	slices.SortStableFunc(list, func(x, y BackupSnapshot) int { return y.Time.Compare(x.Time) })
	return list, nil
}

// BackupRuns returns the runs of a target, newest first (at most limit,
// 1 to 100; 0 means 20).
func (s *Service) BackupRuns(ctx context.Context, a Actor, id string, limit int) ([]BackupRun, error) {
	if err := s.needBackups(a); err != nil {
		return nil, err
	}
	if limit == 0 {
		limit = 20
	}
	if limit < 1 || limit > backupKeepRuns {
		return nil, errorf(Invalid, "limit must be between 1 and %d", backupKeepRuns)
	}
	if _, err := s.backupTargetByID(ctx, id); err != nil {
		return nil, err
	}
	s.takeBackupResults(ctx)
	runs, err := s.store.BackupRuns(ctx, id, limit)
	if err != nil {
		return nil, storeError(err)
	}
	out := make([]BackupRun, 0, len(runs))
	for i := range runs {
		out = append(out, *backupRunView(&runs[i]))
	}
	return out, nil
}

// ---- the worker's files ----

// writeFileAtomic replaces dir/name with data.
func writeFileAtomic(dir, name string, data []byte, mode os.FileMode) error {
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
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, name))
}

// WriteBackupJob writes the job for the worker from the stored targets. It
// runs at startup (the database may have been restored, or the job lost)
// and after every change.
func (s *Service) WriteBackupJob(ctx context.Context) error {
	s.backups.mu.Lock()
	defer s.backups.mu.Unlock()
	return s.writeBackupJob(ctx)
}

func (s *Service) writeBackupJobLocked(ctx context.Context) {
	if err := s.writeBackupJob(ctx); err != nil {
		slog.Error("could not hand the backup settings to the backup service", "err", err)
		s.record(ctx, System, "backup.job_failed", "", "the backup settings could not be handed to the backup service; scheduled backups use the previous ones")
	}
}

func (s *Service) writeBackupJob(ctx context.Context) error {
	if !s.backups.supported() || s.secrets == nil || s.store == nil {
		return nil
	}
	job, err := s.backupJob(ctx)
	if err != nil {
		return err
	}
	sealed, err := worker.SealJob(s.secrets, job)
	if err != nil {
		return err
	}
	return writeFileAtomic(s.backups.cfg.Dir, worker.JobFile, sealed, 0o600)
}

// backupJob builds the job for the worker from the stored targets and
// exclusions.
func (s *Service) backupJob(ctx context.Context) (worker.Job, error) {
	list, err := s.store.BackupTargets(ctx)
	if err != nil {
		return worker.Job{}, err
	}
	job := worker.Job{Version: worker.JobVersion, Targets: []worker.JobTarget{}}
	if job.ExcludeSites, job.ExcludeMailboxes, err = s.store.BackupExclusions(ctx); err != nil {
		return worker.Job{}, err
	}
	if len(list) > 0 {
		k, _, err := s.backupRecoveryKey(ctx, false)
		if err != nil {
			return worker.Job{}, err
		}
		job.Key = k.Reveal()
	}
	for _, t := range list {
		c, err := s.backupConfig(t)
		if err != nil {
			return worker.Job{}, err
		}
		job.Targets = append(job.Targets, jobTarget(t, c))
	}
	return job, nil
}

// jobTarget is a stored target as the job holds it, with its settings c.
func jobTarget(t store.BackupTarget, c target.Config) worker.JobTarget {
	return worker.JobTarget{ID: t.ID, Name: t.Name, Target: c, RepositoryID: t.RepositoryID,
		Times:     strings.Fields(t.Schedule),
		Retention: worker.Retention{Last: t.KeepLast, Daily: t.KeepDaily, Weekly: t.KeepWeekly, Monthly: t.KeepMonthly},
		Parts:     targetParts(t)}
}

// maxJobSize is the most the sealed job may take (a variable for tests).
var maxJobSize = worker.MaxJobSize

// backupJobFits refuses a change the backup service could not take: the
// job as it would be after change (applied to the job built from what is
// stored now) is sealed and measured against what the backup service
// reads; a change that does not make it larger always goes through.
// Called with backups.mu held and before the change is stored, so
// what is stored and what the backup service has never part. A job that
// can't be built now is not the change's doing: writeBackupJobLocked
// reports that after the change, as before.
func (s *Service) backupJobFits(ctx context.Context, change func(*worker.Job)) error {
	if !s.backups.supported() || s.secrets == nil || s.store == nil {
		return nil
	}
	job, err := s.backupJob(ctx)
	if err != nil {
		return nil
	}
	now, err := worker.SealJob(s.secrets, job)
	if err != nil {
		return nil
	}
	change(&job)
	sealed, err := worker.SealJob(s.secrets, job)
	if err != nil {
		return nil
	}
	// A job too large already (written before this check existed) must
	// still be made smaller, so only a change that makes it larger is
	// refused.
	if len(sealed) > maxJobSize && len(sealed) > len(now) {
		return errorf(Conflict, "the backup settings would grow too large for the backup service; leave fewer sites or mailboxes out of backups, or remove a backup target, first")
	}
	return nil
}

// changeJobTarget is a change to the job that changes the target with the
// id.
func changeJobTarget(id string, change func(*worker.JobTarget)) func(*worker.Job) {
	return func(j *worker.Job) {
		for i := range j.Targets {
			if j.Targets[i].ID == id {
				change(&j.Targets[i])
			}
		}
	}
}

// WatchBackups writes the job once, then takes in the worker's results
// and checks for targets without a recent backup, every so often.
func (s *Service) WatchBackups(ctx context.Context, every time.Duration) {
	if err := s.WriteBackupJob(ctx); err != nil {
		slog.Error("could not hand the backup settings to the backup service", "err", err)
	}
	for {
		s.RecordBackupResults(ctx)
		s.CheckBackupsOverdue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// RecordBackupResults takes the results the worker reported into the
// database, once each: a run, an activity entry, and for a failure a mail
// to the admins. Only WatchBackups calls it: the pages that show backups
// take results in with takeBackupResults, which leaves the mails to it.
func (s *Service) RecordBackupResults(ctx context.Context) {
	b := s.backups
	if b.cfg.Dir == "" || s.store == nil || s.secrets == nil {
		return
	}
	b.recordMu.Lock()
	s.takeBackupResultsLocked(ctx)
	b.recordMu.Unlock()
	s.sendBackupFailureMails(ctx)
}

// takeBackupResults takes the worker's results into the database without
// sending mails: a failed run is stored with MailPending, and
// RecordBackupResults sends its mail. Reading the backup pages so never
// sends mail. It goes on when the request that asked ends: the results
// are taken off the worker's file only once.
func (s *Service) takeBackupResults(ctx context.Context) {
	b := s.backups
	if b.cfg.Dir == "" || s.store == nil || s.secrets == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	b.recordMu.Lock()
	defer b.recordMu.Unlock()
	s.takeBackupResultsLocked(ctx)
}

func (s *Service) takeBackupResultsLocked(ctx context.Context) {
	b := s.backups
	ws := b.readState(s.now())
	if len(ws.status.Runs) == 0 {
		return
	}
	list, err := s.store.BackupTargets(ctx)
	if err != nil {
		slog.Warn("could not read the backup targets", "err", err)
		return
	}
	byID := map[string]store.BackupTarget{}
	for _, t := range list {
		byID[t.ID] = t
	}
	key := ""
	if k, _, err := s.backupRecoveryKey(ctx, false); err == nil {
		key = k.Reveal()
	}
	for _, r := range ws.status.Runs {
		t, ok := byID[r.Target]
		if !ok {
			continue
		}
		c, _ := s.backupConfig(t)
		code := r.Code
		if code == "" && (r.Error != "" || r.Status == worker.Failed) {
			code = backupUnknownCode
		}
		run := store.BackupRun{ID: r.ID, TargetID: r.Target, Trigger: r.Trigger, Status: r.Status, StartedAt: r.StartedAt,
			FinishedAt: r.FinishedAt, SnapshotID: scrubBackupError(r.SnapshotID, c, key), Files: r.Files, Bytes: r.Bytes,
			NewBytes: r.NewBytes, Uploaded: r.Uploaded, Pruned: r.Pruned, Error: backupRunMessage(code, r.Cause),
			Skipped: max(r.Skipped, 0), MailPending: r.Status == worker.Failed,
			ExcludedSites: r.ExcludedSites, ExcludedMailboxes: r.ExcludedMailboxes}
		for _, p := range r.Parts {
			run.Parts = append(run.Parts, BackupRunPart{Name: p.Name, Files: p.Files, Bytes: p.Bytes, NewBytes: p.NewBytes})
		}
		for i, f := range r.SkippedFirst {
			if i == worker.MaxSkippedReported {
				break
			}
			run.SkippedPaths = append(run.SkippedPaths, scrubBackupError(f.Path, c, key))
			run.SkippedReasons = append(run.SkippedReasons, scrubBackupError(f.Reason, c, key))
		}
		added, err := s.store.AddBackupRun(ctx, run, backupKeepRuns)
		if err != nil {
			slog.Warn("could not record a backup run", "err", err)
			continue
		}
		if !added {
			continue
		}
		if r.Error != "" {
			logTargetError("backup run with a problem", r.Code, r.Error, c, key, "run", r.ID, "cause", r.Cause)
		}
		s.record(ctx, System, "backup.run", t.Name, backupRunDetail(run))
	}
}

func backupRunDetail(r store.BackupRun) string {
	how := "scheduled"
	if r.Trigger == worker.TriggerManual {
		how = "asked for"
	}
	if r.Status == store.BackupFailed {
		return fmt.Sprintf("backup failed (%s): %s", how, r.Error)
	}
	d := fmt.Sprintf("backup %s (%s): %d files, %s; %s new, %s uploaded", r.SnapshotID, how, r.Files,
		byteSize(r.Bytes), byteSize(r.NewBytes), byteSize(r.Uploaded))
	if r.Pruned > 0 {
		d += fmt.Sprintf("; %d old backups removed", r.Pruned)
	}
	if r.Skipped > 0 {
		d += fmt.Sprintf("; %d files left out (they could not be read)", r.Skipped)
	}
	if len(r.Parts) > 0 {
		names := make([]string, len(r.Parts))
		for i, p := range r.Parts {
			names[i] = p.Name
		}
		d += "; parts " + strings.Join(names, ", ")
	}
	if r.ExcludedSites > 0 {
		d += fmt.Sprintf("; %d sites left out by choice", r.ExcludedSites)
	}
	if r.ExcludedMailboxes > 0 {
		d += fmt.Sprintf("; %d mailboxes left out by choice", r.ExcludedMailboxes)
	}
	if r.Error != "" {
		d += "; " + r.Error
	}
	return d
}

func byteSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// CheckBackupsOverdue mails the admins about targets without a backup
// that worked for longer than their alert days: once, and again after as
// many days if it stays so.
func (s *Service) CheckBackupsOverdue(ctx context.Context) {
	if s.store == nil {
		return
	}
	// Which targets are overdue is decided (and AlertedAt set) under
	// recordMu; the mails go out after it is released.
	type alert struct {
		name, what string
		days       int
	}
	var alerts []alert
	s.backups.recordMu.Lock()
	func() {
		defer s.backups.recordMu.Unlock()
		list, err := s.store.BackupTargets(ctx)
		if err != nil || len(list) == 0 {
			return
		}
		ids := make([]string, 0, len(list))
		for _, t := range list {
			ids = append(ids, t.ID)
		}
		_, lastOK, err := s.store.LastBackupRuns(ctx, ids)
		if err != nil {
			slog.Warn("could not read the backup runs", "err", err)
			return
		}
		now := s.now()
		for _, t := range list {
			ok := lastOK[t.ID]
			if !backupOverdue(t, ok, now) {
				continue
			}
			since := t.CreatedAt
			if ok != nil {
				since = ok.FinishedAt
			}
			gap := time.Duration(t.AlertDays) * 24 * time.Hour
			if t.AlertedAt != nil && t.AlertedAt.After(since) && now.Sub(*t.AlertedAt) < gap {
				continue
			}
			if _, err := s.store.UpdateBackupTarget(ctx, t.ID, func(row *store.BackupTarget) error {
				row.AlertedAt = &now
				return nil
			}); err != nil {
				slog.Warn("could not record a backup alert", "err", err)
				continue
			}
			what := "no backup was made yet"
			if ok != nil {
				what = "the last backup that worked was made " + ok.FinishedAt.UTC().Format("2006-01-02 15:04 UTC")
			}
			alerts = append(alerts, alert{name: t.Name, what: what, days: t.AlertDays})
		}
	}()
	for _, a := range alerts {
		detail := fmt.Sprintf("no backup worked for more than %d days (%s)", a.days, a.what)
		text := fmt.Sprintf("No backup of %s to %q worked for more than %d days: %s.\n\n"+
			"Check the target on the panel's backup page and the activity log.\n", s.backupServerName(), a.name, a.days, a.what)
		if err := s.mailAdmins(ctx, "No recent backup of "+s.backupServerName(), text); err != nil {
			detail += "; the admins could not be told by mail: " + err.Error()
		} else {
			detail += "; the admins were told by mail"
		}
		s.record(ctx, System, "backup.overdue", a.name, detail)
	}
}

// sendBackupFailureMails tells the admins about the failed runs whose mail
// is pending in the database (so a restart of the panel loses none), at
// most one mail per target every backupFailMailGap. No lock is held while
// a mail goes out. A run's mail stays pending when the panel stops before
// it went out.
func (s *Service) sendBackupFailureMails(ctx context.Context) {
	runs, err := s.store.PendingBackupMails(ctx)
	if err != nil || len(runs) == 0 {
		if err != nil {
			slog.Warn("could not read the backup runs", "err", err)
		}
		return
	}
	list, err := s.store.BackupTargets(ctx)
	if err != nil {
		slog.Warn("could not read the backup targets", "err", err)
		return
	}
	byID := map[string]store.BackupTarget{}
	for _, t := range list {
		byID[t.ID] = t
	}
	for _, r := range runs {
		if ctx.Err() != nil {
			return
		}
		if t, ok := byID[r.TargetID]; ok && s.claimFailMail(t.ID) {
			if !s.mailBackupFailure(ctx, t, r) {
				return
			}
		}
		if err := s.store.BackupMailDone(ctx, r.ID); err != nil {
			slog.Warn("could not record a backup mail", "err", err)
		}
	}
}

// claimFailMail: a failure mail for the target may go out now; it then
// counts as sent.
func (s *Service) claimFailMail(targetID string) bool {
	b := s.backups
	b.failMu.Lock()
	defer b.failMu.Unlock()
	now := s.now()
	if last, ok := b.failMailed[targetID]; ok && now.Sub(last) < backupFailMailGap {
		return false
	}
	b.failMailed[targetID] = now
	return true
}

// mailBackupFailure tells the admins about a failed run. It returns false
// only when the panel stops meanwhile: the mail then stays pending.
func (s *Service) mailBackupFailure(ctx context.Context, t store.BackupTarget, r store.BackupRun) bool {
	text := fmt.Sprintf("The backup of %s to %q that started at %s failed:\n\n    %s\n\n"+
		"The next scheduled backup tries again. The panel's backup page and activity log tell more.\n",
		s.backupServerName(), t.Name, r.StartedAt.UTC().Format("2006-01-02 15:04 UTC"), r.Error)
	if err := s.mailAdmins(ctx, "Backup of "+s.backupServerName()+" failed", text); err != nil {
		if ctx.Err() != nil {
			b := s.backups
			b.failMu.Lock()
			delete(b.failMailed, t.ID)
			b.failMu.Unlock()
			return false
		}
		s.record(ctx, System, "backup.alert_failed", t.Name, "the admins could not be told about the failed backup by mail: "+err.Error())
		return true
	}
	s.record(ctx, System, "backup.alert", t.Name, "the admins were told about the failed backup by mail")
	return true
}

func (s *Service) backupServerName() string {
	if d := s.PanelDomain(); d != "" {
		return d
	}
	return "this server"
}

// mailAdmins sends a mail to every admin with an e-mail address, from the
// address password reset mails come from (see resetSender). Its error is a
// fixed plain reason, fit for the activity log; what went wrong in detail
// (addresses, mail server answers) only goes to the server log.
func (s *Service) mailAdmins(ctx context.Context, subject, text string) error {
	from, ok := s.resetSender(ctx)
	if !ok {
		return errNoMailDomain
	}
	users, err := s.store.Users(ctx)
	if err != nil {
		slog.Warn("could not mail the admins", "subject", subject, "err", err)
		return errMailNotSent
	}
	auth, err := s.authUsers(ctx)
	if err != nil {
		slog.Warn("could not mail the admins", "subject", subject, "err", err)
		return errMailNotSent
	}
	var to []string
	for _, u := range users {
		if u.Role != store.RoleAdmin {
			continue
		}
		if e := auth[u.AuthUserID].Email; e != "" && !slices.Contains(to, e) {
			to = append(to, e)
		}
	}
	if len(to) == 0 {
		return errNoAdminMail
	}
	var errs []error
	for _, addr := range to {
		mctx, cancel := context.WithTimeout(ctx, mailTimeout)
		err := s.mail.Send(mctx, config.OutgoingMail{From: from, FromName: "ownpanel", To: addr, Subject: subject, Text: text})
		cancel()
		if err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		slog.Warn("could not mail the admins", "subject", subject, "failed", len(errs), "of", len(to), "err", errors.Join(errs...))
	}
	if len(errs) == len(to) {
		return errMailNotSent
	}
	return nil
}

// The reasons mailAdmins gives.
var (
	errNoMailDomain = errors.New("no mail domain to send from")
	errNoAdminMail  = errors.New("no admin has an e-mail address")
	errMailNotSent  = errors.New("the mail could not be sent")
)
