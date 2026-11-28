package panel

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/panzerschrank"
)

// fakeTargets stands for the child process: places (by bucket or address)
// hold a repository id and the key it was set up with.
type fakeTargets struct {
	mu     sync.Mutex
	places map[string]fakePlace
	fail   error
	calls  []string
	keys   []string
	snaps  []BackupSnapshot
	sites  fakeSiteBackups
	// For RestoreMailbox (mailrestore_test.go).
	mailboxFail error
	mailboxGate chan struct{}
	// mailboxLeave: a failing RestoreMailbox leaves a work folder behind.
	mailboxLeave bool
}

type fakePlace struct{ id, key string }

func place(c target.Config) string {
	return string(c.Kind) + ":" + c.Bucket + c.Prefix + c.Addr + c.Root
}

func (f *fakeTargets) Init(_ context.Context, c target.Config, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls, f.keys = append(f.calls, "init "+place(c)), append(f.keys, key)
	if f.fail != nil {
		return "", f.fail
	}
	if _, ok := f.places[place(c)]; ok {
		return "", &worker.TargetError{Code: worker.CodeExists, Msg: "backup: the target is already set up"}
	}
	id := worker.NewRunID()
	f.places[place(c)] = fakePlace{id: id, key: key}
	return id, nil
}

func (f *fakeTargets) Test(_ context.Context, c target.Config, key string) (BackupTest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "test "+place(c))
	if f.fail != nil {
		return BackupTest{}, f.fail
	}
	p, ok := f.places[place(c)]
	if !ok {
		return BackupTest{}, nil
	}
	if key != p.key {
		return BackupTest{SetUp: true}, nil
	}
	return BackupTest{SetUp: true, Opens: true, RepositoryID: p.id}, nil
}

func (f *fakeTargets) Snapshots(_ context.Context, c target.Config, key string) ([]BackupSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "list "+place(c))
	if f.fail != nil {
		return nil, f.fail
	}
	return f.snaps, nil
}

type backupWorld struct {
	*mailWorld
	targets *fakeTargets
	dir     string
}

// newBackupWorld: the reset world (root has an e-mail address through a
// second admin, mails go out from no-reply@rootsite.example.com) with a
// worker directory and fake targets.
func newBackupWorld(t *testing.T) *backupWorld {
	t.Helper()
	w, _ := resetWorld(t)
	ctx := context.Background()
	if _, err := w.svc.CreateUser(ctx, admin, NewUser{Name: "carol", Email: "carol@example.net", Password: "carol-password-1", Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ft := &fakeTargets{places: map[string]fakePlace{}}
	w.svc.backups = newBackups(BackupConfig{Dir: dir, Targets: ft})
	return &backupWorld{mailWorld: w, targets: ft, dir: dir}
}

func s3Settings(bucket string) BackupTargetSettings {
	return BackupTargetSettings{Type: "s3", Endpoint: "https://s3.example.net", Region: "eu", Bucket: bucket,
		AccessKeyID: "AKID", SecretAccessKey: "very-secret-key"}
}

func sftpSettings() BackupTargetSettings {
	return BackupTargetSettings{Type: "sftp", Addr: "box.example.net:23", User: "u1", Password: "hunter2-pass",
		HostKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"}, Root: "ownpanel"}
}

func (w *backupWorld) job(t *testing.T) worker.Job {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(w.dir, worker.JobFile))
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(w.dir, worker.JobFile))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("job mode %v", fi.Mode())
	}
	job, err := worker.OpenJob(w.svc.secrets, data)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func (w *backupWorld) activity(t *testing.T, action string) []store.Activity {
	t.Helper()
	list, err := w.svc.store.Activities(context.Background(), 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Activity
	for _, a := range list {
		if a.Action == action {
			out = append(out, a)
		}
	}
	return out
}

func TestBackupPermissions(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	added, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	id := added.Target.ID
	ops := map[string]func(a Actor) error{
		"status": func(a Actor) error { _, err := w.svc.BackupStatus(ctx, a); return err },
		"get":    func(a Actor) error { _, err := w.svc.BackupTarget(ctx, a, id); return err },
		"add": func(a Actor) error {
			_, err := w.svc.AddBackupTarget(ctx, a, BackupTargetInput{Name: "x", Settings: s3Settings("b9")})
			return err
		},
		"test":     func(a Actor) error { _, err := w.svc.TestBackupSettings(ctx, a, s3Settings("b9")); return err },
		"schedule": func(a Actor) error { _, err := w.svc.SetBackupSchedule(ctx, a, id, BackupSchedule{}); return err },
		"retention": func(a Actor) error {
			_, err := w.svc.SetBackupRetention(ctx, a, id, worker.DefaultRetention)
			return err
		},
		"run":       func(a Actor) error { _, err := w.svc.RunBackupNow(ctx, a, id); return err },
		"snapshots": func(a Actor) error { _, err := w.svc.BackupSnapshots(ctx, a, id); return err },
		"runs":      func(a Actor) error { _, err := w.svc.BackupRuns(ctx, a, id, 0); return err },
		"remove":    func(a Actor) error { return w.svc.RemoveBackupTarget(ctx, a, id) },
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			for _, c := range []struct {
				a    Actor
				want Kind
			}{{bob, Forbidden}, {bobRead, Forbidden}, {rootRead, Forbidden}, {rootLimited, Forbidden}, {nobody, Unauthenticated}} {
				wantKind(t, op(c.a), c.want)
			}
		})
	}
}

