package api

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/panzerschrank"

	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/deploy"
	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// apiTargets is a target connection where every place is empty until set
// up, with one fixed backup listed.
type apiTargets struct {
	mu  sync.Mutex
	ids map[string]string
}

func (f *apiTargets) Init(_ context.Context, c target.Config, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := worker.NewRunID()
	f.ids[c.Bucket+c.Addr] = id
	return id, nil
}

func (f *apiTargets) Test(_ context.Context, c target.Config, key string) (panel.BackupTest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.ids[c.Bucket+c.Addr]
	return panel.BackupTest{SetUp: ok, Opens: ok, RepositoryID: id}, nil
}

func (f *apiTargets) Snapshots(context.Context, target.Config, string) ([]panel.BackupSnapshot, error) {
	return []panel.BackupSnapshot{{ID: "20261128T030000Z-0123456789abcdef", Time: time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC),
		Host: "srv", Parts: []string{"ownpanel.db", "sites"}, Files: 3, Bytes: 300}}, nil
}

func (f *apiTargets) SiteVersions(_ context.Context, _ target.Config, _, site string) (panel.BackupSiteScan, error) {
	if site != "blog" {
		return panel.BackupSiteScan{}, nil
	}
	// Published after the site was created (only those are its own).
	return panel.BackupSiteScan{Versions: []panel.BackupSiteVersion{{Snapshot: "20261128T030000Z-0123456789abcdef", SnapshotTime: time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC),
		Release: "20991001T120000.000Z-abcdef", Files: 1, Bytes: 3}}}, nil
}

func (f *apiTargets) RestoreSiteVersion(_ context.Context, _ target.Config, _, backup, site, version string, w io.Writer) error {
	if site != "blog" || version != "20991001T120000.000Z-abcdef" {
		return &worker.TargetError{Code: worker.CodeNotFound, Msg: "this version is not in the backup"}
	}
	tw := tar.NewWriter(w)
	tw.WriteHeader(&tar.Header{Name: "index.html", Typeflag: tar.TypeReg, Mode: 0o644, Size: 3})
	tw.Write([]byte("old"))
	return tw.Close()
}

