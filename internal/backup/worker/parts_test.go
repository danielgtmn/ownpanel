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
		{[]string{"mail"}, []string{"panel", "mail"}},
		{[]string{"certificates", "panel", "sites", "sites"}, []string{"panel", "sites", "certificates"}},
	} {
		got, err := NormalizeParts(c.in)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%v: %v %v", c.in, got, err)
		}
	}
	if _, err := NormalizeParts([]string{"mail", "photos"}); err == nil || !strings.Contains(err.Error(), `"photos" is not a part`) {
		t.Fatalf("unknown part: %v", err)
	}
	for repo, part := range map[string]string{"ownpanel.db": "panel", "secret.key": "panel", "sites": "sites",
		"caddy": "certificates", "mail-tls": "certificates", "mail": "mail", "other": ""} {
		if PartOf(repo) != part {
			t.Errorf("PartOf(%s) = %q", repo, PartOf(repo))
		}
	}
}

func TestJobPartsAndExclusions(t *testing.T) {
	j := job()
	j.Targets[0].Parts = []string{"panel", "mail"}
	j.ExcludeSites = []string{"blog", "shop-2"}
	j.ExcludeMailboxes = []string{strings.Repeat("ab", 16)}
	if err := j.Validate(); err != nil {
		t.Fatal(err)
	}
	b := box(t)
	sealed, err := SealJob(b, j)
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenJob(b, sealed)
	if err != nil || !slices.Equal(got.Targets[0].Parts, j.Targets[0].Parts) || !slices.Equal(got.ExcludeSites, j.ExcludeSites) ||
		!slices.Equal(got.ExcludeMailboxes, j.ExcludeMailboxes) {
		t.Fatalf("%+v %v", got, err)
	}
	// A job without parts (an older panel's) backs up everything.
	if j := job(); j.Validate() != nil || !HasPart(j.Targets[0].Parts, PartSites) {
		t.Fatal("no parts")
	}
	for name, change := range map[string]func(*Job){
		"no panel":        func(j *Job) { j.Targets[0].Parts = []string{"mail"} },
		"unknown part":    func(j *Job) { j.Targets[0].Parts = []string{"panel", "x"} },
		"out of order":    func(j *Job) { j.Targets[0].Parts = []string{"panel", "mail", "sites"} },
		"repeated part":   func(j *Job) { j.Targets[0].Parts = []string{"panel", "mail", "mail"} },
		"empty parts":     func(j *Job) { j.Targets[0].Parts = []string{} },
		"site path":       func(j *Job) { j.ExcludeSites = []string{"../etc"} },
		"site slash":      func(j *Job) { j.ExcludeSites = []string{"a/b"} },
		"site twice":      func(j *Job) { j.ExcludeSites = []string{"a", "a"} },
		"bad storage id":  func(j *Job) { j.ExcludeMailboxes = []string{"ABCDEF"} },
		"storage path":    func(j *Job) { j.ExcludeMailboxes = []string{"../" + strings.Repeat("a", 29)} },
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
	good := `{"part":"mail","done":["panel","sites"],"files":10,"bytes":100,"new_bytes":5,"uploaded":3,"updated_at":"2026-11-28T03:00:05Z"}`
	st := status(good, run(`[{"name":"panel","files":2,"bytes":20,"new_bytes":20},{"name":"mail","files":8,"bytes":80,"new_bytes":0}]`, 2))
	p := st.Running.Progress
	if p == nil || p.Part != "mail" || !slices.Equal(p.Done, []string{"panel", "sites"}) || p.Files != 10 || !p.UpdatedAt.Equal(now) {
		t.Fatalf("progress %+v", p)
	}
	if r := st.Runs[0]; len(r.Parts) != 2 || r.Parts[1].Name != "mail" || r.ExcludedSites != 2 {
		t.Fatalf("run %+v", r)
	}
	// The data of apps and the databases are counted apart.
	st = status(`null`, run(`[{"name":"sites","files":1,"bytes":1,"new_bytes":1},{"name":"app-data","files":1,"bytes":2,"new_bytes":0},`+
		`{"name":"databases","files":2,"bytes":3,"new_bytes":3},{"name":"mail","files":1,"bytes":1,"new_bytes":1}]`, 0))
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
		`{"part":"mail","done":["mail"],"files":1,"bytes":1,"new_bytes":1,"uploaded":1,"updated_at":"2026-11-28T03:00:05Z"}`,
		`{"part":"mail","done":["panel","panel"],"files":1,"bytes":1,"new_bytes":1,"uploaded":1,"updated_at":"2026-11-28T03:00:05Z"}`,
		`{"part":"mail","done":["x"],"files":1,"bytes":1,"new_bytes":1,"uploaded":1,"updated_at":"2026-11-28T03:00:05Z"}`,
		`{"part":"mail","done":[],"files":-1,"bytes":1,"new_bytes":1,"uploaded":1,"updated_at":"2026-11-28T03:00:05Z"}`,
		`{"part":"mail","done":[],"files":1,"bytes":1,"new_bytes":1,"uploaded":-1,"updated_at":"2026-11-28T03:00:05Z"}`,
		`{"part":"mail","done":[],"files":1,"bytes":1,"new_bytes":1,"uploaded":1}`,
	} {
		if st := status(bad); st.Running == nil || st.Running.Progress != nil {
			t.Errorf("kept %s", bad)
		}
	}
	// Part sizes that make no sense are dropped, the run stays.
	for _, bad := range []string{
		`[{"name":"x","files":1,"bytes":1,"new_bytes":1}]`,
		`[{"name":"mail","files":1,"bytes":1,"new_bytes":1},{"name":"panel","files":1,"bytes":1,"new_bytes":1}]`,
		`[{"name":"mail","files":1,"bytes":1,"new_bytes":1},{"name":"mail","files":1,"bytes":1,"new_bytes":1}]`,
		`[{"name":"mail","files":-1,"bytes":1,"new_bytes":1}]`,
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