func TestBackupAddRecoveryKeyOnce(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	st, err := w.svc.BackupStatus(ctx, admin)
	if err != nil || st.RecoveryKeySet || !st.Scheduled || !st.CanConnect || len(st.Targets) != 0 {
		t.Fatalf("%+v %v", st, err)
	}

	// A failed set-up keeps the key it made, unshown, for the next try;
	// it is not in use yet.
	w.targets.fail = errors.New("dial tcp: connection refused, key very-secret-key")
	_, err = w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1")})
	wantKind(t, err, Unavailable)
	if strings.Contains(err.Error(), "very-secret-key") {
		t.Fatalf("secret in error: %v", err)
	}
	w.targets.fail = nil
	if st, _ = w.svc.BackupStatus(ctx, admin); st.RecoveryKeySet || st.RecoveryKeyUnconfirmed {
		t.Fatalf("a failed first try counts as a key in use: %+v", st)
	}

	first, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: " S3 ", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backuprepo.ParseRecoveryKey(first.RecoveryKey); err != nil {
		t.Fatalf("recovery key %q: %v", first.RecoveryKey, err)
	}
	if w.targets.keys[0] != first.RecoveryKey || w.targets.keys[1] != first.RecoveryKey {
		t.Fatal("the retry must use the key made the first time")
	}
	tg := first.Target
	if tg.Name != "S3" || tg.Type != "s3" || tg.RepositoryID == "" || tg.Settings.SecretAccessKey != "" ||
		strings.Join(tg.CredentialsSet, ",") != "secret_access_key" || strings.Join(tg.Schedule.Times, ",") != "03:00" ||
		tg.Schedule.AlertAfterDays != 3 || tg.Retention != worker.DefaultRetention || tg.NextRun == nil {
		t.Fatalf("%+v", tg)
	}
	view, _ := json.Marshal(first.Target)
	if strings.Contains(string(view), "very-secret-key") {
		t.Fatalf("secret in view: %s", view)
	}

	second, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "Box", Settings: sftpSettings(),
		Schedule: &BackupSchedule{Times: []string{"4:30", "16:00", "04:30"}, AlertAfterDays: 0}, Retention: &BackupRetention{Last: 3}})
	if err != nil {
		t.Fatal(err)
	}
	// Not confirmed yet: the key is in every answer.
	if second.RecoveryKey != first.RecoveryKey {
		t.Fatal("the recovery key must be handed out until it is confirmed")
	}
	if strings.Join(second.Target.Schedule.Times, ",") != "04:30,16:00" || second.Target.Retention.Last != 3 {
		t.Fatalf("%+v", second.Target)
	}
	if w.targets.keys[2] != first.RecoveryKey {
		t.Fatal("every target uses the same recovery key")
	}

	// Stored only sealed.
	sealed, shown, err := w.svc.store.BackupKey(ctx)
	if err != nil || shown || strings.Contains(string(sealed), first.RecoveryKey) {
		t.Fatalf("stored key: shown %v err %v", shown, err)
	}
	targets, _ := w.svc.store.BackupTargets(ctx)
	for _, tg := range targets {
		if strings.Contains(string(tg.Credentials), "very-secret-key") || strings.Contains(tg.Settings, "very-secret-key") ||
			strings.Contains(tg.Settings, "hunter2") {
			t.Fatal("credentials stored in the clear")
		}
	}

	// The job for the worker has everything, sealed.
	job := w.job(t)
	if job.Key != first.RecoveryKey || len(job.Targets) != 2 {
		t.Fatalf("%+v", job)
	}
	j, _ := job.Find(tg.ID)
	if j.Target.SecretAccessKey != "very-secret-key" || j.RepositoryID != tg.RepositoryID || j.Retention != worker.DefaultRetention {
		t.Fatalf("%#v", j)
	}
	raw, _ := os.ReadFile(filepath.Join(w.dir, worker.JobFile))
	if strings.Contains(string(raw), "very-secret-key") || strings.Contains(string(raw), first.RecoveryKey) {
		t.Fatal("job not sealed")
	}

	st, _ = w.svc.BackupStatus(ctx, admin)
	if !st.RecoveryKeySet || !st.RecoveryKeyUnconfirmed || len(st.Targets) != 2 || st.Targets[0].Name != "Box" {
		t.Fatalf("%+v", st)
	}
	if len(w.activity(t, "backup.target_add")) != 2 {
		t.Fatal("activity")
	}

	// Names are unique; local directories only from the command line.
	_, err = w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b5")})
	wantKind(t, err, Conflict)
	_, err = w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "L", Settings: BackupTargetSettings{Type: "local"}})
	wantKind(t, err, Invalid)
	bad := s3Settings("b6")
	bad.Endpoint = "http://s3.example.net"
	_, err = w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "http", Settings: bad})
	wantKind(t, err, Invalid)
}