func newBackupEnv(t *testing.T) (*env, string) {
	t.Helper()
	dir := t.TempDir()
	wdir := filepath.Join(dir, "backup")
	os.Mkdir(wdir, 0o770)
	st, err := store.Open(filepath.Join(dir, "ownpanel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	key := make([]byte, panzerschrank.KeySize)
	rand.Read(key)
	box, _ := panzerschrank.New(key)
	svc, err := panel.New(panel.Config{
		Store:         st,
		Deploys:       &deploy.Manager{Base: filepath.Join(dir, "sites")},
		Web:           nopWeb{},
		Caddy:         caddy.Options{AdminListen: "127.0.0.1:2019", TLSMode: caddy.TLSOff, HTTPPort: 8080, HTTPSPort: 8443},
		SetupCodeFile: filepath.Join(dir, "setup-code"),
		Secrets:       box,
		Backups:       panel.BackupConfig{Dir: wdir, Targets: &apiTargets{ids: map[string]string{}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureSetupCode(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, h: (&Server{Panel: svc}).Handler(), svc: svc, code: filepath.Join(dir, "setup-code")}
	e.cookie = e.setup("root", "root-password-1")
	return e, wdir
}

const s3Target = `{"name":"S3","settings":{"type":"s3","endpoint":"https://s3.example.net","region":"eu","bucket":"b",` +
	`"access_key_id":"AKID","secret_access_key":"very-secret-key"}}`

func TestBackupEndpoints(t *testing.T) {
	e, wdir := newBackupEnv(t)
	rec := e.as("GET", "/api/backups", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"targets":[]`) || !strings.Contains(rec.Body.String(), `"scheduled":true`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("POST", "/api/backups/test", `{"type":"s3","region":"eu","bucket":"b","access_key_id":"a","secret_access_key":"s"}`); rec.Code != 200 ||
		!strings.Contains(rec.Body.String(), `"state":"empty"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("POST", "/api/backups/test", `{"type":"local","dir":"/tmp"}`); rec.Code != 400 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}

	rec = e.as("POST", "/api/backups/targets", s3Target)
	if rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	added := decode[panel.BackupTargetAdded](t, rec)
	if added.RecoveryKey == "" || added.Target.ID == "" || strings.Contains(rec.Body.String(), "very-secret-key") {
		t.Fatalf("%s", rec.Body)
	}
	id := added.Target.ID
	for _, key := range []string{`"credentials_set":["secret_access_key"]`, `"schedule":{"times":["03:00"],"alert_after_days":3}`,
		`"retention":{"last":0,"daily":7,"weekly":4,"monthly":6}`, `"next_run":`, `"last_run":null`, `"repository_id":`} {
		if !strings.Contains(rec.Body.String(), key) {
			t.Errorf("answer lacks %s: %s", key, rec.Body)
		}
	}
	// Until it is confirmed, the key can be fetched again; then never.
	if rec := e.as("GET", "/api/backups", ""); !strings.Contains(rec.Body.String(), `"recovery_key_unconfirmed":true`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// Not with an access token, even an admin's write token.
	_, wtok := e.createToken("write", "null")
	if rec := e.do(req{method: "GET", path: "/api/backups/recovery-key", token: wtok}); rec.Code != 403 {
		t.Fatalf("write token: %d %s", rec.Code, rec.Body)
	}
	rec = e.as("GET", "/api/backups/recovery-key", "")
	if rec.Code != 200 || decode[map[string]string](t, rec)["recovery_key"] != added.RecoveryKey {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("POST", "/api/backups/recovery-key/confirm", ""); rec.Code != 204 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("GET", "/api/backups/recovery-key", ""); rec.Code != 404 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = e.as("POST", "/api/backups/targets", strings.Replace(strings.Replace(s3Target, `"S3"`, `"S3 two"`, 1), `"b"`, `"c"`, 1))
	if rec.Code != 201 || strings.Contains(rec.Body.String(), "recovery_key") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}

	if rec := e.as("GET", "/api/backups/targets/"+id, ""); rec.Code != 200 || strings.Contains(rec.Body.String(), "very-secret") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("GET", "/api/backups/targets/nope", ""); rec.Code != 404 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("PATCH", "/api/backups/targets/"+id, `{"name":"Main"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"name":"Main"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("PUT", "/api/backups/targets/"+id+"/schedule", `{"times":["02:30","14:30"],"alert_after_days":2}`); rec.Code != 200 ||
		!strings.Contains(rec.Body.String(), `"times":["02:30","14:30"]`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("PUT", "/api/backups/targets/"+id+"/schedule", `{"times":["2pm"]}`); rec.Code != 400 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("PUT", "/api/backups/targets/"+id+"/retention", `{"last":3,"daily":7}`); rec.Code != 200 ||
		!strings.Contains(rec.Body.String(), `"retention":{"last":3,"daily":7,"weekly":0,"monthly":0}`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("POST", "/api/backups/targets/"+id+"/test", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"ours"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("GET", "/api/backups/targets/"+id+"/snapshots", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"parts":["ownpanel.db","sites"]`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = e.as("POST", "/api/backups/targets/"+id+"/run", "")
	if rec.Code != 202 || !strings.Contains(rec.Body.String(), `"requested":true`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("POST", "/api/backups/targets/"+id+"/run", ""); rec.Code != 409 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	data, _ := os.ReadFile(filepath.Join(wdir, worker.RequestFile))
	rid, _, err := worker.ParseRequest(data)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	status, _ := json.Marshal(worker.Status{Runs: []worker.Result{{ID: rid, Target: id, Trigger: worker.TriggerManual, Status: worker.Succeeded,
		StartedAt: now.Add(-time.Minute), FinishedAt: now, SnapshotID: "s1", Files: 3}}})
	os.Remove(filepath.Join(wdir, worker.RequestFile))
	os.WriteFile(filepath.Join(wdir, worker.StatusFile), status, 0o640)
	rec = e.as("GET", "/api/backups/targets/"+id+"/runs?limit=5", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"snapshot_id":"s1"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("GET", "/api/backups/targets/"+id+"/runs?limit=x", ""); rec.Code != 400 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}

	// Not for members or read-only tokens.
	_, ro := e.createToken("read", "null")
	if rec := e.do(req{method: "GET", path: "/api/backups", token: ro}); rec.Code != 403 {
		t.Fatalf("read token: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("DELETE", "/api/backups/targets/"+id, ""); rec.Code != 204 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("DELETE", "/api/backups/targets/"+id, ""); rec.Code != 404 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSiteBackupVersionEndpoints(t *testing.T) {
	e, _ := newBackupEnv(t)
	if rec := e.as("PUT", "/api/sites/blog", `{"domains":["blog.example.com"]}`); rec.Code != 200 && rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// Without targets: nothing to offer.
	rec := e.as("GET", "/api/sites/blog/backup-versions", "")
	if rec.Code != 200 || rec.Body.String() != `{"versions":[],"problems":[],"excluded":false}`+"\n" {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	rec = e.as("POST", "/api/backups/targets", s3Target)
	if rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	tid := decode[panel.BackupTargetAdded](t, rec).Target.ID
	rec = e.as("GET", "/api/sites/blog/backup-versions", "")
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, want := range []string{`"id":"20991001T120000.000Z-abcdef"`, `"published_at":"2099-10-01T12:00:00Z"`, `"target":"` + tid + `"`,
		`"target_name":"S3"`, `"backup":"20261128T030000Z-0123456789abcdef"`, `"files":1`, `"bytes":3`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("answer lacks %s: %s", want, rec.Body)
		}
	}
	body := `{"target":"` + tid + `","backup":"20261128T030000Z-0123456789abcdef","version":"20991001T120000.000Z-abcdef"}`
	if rec := e.as("POST", "/api/sites/blog/backup-versions/restore", `{"target":`); rec.Code != 400 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = e.as("POST", "/api/sites/blog/backup-versions/restore", body)
	if rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	p := decode[panel.Publication](t, rec)
	if p.Live || p.Release == "" || len(p.Versions) != 1 || p.Versions[0].RestoredFrom != "20991001T120000.000Z-abcdef" || !p.Versions[0].Pending {
		t.Fatalf("%s", rec.Body)
	}
	if rec := e.as("POST", "/api/sites/blog/backup-versions/restore", body); rec.Code != 409 {
		t.Fatalf("again: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("POST", "/api/sites/blog/rollback", `{"release":"`+p.Release+`"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"current_release":"`+p.Release+`"`) {
		t.Fatalf("make live: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("GET", "/api/sites/nope/backup-versions", ""); rec.Code != 404 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// A read-only token may not restore.
	_, ro := e.createToken("read", "null")
	if rec := e.do(req{method: "POST", path: "/api/sites/blog/backup-versions/restore", token: ro, body: body}); rec.Code != 403 {
		t.Fatalf("read token: %d %s", rec.Code, rec.Body)
	}
}

func TestBackupPartsAndSiteExclusionEndpoints(t *testing.T) {
	e, _ := newBackupEnv(t)
	// The mail part is no more.
	wantStatus(t, e.as("POST", "/api/backups/targets", strings.TrimSuffix(s3Target, "}")+`,"parts":["mail"]}`), 400, "not a part")
	rec := e.as("POST", "/api/backups/targets", strings.TrimSuffix(s3Target, "}")+`,"parts":["certificates"]}`)
	if rec.Code != 201 || !strings.Contains(rec.Body.String(), `"parts":["panel","certificates"]`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	id := decode[panel.BackupTargetAdded](t, rec).Target.ID
	wantStatus(t, e.as("POST", "/api/backups/targets", strings.ReplaceAll(strings.TrimSuffix(s3Target, "}")+`,"parts":["photos"]}`, `"b"`, `"b2"`)), 400, "photos")
	rec = e.as("PATCH", "/api/backups/targets/"+id, `{"parts":["sites","certificates"]}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"parts":["panel","sites","certificates"]`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantStatus(t, e.as("PATCH", "/api/backups/targets/"+id, `{"parts":["x"]}`), 400, "not a part")
	if rec := e.as("GET", "/api/backups", ""); !strings.Contains(rec.Body.String(), `"parts":["panel","sites","certificates"]`) {
		t.Fatalf("%s", rec.Body)
	}

	if rec := e.as("PUT", "/api/sites/blog", `{"domains":["blog.example.com"]}`); rec.Code != 200 && rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// The target backs up sites: the switch is offered, not to a read-only token.
	if rec := e.as("GET", "/api/sites/blog", ""); !strings.Contains(rec.Body.String(), `"backups":true`) ||
		!strings.Contains(rec.Body.String(), `"backup_exclusion_offered":true`) {
		t.Fatalf("%s", rec.Body)
	}
	_, ro := e.createToken("read", "null")
	if rec := e.do(req{method: "GET", path: "/api/sites/blog", token: ro}); !strings.Contains(rec.Body.String(), `"backup_exclusion_offered":false`) {
		t.Fatalf("read token: %s", rec.Body)
	}
	// It backs up only certificates: no switch, but versions can still be looked for.
	wantStatus(t, e.as("PATCH", "/api/backups/targets/"+id, `{"parts":["certificates"]}`), 200, "")
	if rec := e.as("GET", "/api/sites/blog", ""); !strings.Contains(rec.Body.String(), `"backups":true`) ||
		!strings.Contains(rec.Body.String(), `"backup_exclusion_offered":false`) {
		t.Fatalf("%s", rec.Body)
	}
	rec = e.as("PUT", "/api/sites/blog/backup", `{"excluded":true}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"backup_excluded":true`) || !strings.Contains(rec.Body.String(), `"name":"blog"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// Left out: the switch stays, so it can be taken in again.
	if rec := e.as("GET", "/api/sites/blog", ""); !strings.Contains(rec.Body.String(), `"backup_excluded":true`) ||
		!strings.Contains(rec.Body.String(), `"backup_exclusion_offered":true`) {
		t.Fatalf("%s", rec.Body)
	}
	wantStatus(t, e.as("PUT", "/api/sites/blog/backup", `{"excluded":"yes"}`), 400, "")
	wantStatus(t, e.as("PUT", "/api/sites/blog/backup", `{}`), 400, "excluded")
	wantStatus(t, e.as("PUT", "/api/sites/nope/backup", `{"excluded":true}`), 404, "")
	rec = e.as("PUT", "/api/sites/blog/backup", `{"excluded":false}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"backup_excluded":false`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
