package worker

import (
	"crypto/rand"
	"strings"
	"testing"
	"time"

	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/panzerschrank"
)

func box(t *testing.T) *panzerschrank.Box {
	t.Helper()
	k := make([]byte, panzerschrank.KeySize)
	rand.Read(k)
	b, err := panzerschrank.New(k)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func job() Job {
	return Job{Version: JobVersion, Key: backuprepo.NewRecoveryKey().Reveal(), Targets: []JobTarget{{
		ID: "01abc", Name: "S3", RepositoryID: strings.Repeat("ab", 16), Times: []string{"03:00"}, Retention: DefaultRetention,
		Target: target.Config{Kind: target.S3, Region: "eu", Bucket: "b", AccessKeyID: "id", SecretAccessKey: "secret"},
	}}}
}

func TestJobSealOpen(t *testing.T) {
	b := box(t)
	sealed, err := SealJob(b, job())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sealed), "secret") {
		t.Fatal("not sealed")
	}
	got, err := OpenJob(b, sealed)
	if err != nil || got.Targets[0].Target.SecretAccessKey != "secret" || got.Key != job().Key && got.Key == "" {
		t.Fatalf("%+v %v", got, err)
	}
	// Another key, a changed byte: refused.
	if _, err := OpenJob(box(t), sealed); err == nil {
		t.Fatal("opened with another key")
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := OpenJob(b, sealed); err == nil {
		t.Fatal("opened a changed job")
	}
	// Unknown fields and bad values are refused even when sealed right.
	for _, plain := range []string{
		`{"version":1,"key":"","targets":[],"extra":1}`,
		`{"version":2,"key":"","targets":[]}`,
		`{"version":1,"key":"","targets":[{"id":"x"}]}`,
		`{"version":1,"key":"","targets":[]} {}`,
	} {
		if _, err := OpenJob(b, b.Seal([]byte(plain), JobPurpose)); err == nil {
			t.Errorf("accepted %s", plain)
		}
	}
	if _, err := OpenJob(b, b.Seal([]byte(`{"version":1,"key":"","targets":[]}`), JobPurpose)); err != nil {
		t.Fatalf("empty job: %v", err)
	}
}

func TestJobValidate(t *testing.T) {
	for name, change := range map[string]func(*Job){
		"bad key":         func(j *Job) { j.Key = "nope" },
		"bad id":          func(j *Job) { j.Targets[0].ID = "../x" },
		"duplicate id":    func(j *Job) { j.Targets = append(j.Targets, j.Targets[0]) },
		"bad repository":  func(j *Job) { j.Targets[0].RepositoryID = "x" },
		"local":           func(j *Job) { j.Targets[0].Target = target.Config{Kind: target.Local, Dir: "/tmp"} },
		"key file":        func(j *Job) { j.Targets[0].Target.PrivateKeyFile = "/etc/shadow" },
		"invalid target":  func(j *Job) { j.Targets[0].Target.Bucket = "" },
		"bad time":        func(j *Job) { j.Targets[0].Times = []string{"24:00"} },
		"keep nothing":    func(j *Job) { j.Targets[0].Retention = Retention{} },
		"negative keep":   func(j *Job) { j.Targets[0].Retention.Daily = -1 },
		"too many":        func(j *Job) { j.Targets = make([]JobTarget, MaxTargets+1) },
		"unknown version": func(j *Job) { j.Version = 0 },
	} {
		j := job()
		change(&j)
		if err := j.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRequest(t *testing.T) {
	id := NewRunID()
	b, err := FormatRequest(id, "01abc")
	if err != nil {
		t.Fatal(err)
	}
	gid, gt, err := ParseRequest(append(b, '\n'))
	if err != nil || gid != id || gt != "01abc" {
		t.Fatalf("%s %s %v", gid, gt, err)
	}
	for _, bad := range []string{
		`{"target":"01abc","id":"` + id + `"}`,
		`{"id":"` + id + `","target":"01abc","x":1}`,
		`{"id":"` + id + `","target":"../etc"}`,
		`{"id":"ABC","target":"01abc"}`,
		`{"id":"` + id + `", "target":"01abc"}`,
		strings.Repeat(" ", MaxRequestSize+1),
	} {
		if _, _, err := ParseRequest([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := FormatRequest("x", "01abc"); err == nil {
		t.Fatal("formatted a bad id")
	}
}

func TestTimesAndSlots(t *testing.T) {
	got, err := ParseTimes("15:30, 3:00 03:00")
	if err != nil || strings.Join(got, " ") != "03:00 15:30" {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"3", "24:00", "12:60", "noon"} {
		if _, err := ParseTimes(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if got, _ := ParseTimes(""); len(got) != 0 {
		t.Fatal("empty")
	}
	loc := time.FixedZone("X", 3600)
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, loc)
	times := []string{"03:00", "15:30"}
	if s := LastSlot(times, now); !s.Equal(time.Date(2026, 11, 28, 3, 0, 0, 0, loc)) {
		t.Fatal(s)
	}
	if s := LastSlot(times, time.Date(2026, 11, 28, 2, 0, 0, 0, loc)); !s.Equal(time.Date(2026, 11, 27, 15, 30, 0, 0, loc)) {
		t.Fatal(s)
	}
	if s := LastSlot(times, time.Date(2026, 11, 28, 3, 0, 0, 0, loc)); !s.Equal(time.Date(2026, 11, 28, 3, 0, 0, 0, loc)) {
		t.Fatal(s)
	}
	if s := NextSlot(times, now); !s.Equal(time.Date(2026, 11, 28, 15, 30, 0, 0, loc)) {
		t.Fatal(s)
	}
	if s := NextSlot(times, time.Date(2026, 11, 28, 16, 0, 0, 0, loc)); !s.Equal(time.Date(2026, 11, 29, 3, 0, 0, 0, loc)) {
		t.Fatal(s)
	}
	if !LastSlot(nil, now).IsZero() || !NextSlot(nil, now).IsZero() {
		t.Fatal("no times, no slots")
	}
}

func TestParseStatus(t *testing.T) {
	id := NewRunID()
	st, err := ParseStatus(strings.NewReader(`{"running":{"id":"bad","target":"x"},"runs":[
		{"id":"` + id + `","target":"01abc","trigger":"manual","status":"succeeded","started_at":"2026-11-28T03:00:00Z","finished_at":"2026-11-28T03:01:00Z"},
		{"id":"` + id + `","target":"01abc","trigger":"manual","status":"maybe","started_at":"2026-11-28T03:00:00Z","finished_at":"2026-11-28T03:01:00Z"}]}`))
	if err != nil || st.Running != nil || len(st.Runs) != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := ParseStatus(strings.NewReader("{")); err == nil {
		t.Fatal("accepted broken JSON")
	}
}

func TestCodes(t *testing.T) {
	if CodeFor(backuprepo.ErrExists) != CodeExists || CodeFor(backuprepo.ErrWrongKey) != CodeWrongKey ||
		CodeFor(backuprepo.ErrNoRepository) != CodeNoRepository || CodeFor(backuprepo.ErrLocked) != CodeLocked {
		t.Fatal("codes")
	}
	if CodeOf(&TargetError{Code: CodeLocked}) != CodeLocked || CodeOf(nil) != "" {
		t.Fatal("CodeOf")
	}
}