// The answer with the recovery key may get lost: the key stays there to
// fetch until an admin confirms it is kept safe.
func TestBackupRecoveryKeyConfirm(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	_, err := w.svc.RecoveryKey(ctx, admin)
	wantKind(t, err, NotFound)
	wantKind(t, w.svc.ConfirmRecoveryKey(ctx, admin), NotFound)

	added, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	// The answer was dropped; after a reload the page sees the key is not
	// confirmed and fetches it.
	st, _ := w.svc.BackupStatus(ctx, admin)
	if !st.RecoveryKeyUnconfirmed {
		t.Fatalf("%+v", st)
	}
	key, err := w.svc.RecoveryKey(ctx, admin)
	if err != nil || key != added.RecoveryKey {
		t.Fatalf("%q %v", key, err)
	}
	// Only admins, and others are told there is none.
	for _, a := range []Actor{bob, bobRead, rootRead, rootLimited} {
		_, err := w.svc.RecoveryKey(ctx, a)
		wantKind(t, err, NotFound)
		wantKind(t, w.svc.ConfirmRecoveryKey(ctx, a), NotFound)
	}
	_, err = w.svc.RecoveryKey(ctx, nobody)
	wantKind(t, err, Unauthenticated)
	// An admin's write token is no password sign-in: it may not see the key.
	_, err = w.svc.RecoveryKey(ctx, rootWriteTok)
	wantKind(t, err, Forbidden)
	wantKind(t, w.svc.ConfirmRecoveryKey(ctx, rootWriteTok), Forbidden)
	// Each time it was shown is in the activity log, never the key itself.
	shown := w.activity(t, "backup.recovery_key_shown")
	if len(shown) != 1 || shown[0].Actor != "root" || strings.Contains(shown[0].Detail, key) {
		t.Fatalf("%+v", shown)
	}

	if err := w.svc.ConfirmRecoveryKey(ctx, admin); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.ConfirmRecoveryKey(ctx, admin); err != nil {
		t.Fatal("confirming again:", err)
	}
	_, err = w.svc.RecoveryKey(ctx, admin)
	wantKind(t, err, NotFound)
	st, _ = w.svc.BackupStatus(ctx, admin)
	if !st.RecoveryKeySet || st.RecoveryKeyUnconfirmed {
		t.Fatalf("%+v", st)
	}
	next, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3 b", Settings: s3Settings("b2")})
	if err != nil || next.RecoveryKey != "" {
		t.Fatalf("key handed out after it was confirmed: %+v %v", next, err)
	}
	got := w.activity(t, "backup.recovery_key_confirmed")
	if len(got) != 1 || strings.Contains(got[0].Detail, key) {
		t.Fatalf("%+v", got)
	}
	for _, a := range w.activity(t, "backup.target_add") {
		if strings.Contains(a.Detail, key) {
			t.Fatal("key in the activity log")
		}
	}
}

func TestBackupAddExistingPlace(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	first, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	// Removed and added again: the backups there are taken over.
	if err := w.svc.RemoveBackupTarget(ctx, admin, first.Target.ID); err != nil {
		t.Fatal(err)
	}
	again, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3 again", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	if again.Target.RepositoryID != first.Target.RepositoryID || again.RecoveryKey != first.RecoveryKey {
		t.Fatalf("%+v", again)
	}
	// A place set up with another key is refused.
	w.targets.places[place(target.Config{Kind: "s3", Bucket: "other"})] = fakePlace{id: worker.NewRunID(), key: "x"}
	_, err = w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "other", Settings: s3Settings("other")})
	wantKind(t, err, Conflict)

	res, err := w.svc.TestBackupSettings(ctx, admin, s3Settings("other"))
	if err != nil || !res.OK || res.State != "other" {
		t.Fatalf("%+v %v", res, err)
	}
	res, _ = w.svc.TestBackupSettings(ctx, admin, s3Settings("b1"))
	if res.State != "ours" {
		t.Fatalf("%+v", res)
	}
	res, _ = w.svc.TestBackupSettings(ctx, admin, s3Settings("new"))
	if res.State != "empty" {
		t.Fatalf("%+v", res)
	}
	// People are told what is wrong in plain words; the technical text
	// (and never a secret) only goes to the log.
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&worker.TargetError{Code: worker.CodeUnreachable, Msg: "sftp: connect: dial tcp 10.0.0.1:23: connect: connection refused; password hunter2-pass"}, "cannot be reached"},
		{&worker.TargetError{Msg: "sftp: connect: dial tcp: lookup nowhere.invalid: no such host"}, "cannot be reached"},
		{&worker.TargetError{Code: worker.CodeSignIn, Msg: "ssh: handshake failed: ssh: unable to authenticate"}, "refused the sign-in"},
		{&worker.TargetError{Code: worker.CodeHostKey, Msg: "ssh: handshake failed: sftp: host key ssh-ed25519 SHA256:x is not one of the configured HostKeys"}, "host key does not match"},
		{&worker.TargetError{Code: worker.CodeBucket, Msg: "404 Not Found: NoSuchBucket"}, "bucket does not exist"},
		{&worker.TargetError{Msg: "something odd: 0xdeadbeef"}, "server log has the details"},
	} {
		w.targets.fail = tc.err
		res, err = w.svc.TestBackupSettings(ctx, admin, sftpSettings())
		if err != nil || res.OK || !strings.Contains(res.Error, tc.want) {
			t.Fatalf("%v: %+v %v", tc.err, res, err)
		}
		for _, raw := range []string{"hunter2", "sftp:", "dial", "ssh:", "NoSuchBucket", "0xdeadbeef"} {
			if strings.Contains(res.Error, raw) {
				t.Fatalf("%v: technical text shown: %q", tc.err, res.Error)
			}
		}
	}
}

