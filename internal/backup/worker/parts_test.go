package worker

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNormalizeParts(t *testing.T) {
	for _, c := range []struct {
		in, want []string
	}{
		{nil, AllParts},
		{[]string{}, []string{PartPanel}},
		{[]string{"certificates"}, []string{"panel", "certificates"}},
		{[]string{"certificates", "panel", "sites", "sites"}, []string{"panel", "sites", "certificates"}},
	} {
		got, err := NormalizeParts(c.in)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%v: %v %v", c.in, got, err)
		}
	}
	if _, err := NormalizeParts([]string{"sites", "photos"}); err == nil || !strings.Contains(err.Error(), `"photos" is not a part`) {
		t.Fatalf("unknown part: %v", err)
	}
	for repo, part := range map[string]string{"ownpanel.db": "panel", "secret.key": "panel", "sites": "sites",
		"caddy": "certificates", "mail-tls": "", "mail": "", "other": ""} {
		if PartOf(repo) != part {
			t.Errorf("PartOf(%s) = %q", repo, PartOf(repo))
		}
	}
}

func TestJobPartsAndExclusions(t *testing.T) {
	j := job()
	j.Targets[0].Parts = []string{"panel", "certificates"}
	j.ExcludeSites = []string{"blog", "shop-2"}
	if err := j.Validate(); err != nil {
		t.Fatal(err)
	}
	b := box(t)
	sealed, err := SealJob(b, j)
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenJob(b, sealed)
	if err != nil || !slices.Equal(got.Targets[0].Parts, j.Targets[0].Parts) || !slices.Equal(got.ExcludeSites, j.ExcludeSites) {
		t.Fatalf("%+v %v", got, err)
	}
	// A job of a version with e-mail opens without the mail part and the
	// mailboxes left out.
	plain := `{"version":1,"key":"` + j.Key + `","targets":[` + mustJSON(t, j.Targets[0]) + `],"exclude_mailboxes":["` + strings.Repeat("ab", 16) + `"]}`
	plain = strings.Replace(plain, `"parts":["panel","certificates"]`, `"parts":["panel","mail","certificates"]`, 1)
	if got, err := OpenJob(b, b.Seal([]byte(plain), JobPurpose)); err != nil || !slices.Equal(got.Targets[0].Parts, []string{"panel", "certificates"}) ||
		got.RetiredExcludeMailboxes != nil {
		t.Fatalf("old job: %+v %v", got, err)
	}
	// A job without parts (an older panel's) backs up everything.
	if j := job(); j.Validate() != nil || !HasPart(j.Targets[0].Parts, PartSites) {
		t.Fatal("no parts")
	}
	for name, change := range map[string]func(*Job){
		"no panel":        func(j *Job) { j.Targets[0].Parts = []string{"sites"} },
		"mail part":       func(j *Job) { j.Targets[0].Parts = []string{"panel", "mail"} },
		"mailboxes":       func(j *Job) { j.RetiredExcludeMailboxes = []string{strings.Repeat("ab", 16)} },
		"unknown part":    func(j *Job) { j.Targets[0].Parts = []string{"panel", "x"} },
		"out of order":    func(j *Job) { j.Targets[0].Parts = []string{"panel", "certificates", "sites"} },
		"repeated part":   func(j *Job) { j.Targets[0].Parts = []string{"panel", "sites", "sites"} },
		"empty parts":     func(j *Job) { j.Targets[0].Parts = []string{} },
		"site path":       func(j *Job) { j.ExcludeSites = []string{"../etc"} },
		"site slash":      func(j *Job) { j.ExcludeSites = []string{"a/b"} },
		"site twice":      func(j *Job) { j.ExcludeSites = []string{"a", "a"} },
		"too many sites":  func(j *Job) { j.ExcludeSites = make([]string, MaxExcluded+1) },
		"empty site name": func(j *Job) { j.ExcludeSites = []string{""} },
	} {
		j := job()
		change(&j)
		if err := j.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseStatusProgressAndParts(t *testing.T) {
	id := NewRunID()
	now := time.Date(2026, 11, 28, 3, 0, 5, 0, time.UTC)
	run := func(parts string, sites int) string {
		return `{"id":"` + id + `","target":"01abc","trigger":"manual","status":"succeeded","started_at":"2026-11-28T03:00:00Z",` +
			`"finished_at":"2026-11-28T03:01:00Z","parts":` + parts + `,"excluded_sites":` + jsonInt(sites) + `}`
	}
	status := func(progress string, runs ...string) Status {
		t.Helper()
		st, err := ParseStatus(strings.NewReader(`{"running":{"id":"` + id + `","target":"01abc","trigger":"manual",` +
			`"started_at":"2026-11-28T03:00:00Z","progress":` + progress + `},"runs":[` + strings.Join(runs, ",") + `]}`))
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	good := `{"part":"certificates","done":["panel","sites"],"files":10,"bytes":100,"new_bytes":5,"uploaded":3,"updated_at":"2026-11-28T03:00:05Z"}`
	st := status(good, run(`[{"name":"panel","files":2,"bytes":20,"new_bytes":20},{"name":"certificates","files":8,"bytes":80,"new_bytes":0}]`, 2))
	p := st.Running.Progress
	if p == nil || p.Part != "certificates" || !slices.Equal(p.Done, []string{"panel", "sites"}) || p.Files != 10 || !p.UpdatedAt.Equal(now) {
		t.Fatalf("progress %+v", p)
	}
	if r := st.Runs[0]; len(r.Parts) != 2 || r.Parts[1].Name != "certificates" || r.ExcludedSites != 2 {
		t.Fatalf("run %+v", r)
	}
	// A run of a version with e-mail keeps its other parts.
	st = status(`null`, run(`[{"name":"panel","files":2,"bytes":20,"new_bytes":20},{"name":"mail","files":8,"bytes":80,"new_bytes":0},`+
		`{"name":"certificates","files":1,"bytes":1,"new_bytes":0}]`, 0))
	if r := st.Runs[0]; len(r.Parts) != 2 || r.Parts[1].Name != "certificates" {
		t.Fatalf("old run %+v", r)
	}
	// The data of apps and the databases are counted apart.
	st = status(`null`, run(`[{"name":"sites","files":1,"bytes":1,"new_bytes":1},{"name":"app-data","files":1,"bytes":2,"new_bytes":0},`+
		`{"name":"databases","files":2,"bytes":3,"new_bytes":3},{"name":"certificates","files":1,"bytes":1,"new_bytes":1}]`, 0))
	if r := st.Runs[0]; len(r.Parts) != 4 || r.Parts[2].Name != "databases" {
		t.Fatalf("apart: %+v", r)
	}
	// No progress yet: null.
	if st := status(`null`); st.Running == nil || st.Running.Progress != nil {
		t.Fatalf("%+v", st.Running)
	}
	// Progress that makes no sense is dropped, the run under way stays.
	for _, bad := range []string{
		`{"part":"photos","done":[],"files":1,"bytes":1,"new_bytes":1,"uploaded":1,"updated_at":"2026-11-28T03:00:05Z"}`,
		`{"part":"mail","done":[],"files":1,"bytes":1,"new_bytes":1,"uploaded":1,"updated_at":"2026-11-28T03:00:05Z"}`,
		`{"part":"sites","done":["sites"],"files":1,"bytes":1,"new_bytes":1,"uploaded":1,"updated_at":"2026-11-28T03:00:05Z"}`,
		`{"part":"sites","done":["panel","panel"],"files":1,"bytes":1,"new_bytes":1,"uploaded":1,"updated_at":"2026-11-28T03:00:05Z"}`,
		`{"part":"sites","done":["x"],"files":1,"bytes":1,"new_bytes":1,"uploaded":1,"updated_at":"2026-11-28T03:00:05Z"}`,
		`{"part":"sites","done":[],"files":-1,"bytes":1,"new_bytes":1,"uploaded":1,"updated_at":"2026-11-28T03:00:05Z"}`,
		`{"part":"sites","done":[],"files":1,"bytes":1,"new_bytes":1,"uploaded":-1,"updated_at":"2026-11-28T03:00:05Z"}`,
		`{"part":"sites","done":[],"files":1,"bytes":1,"new_bytes":1,"uploaded":1}`,
	} {
		if st := status(bad); st.Running == nil || st.Running.Progress != nil {
			t.Errorf("kept %s", bad)
		}
	}
	// Part sizes that make no sense are dropped, the run stays.
	for _, bad := range []string{
		`[{"name":"x","files":1,"bytes":1,"new_bytes":1}]`,
		`[{"name":"sites","files":1,"bytes":1,"new_bytes":1},{"name":"panel","files":1,"bytes":1,"new_bytes":1}]`,
		`[{"name":"sites","files":1,"bytes":1,"new_bytes":1},{"name":"sites","files":1,"bytes":1,"new_bytes":1}]`,
		`[{"name":"sites","files":-1,"bytes":1,"new_bytes":1}]`,
		`[{"name":"databases","files":1,"bytes":1,"new_bytes":1},{"name":"app-data","files":1,"bytes":1,"new_bytes":1}]`,
	} {
		if st := status(`null`, run(bad, -3)); len(st.Runs) != 1 || st.Runs[0].Parts != nil || st.Runs[0].ExcludedSites != 0 {
			t.Errorf("kept %s: %+v", bad, st.Runs)
		}
	}
}

func jsonInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDropRetiredParts(t *testing.T) {
	if DropRetiredParts(nil) != nil {
		t.Fatal("nil must stay nil")
	}
	in := []string{"panel", "mail", "sites"}
	if got := DropRetiredParts(in); !slices.Equal(got, []string{"panel", "sites"}) || !slices.Equal(in, []string{"panel", "mail", "sites"}) {
		t.Fatalf("%v %v", got, in)
	}
}