func TestBackupUpdateAndSchedule(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	added, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "Box", Settings: sftpSettings()})
	if err != nil {
		t.Fatal(err)
	}
	id := added.Target.ID

	// New user and no password given: the stored one stays.
	s := sftpSettings()
	s.Password = ""
	tg, err := w.svc.UpdateBackupTarget(ctx, admin, id, BackupTargetChange{Name: strp("Storage Box"), Settings: &s})
	if err != nil {
		t.Fatal(err)
	}
	if tg.Name != "Storage Box" || strings.Join(tg.CredentialsSet, ",") != "password" {
		t.Fatalf("%+v", tg)
	}
	j, _ := w.job(t).Find(id)
	if j.Target.Password != "hunter2-pass" || j.Name != "Storage Box" {
		t.Fatalf("%#v", j)
	}
	// Settings that lead elsewhere are refused.
	s.Root = "elsewhere"
	_, err = w.svc.UpdateBackupTarget(ctx, admin, id, BackupTargetChange{Settings: &s})
	wantKind(t, err, Conflict)

	tg, err = w.svc.SetBackupSchedule(ctx, admin, id, BackupSchedule{Times: []string{"23:15", "01:00"}, AlertAfterDays: 7})
	if err != nil || strings.Join(tg.Schedule.Times, " ") != "01:00 23:15" || tg.Schedule.AlertAfterDays != 7 {
		t.Fatalf("%+v %v", tg, err)
	}
	j, _ = w.job(t).Find(id)
	if strings.Join(j.Times, " ") != "01:00 23:15" {
		t.Fatalf("%v", j.Times)
	}
	_, err = w.svc.SetBackupSchedule(ctx, admin, id, BackupSchedule{Times: []string{"25:00"}})
	wantKind(t, err, Invalid)
	_, err = w.svc.SetBackupSchedule(ctx, admin, id, BackupSchedule{AlertAfterDays: -1})
	wantKind(t, err, Invalid)
	tg, err = w.svc.SetBackupSchedule(ctx, admin, id, BackupSchedule{})
	if err != nil || len(tg.Schedule.Times) != 0 || tg.NextRun != nil {
		t.Fatalf("%+v %v", tg, err)
	}

	_, err = w.svc.SetBackupRetention(ctx, admin, id, BackupRetention{})
	wantKind(t, err, Invalid)
	_, err = w.svc.SetBackupRetention(ctx, admin, id, BackupRetention{Daily: -1, Weekly: 2})
	wantKind(t, err, Invalid)
	tg, err = w.svc.SetBackupRetention(ctx, admin, id, BackupRetention{Last: 2, Monthly: 12})
	if err != nil || tg.Retention != (BackupRetention{Last: 2, Monthly: 12}) {
		t.Fatalf("%+v %v", tg, err)
	}
	if j, _ := w.job(t).Find(id); j.Retention != (worker.Retention{Last: 2, Monthly: 12}) {
		t.Fatalf("%+v", j.Retention)
	}

	res, err := w.svc.TestBackupTarget(ctx, admin, id)
	if err != nil || !res.OK || res.State != "ours" {
		t.Fatalf("%+v %v", res, err)
	}
	w.targets.fail = errors.New("connection refused")
	res, _ = w.svc.TestBackupTarget(ctx, admin, id)
	tg, _ = w.svc.BackupTarget(ctx, admin, id)
	if res.OK || tg.CheckError == "" || tg.CheckedAt == nil {
		t.Fatalf("%+v %+v", res, tg)
	}
	w.targets.fail = nil
	w.targets.snaps = []BackupSnapshot{{ID: "a", Time: time.Unix(100, 0)}, {ID: "b", Time: time.Unix(200, 0), Parts: []string{"sites"}}}
	snaps, err := w.svc.BackupSnapshots(ctx, admin, id)
	if err != nil || len(snaps) != 2 || snaps[0].ID != "b" || snaps[1].Parts == nil {
		t.Fatalf("%+v %v", snaps, err)
	}
	w.targets.fail = &worker.TargetError{Code: worker.CodeLocked, Msg: "locked"}
	_, err = w.svc.BackupSnapshots(ctx, admin, id)
	wantKind(t, err, Conflict)
	w.targets.fail = nil

	if err := w.svc.RemoveBackupTarget(ctx, admin, id); err != nil {
		t.Fatal(err)
	}
	if len(w.job(t).Targets) != 0 {
		t.Fatal("removed target still in the job")
	}
	_, err = w.svc.BackupTarget(ctx, admin, id)
	wantKind(t, err, NotFound)
}

// writeStatus writes status.json as the worker would.
func (w *backupWorld) writeStatus(t *testing.T, st worker.Status) {
	t.Helper()
	data, _ := json.Marshal(st)
	if err := os.WriteFile(filepath.Join(w.dir, worker.StatusFile), data, 0o640); err != nil {
		t.Fatal(err)
	}
}

func TestBackupRunNowAndResults(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	added, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	id := added.Target.ID

	tg, err := w.svc.RunBackupNow(ctx, rootWriteTok, id)
	if err != nil || !tg.Requested {
		t.Fatalf("%+v %v", tg, err)
	}
	data, _ := os.ReadFile(filepath.Join(w.dir, worker.RequestFile))
	rid, rt, err := worker.ParseRequest(data)
	if err != nil || rt != id {
		t.Fatalf("%q %v", data, err)
	}
	_, err = w.svc.RunBackupNow(ctx, admin, id)
	wantKind(t, err, Conflict)
	os.Remove(filepath.Join(w.dir, worker.RequestFile))
	_, err = w.svc.RunBackupNow(ctx, admin, "nope")
	wantKind(t, err, NotFound)

	// The worker runs it.
	start := w.now.Add(-time.Hour)
	w.writeStatus(t, worker.Status{Running: &worker.Running{ID: rid, Target: id, Trigger: worker.TriggerManual, StartedAt: start}})
	tg, _ = w.svc.BackupTarget(ctx, admin, id)
	if tg.Running == nil || tg.Requested {
		t.Fatalf("%+v", tg)
	}
	_, err = w.svc.RunBackupNow(ctx, admin, id)
	wantKind(t, err, Conflict)

	ok := worker.Result{ID: rid, Target: id, Trigger: worker.TriggerManual, Status: worker.Succeeded, StartedAt: start,
		FinishedAt: start.Add(time.Minute), SnapshotID: "20261125T110000Z-0123456789abcdef", Files: 10, Bytes: 4096,
		NewBytes: 2048, Uploaded: 1500, Pruned: 1, Skipped: 7,
		SkippedFirst: []worker.SkippedFile{{Path: "sites/a/releases/1/sock", Reason: "special file"}, {Path: "mail/x\x1b[31m", Reason: "disappeared"}}}
	failed := worker.Result{ID: worker.NewRunID(), Target: id, Trigger: worker.TriggerSchedule, Status: worker.Failed,
		StartedAt: start.Add(2 * time.Minute), FinishedAt: start.Add(3 * time.Minute),
		Error: "upload: 403 Forbidden for key very-secret-key\x1b[31m", Code: worker.CodeDenied}
	unknown := failed
	unknown.ID, unknown.Target = worker.NewRunID(), "gone"
	w.writeStatus(t, worker.Status{Runs: []worker.Result{ok, failed, unknown}})
	st, err := w.svc.BackupStatus(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	tg = st.Targets[0]
	if tg.Running != nil || tg.LastRun == nil || tg.LastRun.Status != "failed" || tg.LastSuccess == nil || tg.LastSuccess.Files != 10 {
		t.Fatalf("%+v", tg)
	}
	if tg.LastRun.Error != "the target does not allow this; check the permissions of the account or key" {
		t.Fatalf("error not in plain words: %q", tg.LastRun.Error)
	}
	if ls := tg.LastSuccess; ls.Skipped != 7 || len(ls.SkippedFirst) != 2 || ls.SkippedFirst[0].Path != "sites/a/releases/1/sock" ||
		ls.SkippedFirst[0].Reason != "special file" || strings.ContainsRune(ls.SkippedFirst[1].Path, 0x1b) {
		t.Fatalf("skipped files %+v", ls)
	}
	runs := w.activity(t, "backup.run")
	if len(runs) != 2 || !strings.Contains(runs[0].Detail+runs[1].Detail, "backup failed (scheduled)") ||
		!strings.Contains(runs[0].Detail+runs[1].Detail, "1 old backups removed") {
		t.Fatalf("%+v", runs)
	}
	failMails := func() []string {
		w.mail.mu.Lock()
		defer w.mail.mu.Unlock()
		var to []string
		for _, m := range w.mail.sent {
			if strings.Contains(m.Subject, "Backup of") {
				to = append(to, m.To)
				if !strings.Contains(m.Text, "does not allow this") || strings.Contains(m.Text, "403") || strings.Contains(m.Text, "very-secret-key") {
					t.Fatalf("mail %q", m.Text)
				}
			}
		}
		return to
	}
	// Looking at the page sends no mail; the watcher does.
	if _, err := w.svc.BackupRuns(ctx, admin, id, 0); err != nil || len(failMails()) != 0 {
		t.Fatalf("mail from reading the page: %v %v", failMails(), err)
	}
	// The mail waits in the database, so a restart of the panel (here: its
	// memory starts over) does not lose it.
	if p, err := w.svc.store.PendingBackupMails(ctx); err != nil || len(p) != 1 || p[0].ID != failed.ID {
		t.Fatalf("pending mails %+v %v", p, err)
	}
	w.svc.backups = newBackups(w.svc.backups.cfg)
	w.svc.RecordBackupResults(ctx)
	// The failure went to the admin with an address; once.
	if to := failMails(); strings.Join(to, ",") != "carol@example.net" {
		t.Fatalf("mail to %v", to)
	}
	if p, err := w.svc.store.PendingBackupMails(ctx); err != nil || len(p) != 0 {
		t.Fatalf("pending mails after sending %+v %v", p, err)
	}

	// Taken in once only.
	w.svc.RecordBackupResults(ctx)
	if len(w.activity(t, "backup.run")) != 2 || len(failMails()) != 1 {
		t.Fatal("results recorded twice")
	}
	list, err := w.svc.BackupRuns(ctx, admin, id, 0)
	if err != nil || len(list) != 2 || list[0].Status != "failed" {
		t.Fatalf("%+v %v", list, err)
	}
	_, err = w.svc.BackupRuns(ctx, admin, id, 1000)
	wantKind(t, err, Invalid)
}

func TestBackupOverdueMail(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	added, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1"),
		Schedule: &BackupSchedule{Times: []string{"03:00"}, AlertAfterDays: 2}})
	if err != nil {
		t.Fatal(err)
	}
	mails := func() int {
		w.mail.mu.Lock()
		defer w.mail.mu.Unlock()
		n := 0
		for _, m := range w.mail.sent {
			if strings.Contains(m.Subject, "No recent backup") {
				n++
			}
		}
		return n
	}
	w.svc.CheckBackupsOverdue(ctx)
	if mails() != 0 {
		t.Fatal("not overdue yet")
	}
	w.now = w.now.Add(49 * time.Hour)
	w.svc.CheckBackupsOverdue(ctx)
	w.svc.CheckBackupsOverdue(ctx)
	if mails() != 1 || len(w.activity(t, "backup.overdue")) != 1 {
		t.Fatalf("mails %d", mails())
	}
	tg, _ := w.svc.BackupTarget(ctx, admin, added.Target.ID)
	if !tg.Overdue {
		t.Fatal("overdue")
	}
	// Again after as many days.
	w.now = w.now.Add(49 * time.Hour)
	w.svc.CheckBackupsOverdue(ctx)
	if mails() != 2 {
		t.Fatalf("mails %d", mails())
	}
	// A backup that worked ends it.
	w.writeStatus(t, worker.Status{Runs: []worker.Result{{ID: worker.NewRunID(), Target: added.Target.ID,
		Trigger: worker.TriggerSchedule, Status: worker.Succeeded, StartedAt: w.now, FinishedAt: w.now}}})
	w.svc.RecordBackupResults(ctx)
	w.now = w.now.Add(time.Hour)
	w.svc.CheckBackupsOverdue(ctx)
	if mails() != 2 {
		t.Fatalf("mails %d", mails())
	}
	tg, _ = w.svc.BackupTarget(ctx, admin, added.Target.ID)
	if tg.Overdue {
		t.Fatal("not overdue any more")
	}

	// When the mail does not go out, the activity log says so in plain
	// words, without what the mail server answered.
	w.mail.sendErr = errors.New("550 queue full for carol@example.net")
	w.now = w.now.Add(72 * time.Hour)
	w.svc.CheckBackupsOverdue(ctx)
	got := w.activity(t, "backup.overdue")
	if len(got) != 3 || !strings.HasSuffix(got[0].Detail, "the admins could not be told by mail: the mail could not be sent") ||
		strings.Contains(got[0].Detail, "550") || strings.Contains(got[0].Detail, "carol@") {
		t.Fatalf("%+v", got)
	}
}

func TestBackupFailureMailProblems(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	added, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	id := added.Target.ID
	fail := func(code, text string) {
		t.Helper()
		w.now = w.now.Add(13 * time.Hour) // past the gap between failure mails
		w.writeStatus(t, worker.Status{Runs: []worker.Result{{ID: worker.NewRunID(), Target: id, Trigger: worker.TriggerSchedule,
			Status: worker.Failed, StartedAt: w.now, FinishedAt: w.now, Error: text, Code: code}}})
		w.svc.RecordBackupResults(ctx)
	}

	// A failure without a code is not blamed on the target.
	w.mail.sendErr = errors.New("dial tcp 10.0.0.1:25: connection refused")
	fail("", "panic: something odd")
	runs, _ := w.svc.BackupRuns(ctx, admin, id, 1)
	if len(runs) != 1 || runs[0].Error != "the backup failed; the server log has the details" {
		t.Fatalf("%+v", runs)
	}
	got := w.activity(t, "backup.alert_failed")
	if len(got) != 1 || got[0].Detail != "the admins could not be told about the failed backup by mail: the mail could not be sent" {
		t.Fatalf("%+v", got)
	}

	// No admin with an address.
	w.mail.sendErr = nil
	carol := ""
	users, _ := w.svc.store.Users(ctx)
	for _, u := range users {
		if u.Name == "carol" {
			carol = u.ID
		}
	}
	if err := w.svc.DeleteUser(ctx, admin, carol); err != nil {
		t.Fatal(err)
	}
	fail(worker.CodeDenied, "403")
	got = w.activity(t, "backup.alert_failed")
	if len(got) != 2 || !strings.HasSuffix(got[0].Detail, ": no admin has an e-mail address") {
		t.Fatalf("%+v", got)
	}

	// A clean-up failure without a known cause.
	if msg := backupRunMessage(worker.CodePruneFailed, ""); msg != "the backup worked, but old backups could not be removed; the server log has the details" {
		t.Fatal(msg)
	}
}

func TestBackupRequestStuck(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	added, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	other, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3 b", Settings: s3Settings("b2")})
	if err != nil {
		t.Fatal(err)
	}
	id := added.Target.ID
	req := filepath.Join(w.dir, worker.RequestFile)
	if _, err := w.svc.RunBackupNow(ctx, admin, id); err != nil {
		t.Fatal(err)
	}
	age := func(d time.Duration) {
		t.Helper()
		if err := os.Chtimes(req, w.now.Add(-d), w.now.Add(-d)); err != nil {
			t.Fatal(err)
		}
	}
	// Waiting a little: one request at a time.
	age(5 * time.Minute)
	tg, _ := w.svc.BackupTarget(ctx, admin, id)
	if !tg.Requested || tg.RequestStuck {
		t.Fatalf("%+v", tg)
	}
	_, err = w.svc.RunBackupNow(ctx, admin, other.Target.ID)
	wantKind(t, err, Conflict)

	// While another backup runs, the request waits for it, however long.
	age(3 * time.Hour)
	w.writeStatus(t, worker.Status{Running: &worker.Running{ID: worker.NewRunID(), Target: other.Target.ID,
		Trigger: worker.TriggerSchedule, StartedAt: w.now.Add(-4 * time.Hour)}})
	tg, _ = w.svc.BackupTarget(ctx, admin, id)
	if !tg.Requested || tg.RequestStuck {
		t.Fatalf("%+v", tg)
	}

	// Nothing runs and nobody took it up: it is stuck and is replaced.
	w.writeStatus(t, worker.Status{})
	tg, _ = w.svc.BackupTarget(ctx, admin, id)
	if !tg.Requested || !tg.RequestStuck {
		t.Fatalf("%+v", tg)
	}
	tg, err = w.svc.RunBackupNow(ctx, admin, other.Target.ID)
	if err != nil || !tg.Requested || tg.RequestStuck {
		t.Fatalf("%+v %v", tg, err)
	}
	data, _ := os.ReadFile(req)
	if _, rt, err := worker.ParseRequest(data); err != nil || rt != other.Target.ID {
		t.Fatalf("%q %v", data, err)
	}
	got := w.activity(t, "backup.run_request")
	if len(got) != 2 || !strings.Contains(got[0].Detail, "replaces an earlier request") {
		t.Fatalf("%+v", got)
	}
}

// Every problem target.Config.Validate finds is told in the panel's words.
func TestBackupSettingsProblems(t *testing.T) {
	s3 := func(f func(*BackupTargetSettings)) BackupTargetSettings {
		in := s3Settings("b1")
		f(&in)
		return in
	}
	sftp := func(f func(*BackupTargetSettings)) BackupTargetSettings {
		in := sftpSettings()
		f(&in)
		return in
	}
	cases := []struct {
		in   BackupTargetSettings
		want string
	}{
		{s3(func(in *BackupTargetSettings) { in.Region = "" }), "enter the region"},
		{s3(func(in *BackupTargetSettings) { in.Bucket = "" }), "enter the bucket"},
		{s3(func(in *BackupTargetSettings) { in.Region = "EU Central" }), "the region may only contain"},
		{s3(func(in *BackupTargetSettings) { in.AccessKeyID = "" }), "enter the access key and the secret key"},
		{s3(func(in *BackupTargetSettings) { in.SecretAccessKey = "" }), "enter the access key and the secret key"},
		{s3(func(in *BackupTargetSettings) { in.Prefix = "a b" }), "the folder in the bucket may only contain"},
		{s3(func(in *BackupTargetSettings) { in.Endpoint = "https://x.example/path" }), "the storage address must be a web address"},
		{s3(func(in *BackupTargetSettings) { in.Endpoint = "http://x.example" }), "the storage address must start with https://"},
		{s3(func(in *BackupTargetSettings) { in.Endpoint = "ftp://x.example" }), "the storage address must start with https://"},
		{sftp(func(in *BackupTargetSettings) { in.Addr = "" }), "enter the server"},
		{sftp(func(in *BackupTargetSettings) { in.User = "" }), "enter the user name"},
		{sftp(func(in *BackupTargetSettings) { in.Password = "" }), "enter a password or a private key"},
		{sftp(func(in *BackupTargetSettings) { in.HostKeys = nil }), "enter the server fingerprint"},
		{sftp(func(in *BackupTargetSettings) { in.Addr = "u@host" }), "the server must be a host name or address"},
		{sftp(func(in *BackupTargetSettings) { in.Root = "a b" }), "the folder is not a valid folder name"},
		{BackupTargetSettings{Type: "local"}, "backups to a folder on this server can only be set up on the server itself"},
		{BackupTargetSettings{}, "choose where the backups go"},
		{BackupTargetSettings{Type: "ftp"}, "choose cloud storage or another server"},
	}
	told := map[string]bool{}
	for _, c := range cases {
		_, err := backupConfigOf(c.in, nil)
		wantKind(t, err, Invalid)
		told[err.Error()] = true
		if strings.HasPrefix(err.Error(), "the settings are not complete") {
			t.Errorf("%+v: Validate's problem has no wording in backupSettingsProblems", c.in)
		}
		if !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%+v: %q, want %q", c.in, err, c.want)
		}
		for _, tech := range []string{"access_key", "private_key", "host_keys", "ssh-keyscan", "ownpaneld", "addr ", "s3", "sftp"} {
			if strings.Contains(err.Error(), tech) {
				t.Errorf("%q names %q", err, tech)
			}
		}
	}
	// Each wording in the table is reached, so a change in Validate's text
	// shows up here and not as a general message for people.
	for text, msg := range backupSettingsProblems {
		if !told[msg] {
			t.Errorf("no case for %q", text)
		}
	}
}

func TestBackupWithoutWorker(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()
	key := make([]byte, panzerschrank.KeySize)
	rand.Read(key)
	svc.secrets, _ = panzerschrank.New(key)
	ft := &fakeTargets{places: map[string]fakePlace{}}
	svc.backups = newBackups(BackupConfig{Targets: ft})
	added, err := svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	if added.Target.NextRun != nil {
		t.Fatal("no schedule without the worker")
	}
	st, _ := svc.BackupStatus(ctx, admin)
	if st.Scheduled {
		t.Fatal("scheduled")
	}
	_, err = svc.RunBackupNow(ctx, admin, added.Target.ID)
	wantKind(t, err, Conflict)

	svc.backups = newBackups(BackupConfig{})
	_, err = svc.TestBackupSettings(ctx, admin, s3Settings("b1"))
	wantKind(t, err, Conflict)
}

// A target added with an access token does not hand out the recovery key:
// it waits for an administrator's password sign-in.
func TestBackupAddWithTokenKeepsKey(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	added, err := w.svc.AddBackupTarget(ctx, rootWriteTok, BackupTargetInput{Name: "S3", Settings: s3Settings("b1")})
	if err != nil {
		t.Fatal(err)
	}
	if added.RecoveryKey != "" {
		t.Fatal("an access token got the recovery key")
	}
	st, _ := w.svc.BackupStatus(ctx, admin)
	if !st.RecoveryKeyUnconfirmed {
		t.Fatalf("%+v", st)
	}
	key, err := w.svc.RecoveryKey(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backuprepo.ParseRecoveryKey(key); err != nil {
		t.Fatalf("recovery key %q: %v", key, err)
	}
}

// An empty choice of parts backs up the panel only; no choice backs up
// everything. Unticking every optional part must never send them.
func TestBackupEmptyPartsMeansPanelOnly(t *testing.T) {
	w := newBackupWorld(t)
	ctx := context.Background()
	added, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3", Settings: s3Settings("b1"), Parts: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(added.Target.Parts, []string{"panel"}) {
		t.Fatalf("parts = %v", added.Target.Parts)
	}
	all, err := w.svc.AddBackupTarget(ctx, admin, BackupTargetInput{Name: "S3 b", Settings: s3Settings("b2")})
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Target.Parts) != 4 {
		t.Fatalf("no choice: parts = %v", all.Target.Parts)
	}
	empty := []string{}
	got, err := w.svc.UpdateBackupTarget(ctx, admin, all.Target.ID, BackupTargetChange{Parts: &empty})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Parts, []string{"panel"}) {
		t.Fatalf("after an empty change: parts = %v", got.Parts)
	}
}
