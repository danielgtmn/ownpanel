package sched

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Scheduling between mailboxes (G5b-1a).

func orgDir(t *testing.T) *directory.Directory {
	t.Helper()
	return directory.New(&config.Config{
		Hostname: "mail.example.net",
		Domains:  []config.Domain{{Name: "example.org", Organisation: "acme"}, {Name: "example.de", Organisation: "acme"}, {Name: "other.test"}},
		Mailboxes: []config.Mailbox{
			{StorageID: mailtest.ID('a'), Address: "alice@example.org"},
			{StorageID: mailtest.ID('b'), Address: "bob@example.org"},
			{StorageID: mailtest.ID('c'), Address: "carol@example.de"},
			{StorageID: mailtest.ID('d'), Address: "dave@other.test"},
		},
		Aliases: []config.Alias{
			{Address: "info@example.org", Targets: []string{"alice@example.org"}},
			{Address: "robert@example.org", Targets: []string{"bob@example.org"}},
			{Address: "all@example.org", Targets: []string{"alice@example.org", "bob@example.org"}},
		},
	})
}

func TestInternalResolution(t *testing.T) {
	dir := orgDir(t)
	alice, _ := dir.Mailbox("alice@example.org")
	for addr, want := range map[string]byte{
		"bob@example.org":    'b',
		"robert@example.org": 'b', // an alias of bob alone
		"carol@example.de":   'c', // another domain of the organisation
		"dave@other.test":    0,   // another organisation
		"info@example.org":   0,   // alice herself
		"alice@example.org":  0,
		"all@example.org":    0, // a group
		"friend@remote.test": 0,
		"nobody@example.org": 0,
	} {
		m := Internal(dir, alice, addr)
		switch {
		case want == 0 && m != nil:
			t.Errorf("%s: %s", addr, m.Address)
		case want != 0 && (m == nil || m.StorageID != mailtest.ID(want)):
			t.Errorf("%s: %v", addr, m)
		}
	}
	if !Own(dir, alice, "info@example.org") || Own(dir, alice, "bob@example.org") {
		t.Error("own addresses")
	}
}

func TestPlanInternal(t *testing.T) {
	dir := orgDir(t)
	alice, _ := dir.Mailbox("alice@example.org")
	cur := parse(t, event(attBob+attOut+"ATTENDEE:mailto:info@example.org\nATTENDEE:mailto:dave@other.test\n"))
	plan := PlanOrganizer(nil, cur, now)
	ip := PlanInternal(dir, alice, nil, cur, plan, now)
	if got := ip.Recipients(); !slices.Equal(got, []string{"bob@example.org"}) || !ip.Request[0].Create || !ip.Request[0].Announce {
		t.Fatalf("internal %+v", ip)
	}
	// Mail goes to the outside and the other organisation only.
	plan.Keep(func(a string) bool { return Internal(dir, alice, a) == nil && !Own(dir, alice, a) })
	if got := plan.Recipients(); !slices.Equal(got, []string{"friend@remote.test", "dave@other.test"}) {
		t.Fatalf("mailed %v", got)
	}
	// A silent change: no new copies.
	next := parse(t, event(attBob+attOut+"DESCRIPTION:more\n"))
	ip = PlanInternal(dir, alice, cur, next, PlanOrganizer(cur, next, now), now)
	if len(ip.Request) != 1 || ip.Request[0].Create || ip.Request[0].Announce {
		t.Fatalf("silent %+v", ip)
	}
	// Cancelled: announced, no new copies.
	off := parse(t, event(attBob+attOut+"DESCRIPTION:more\nSTATUS:CANCELLED\n"))
	ip = PlanInternal(dir, alice, next, off, PlanOrganizer(next, off, now), now)
	if len(ip.Request) != 1 || ip.Request[0].Create || !ip.Request[0].Announce {
		t.Fatalf("cancelled %+v", ip)
	}
	// Nothing the copies show changed: nothing.
	same := parse(t, strings.Replace(event(attBob+attOut+"DESCRIPTION:more\n"), "DTSTAMP:20261101T000000Z", "DTSTAMP:20261102T000000Z", 1))
	if ip := PlanInternal(dir, alice, next, same, PlanOrganizer(next, same, now), now); !ip.Empty() {
		t.Fatalf("unchanged %+v", ip)
	}
	// Bob removed: his copy is cancelled.
	gone := parse(t, event(attOut))
	ip = PlanInternal(dir, alice, cur, gone, PlanOrganizer(cur, gone, now), now)
	if len(ip.Cancel) != 1 || ip.Cancel[0].Address != "bob@example.org" || !ip.Cancel[0].Announce {
		t.Fatalf("removed %+v", ip)
	}
	jobs, err := ip.Jobs(alice.StorageID, alice.StorageID, "ev1@example.org", gone)
	if err != nil || len(jobs) != 1 || jobs[0].Method != MethodCancel || !strings.Contains(string(jobs[0].Body), "STATUS:CANCELLED") {
		t.Fatalf("jobs %+v %v", jobs, err)
	}
	// Deleted: every copy cancelled.
	ip = PlanInternal(dir, alice, cur, nil, PlanOrganizer(cur, nil, now), now)
	if len(ip.Cancel) != 1 || len(ip.Request) != 0 {
		t.Fatalf("deleted %+v", ip)
	}
	// SCHEDULE-AGENT=CLIENT on the attendee: neither delivered nor mailed.
	client := parse(t, event("ATTENDEE;SCHEDULE-AGENT=CLIENT:mailto:bob@example.org\n"))
	if ip := PlanInternal(dir, alice, nil, client, PlanOrganizer(nil, client, now), now); !ip.Empty() {
		t.Fatalf("client-scheduled %+v", ip)
	}
	// Too large to copy.
	big := parse(t, event(attBob+"DESCRIPTION:"+strings.Repeat("x", MaxCopyBytes)+"\n"))
	ip = PlanInternal(dir, alice, nil, big, PlanOrganizer(nil, big, now), now)
	if _, err := ip.Jobs(alice.StorageID, alice.StorageID, "ev1@example.org", big); err != storage.ErrSchedBody {
		t.Fatalf("large: %v", err)
	}
}

const series = `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//test//EN
BEGIN:VTIMEZONE
TZID:Europe/Berlin
BEGIN:STANDARD
DTSTART:19701025T030000
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
END:STANDARD
END:VTIMEZONE
BEGIN:VEVENT
UID:s1
DTSTAMP:20261101T000000Z
DTSTART;TZID=Europe/Berlin:20261201T100000
DTEND;TZID=Europe/Berlin:20261201T110000
RRULE:FREQ=WEEKLY;COUNT=10
SUMMARY:Series
ORGANIZER:mailto:alice@example.org
ATTENDEE;PARTSTAT=ACCEPTED;SCHEDULE-STATUS=2.0;X-OWNPANEL-REPLY-STAMP=20261101T000000Z:mailto:bob@example.org
ATTENDEE;SCHEDULE-STATUS=1.2:mailto:carol@example.de
ATTACH;VALUE=BINARY;ENCODING=BASE64:aGVsbG8=
ATTACH:https://example.org/a.pdf
X-OWNPANEL-REPLY-OVERRIDE:1
BEGIN:VALARM
ACTION:DISPLAY
DESCRIPTION:alice's alarm
TRIGGER:-PT10M
END:VALARM
END:VEVENT
BEGIN:VEVENT
UID:s1
DTSTAMP:20261101T000000Z
RECURRENCE-ID;TZID=Europe/Berlin:20261208T100000
DTSTART;TZID=Europe/Berlin:20261208T120000
DTEND;TZID=Europe/Berlin:20261208T130000
SUMMARY:Series, moved
ORGANIZER:mailto:alice@example.org
ATTENDEE:mailto:carol@example.de
END:VEVENT
BEGIN:VEVENT
UID:s1
DTSTAMP:20261101T000000Z
RECURRENCE-ID;TZID=Europe/Berlin:20261215T100000
DTSTART;TZID=Europe/Berlin:20261215T100000
DTEND;TZID=Europe/Berlin:20261215T110000
SUMMARY:Series, with dave
ORGANIZER:mailto:alice@example.org
ATTENDEE:mailto:bob@example.org
ATTENDEE:mailto:dave@other.test
END:VEVENT
END:VCALENDAR
`

func TestCopyFor(t *testing.T) {
	org := parse(t, series)
	bob := string(Encode(CopyFor(org, "bob@example.org")))
	// Bob is on the master and one override; the override without him is
	// an EXDATE.
	mustHave(t, bob, "EXDATE;TZID=Europe/Berlin:20261208T100000", "SUMMARY:Series, with dave", "ATTACH:https://example.org/a.pdf", "BEGIN:VTIMEZONE")
	for _, bad := range []string{"Series, moved", "SCHEDULE-STATUS", "X-OWNPANEL", "VALARM", "aGVsbG8=", "METHOD"} {
		if strings.Contains(bob, bad) {
			t.Errorf("bob's copy has %q:\n%s", bad, bob)
		}
	}
	// Dave only on one occurrence: only that override.
	dave := string(Encode(CopyFor(org, "dave@other.test")))
	if strings.Count(dave, "BEGIN:VEVENT") != 1 || !strings.Contains(dave, "with dave") || strings.Contains(dave, "RRULE") {
		t.Fatalf("dave's copy:\n%s", dave)
	}
	if CopyFor(org, "nobody@example.org") != nil {
		t.Error("copy for someone not invited")
	}
}

func mustHave(t *testing.T, s string, want ...string) {
	t.Helper()
	s = strings.ReplaceAll(s, "\r\n ", "")
	for _, w := range want {
		if !strings.Contains(s, w) {
			t.Fatalf("lacks %q:\n%s", w, s)
		}
	}
}

func TestMergeCopy(t *testing.T) {
	org := parse(t, series)
	in := CopyFor(org, "bob@example.org")
	stored := CopyFor(org, "bob@example.org")
	m := master(stored)
	// Bob's own data: an answer, an alarm, TRANSP, a category, an X-
	// property, a declined occurrence, an override for his own answer.
	attendeeIn(m, "bob@example.org").Params.Set(ParamPartStat, "TENTATIVE")
	m.Props.SetText("TRANSP", "TRANSPARENT")
	m.Props.SetText("CATEGORIES", "Mine")
	m.Props.SetText("X-BOB", "1")
	m.Props.Get("ORGANIZER").Params.Set(ParamScheduleStatus, "2.0")
	m.Children = append(m.Children, parse(t, "BEGIN:VCALENDAR\nBEGIN:VALARM\nACTION:DISPLAY\nDESCRIPTION:bob\nTRIGGER:-PT5M\nEND:VALARM\nEND:VCALENDAR\n").Children[0])
	declined := propWith("EXDATE", "Europe/Berlin", "20261222T100000")
	declined.Params.Set(paramDeclined, "TRUE")
	m.Props["EXDATE"] = append(m.Props.Values("EXDATE"), *declined)
	ov := cloneComp(m)
	ov.Children = nil
	ov.Props.Del("RRULE")
	ov.Props.Del("EXDATE")
	ov.Props.Set(propWith("RECURRENCE-ID", "Europe/Berlin", "20261229T100000"))
	attendeeIn(ov, "bob@example.org").Params.Set(ParamPartStat, "DECLINED")
	stored.Children = append(stored.Children, ov)

	got := string(Encode(MergeCopy(stored, in, "bob@example.org")))
	mustHave(t, got, "PARTSTAT=TENTATIVE", "TRANSP:TRANSPARENT", "CATEGORIES:Mine", "X-BOB;VALUE=TEXT:1", "DESCRIPTION:bob", "ORGANIZER;SCHEDULE-STATUS=2.0",
		"EXDATE;TZID=Europe/Berlin;X-OWNPANEL-DECLINED=TRUE:20261222T100000", "RECURRENCE-ID;TZID=Europe/Berlin:20261229T100000", "PARTSTAT=DECLINED")
	// A reschedule: the organiser's answer wins, the attendee's overrides
	// go; the EXDATE stays while the series is the same.
	setSeq(master(in), 1)
	got = string(Encode(MergeCopy(stored, in, "bob@example.org")))
	if strings.Contains(got, "TENTATIVE") || strings.Contains(got, "20261229T100000") {
		t.Fatalf("rescheduled:\n%s", got)
	}
	mustHave(t, got, "EXDATE;TZID=Europe/Berlin;X-OWNPANEL-DECLINED=TRUE:20261222T100000")
	// A new rule: the attendee's EXDATEs may name occurrences that are
	// gone; dropped.
	master(in).Props.SetText("RRULE", "FREQ=DAILY;COUNT=3")
	if got = string(Encode(MergeCopy(stored, in, "bob@example.org"))); strings.Contains(got, "20261222T100000") {
		t.Fatalf("EXDATE of another series kept:\n%s", got)
	}
}

func propWith(name, tzid, value string) *ical.Prop {
	p := ical.NewProp(name)
	p.Params.Set("TZID", tzid)
	p.Value = value
	return p
}

func TestCancelAndRefreshCopy(t *testing.T) {
	org := parse(t, event(attBob+attCarol+"SEQUENCE:2\n"))
	copy := CopyFor(org, "bob@example.org")
	msg := cancelMessage(org, nil, now)
	if !CancelCopy(copy, msg) || !Cancelled(copy) || maxSeq(copy) != 3 {
		t.Fatalf("cancelled:\n%s", Encode(copy))
	}
	if CancelCopy(copy, msg) {
		t.Error("cancelled twice")
	}
	// Refresh changes other attendees' PARTSTAT only.
	copy = CopyFor(org, "bob@example.org")
	attendeeIn(master(copy), "bob@example.org").Params.Set(ParamPartStat, "ACCEPTED")
	before := Encode(clone(copy))
	attendeeIn(master(org), "carol@example.de").Params.Set(ParamPartStat, "DECLINED")
	attendeeIn(master(org), "carol@example.de").Params.Set(ParamScheduleStatus, "2.0")
	attendeeIn(master(org), "bob@example.org").Params.Set(ParamPartStat, "NEEDS-ACTION")
	master(org).Props.SetText("SUMMARY", "Changed")
	if !RefreshCopy(copy, org, "bob@example.org") {
		t.Fatal("nothing refreshed")
	}
	got := string(Encode(copy))
	mustHave(t, got, "PARTSTAT=DECLINED:mailto:carol@example.de", "PARTSTAT=ACCEPTED:mailto:bob@example.org", "SUMMARY:Planning")
	if strings.Contains(got, "SCHEDULE-STATUS") {
		t.Error("status on an attendee of a copy")
	}
	if !OnlyOthersAnswers(parse(t, string(before)), copy, "bob@example.org") {
		t.Error("a refresh counted as a real change")
	}
	master(copy).Props.SetText("SUMMARY", "x")
	if OnlyOthersAnswers(parse(t, string(before)), copy, "bob@example.org") {
		t.Error("a real change counted as answers only")
	}
}

func TestAttendeeSide(t *testing.T) {
	own := func(a string) bool { return a == "bob@example.org" }
	stored := parse(t, event(attBob+attCarol+"SEQUENCE:2\n"))
	cur := parse(t, strings.Replace(event(strings.Replace(attBob, "NEEDS-ACTION", "ACCEPTED", 1)+"ATTENDEE;PARTSTAT=ACCEPTED:mailto:carol@example.de\n"+"SEQUENCE:7\n"),
		"ATTENDEE;PARTSTAT=ACCEPTED:mailto:alice@example.org", "ATTENDEE;PARTSTAT=DECLINED:mailto:alice@example.org", 1))
	if !ResetSequence(stored, cur) || maxSeq(cur) != 2 {
		t.Fatal("SEQUENCE not reset")
	}
	if !ReconcileAttendee(stored, cur, own) {
		t.Fatal("others' answers not reconciled")
	}
	got := string(Encode(cur))
	mustHave(t, got, "PARTSTAT=ACCEPTED:mailto:alice@example.org", "CN=Bob;PARTSTAT=ACCEPTED", "PARTSTAT=NEEDS-ACTION:mailto:carol@example.de")
	// Reset, the answer is an answer (not an organiser's update).
	reply, me := PlanAttendee(stored, cur, own, now)
	if reply == nil || me != "bob@example.org" {
		t.Fatal("no answer after the reset")
	}
	// SCHEDULE-FORCE-SEND=REPLY answers again.
	again := parse(t, strings.Replace(string(Encode(cur)), "ORGANIZER;CN=Alice:", "ORGANIZER;CN=Alice;SCHEDULE-FORCE-SEND=REPLY:", 1))
	if r, _ := PlanAttendee(cur, again, own, now); r == nil {
		t.Fatal("forced answer not sent")
	}
	if !DropForceReply(again) || strings.Contains(string(Encode(again)), "FORCE-SEND") {
		t.Fatal("SCHEDULE-FORCE-SEND stored")
	}
}

func TestExdateDeclines(t *testing.T) {
	own := func(a string) bool { return a == "bob@example.org" }
	old := parse(t, series)
	cur := parse(t, strings.Replace(series, "RRULE:FREQ=WEEKLY;COUNT=10", "RRULE:FREQ=WEEKLY;COUNT=10\nEXDATE;TZID=Europe/Berlin:20261222T100000", 1))
	reply, _ := PlanAttendee(old, cur, own, now)
	if reply == nil {
		t.Fatal("no answer for the EXDATE")
	}
	got := string(Encode(reply.Cal))
	mustHave(t, got, "RECURRENCE-ID;TZID=Europe/Berlin:20261222T100000", "PARTSTAT=DECLINED")
	if strings.Contains(got[strings.Index(got, "BEGIN:VEVENT"):], "DTSTART") {
		t.Errorf("occurrence answer with the series' start:\n%s", got)
	}
}

func TestRefreshJobLimits(t *testing.T) {
	var many strings.Builder
	var boxes []config.Mailbox
	for i := 0; i < MaxRefreshAttendees+1; i++ {
		a := fmt.Sprintf("p%d@example.org", i)
		fmt.Fprintf(&many, "ATTENDEE:mailto:%s\n", a)
		boxes = append(boxes, config.Mailbox{StorageID: fmt.Sprintf("%032x", i+1), Address: a})
	}
	alice := config.Mailbox{StorageID: mailtest.ID('a'), Address: "alice@example.org"}
	dir := directory.New(&config.Config{Hostname: "h", Domains: []config.Domain{{Name: "example.org", Organisation: "acme"}},
		Mailboxes: append([]config.Mailbox{alice}, boxes...)})
	if j := RefreshJob(dir, &alice, parse(t, event(many.String())), "p0@example.org"); j != nil {
		t.Fatalf("refresh for %d attendees", MaxRefreshAttendees+1)
	}
	two := "ATTENDEE:mailto:p0@example.org\nATTENDEE:mailto:p1@example.org\n"
	if j := RefreshJob(dir, &alice, parse(t, event(two)), "p0@example.org"); len(j) != 1 || j[0].Kind != storage.SchedRefresh {
		t.Fatalf("refresh %+v", j)
	}
	if j := RefreshJob(dir, &alice, parse(t, event("ATTENDEE:mailto:p0@example.org\n")), "p0@example.org"); j != nil {
		t.Fatal("refresh with nobody else to tell")
	}
}

// The reviewer's case: EXDATEs in a copy are the organiser's unless the
// attendee added them; an occurrence the organiser restores shows again,
// and one the attendee is invited to again is not also excluded.
func TestMergeCopyExdates(t *testing.T) {
	withEx := strings.Replace(series, "RRULE:FREQ=WEEKLY;COUNT=10", "RRULE:FREQ=WEEKLY;COUNT=10\nEXDATE;TZID=Europe/Berlin:20261222T100000", 1)
	org := parse(t, withEx)
	stored := CopyFor(org, "bob@example.org")
	// Bob declines the occurrence of 29 December by an EXDATE in his copy.
	mine := clone(stored)
	master(mine).Props["EXDATE"] = append(master(mine).Props.Values("EXDATE"), *propWith("EXDATE", "Europe/Berlin", "20261229T100000"))
	if !MarkAttendeeExdates(stored, mine) {
		t.Fatal("nothing marked")
	}
	got := string(Encode(mine))
	mustHave(t, got, "EXDATE;TZID=Europe/Berlin;X-OWNPANEL-DECLINED=TRUE:20261229T100000", "EXDATE;TZID=Europe/Berlin:20261222T100000")
	// A program dropping the mark later keeps it marked.
	again := parse(t, strings.ReplaceAll(got, ";X-OWNPANEL-DECLINED=TRUE", ""))
	if !MarkAttendeeExdates(mine, again) || !strings.Contains(string(Encode(again)), "X-OWNPANEL-DECLINED=TRUE:20261229T100000") {
		t.Fatal("mark lost")
	}
	// The organiser restores 22 December and invites bob to an override on
	// 29 December.
	restored := parse(t, strings.Replace(series, "END:VCALENDAR", `BEGIN:VEVENT
UID:s1
DTSTAMP:20261101T000000Z
RECURRENCE-ID;TZID=Europe/Berlin:20261229T100000
DTSTART;TZID=Europe/Berlin:20261229T140000
DTEND;TZID=Europe/Berlin:20261229T150000
SUMMARY:Series, later
ORGANIZER:mailto:alice@example.org
ATTENDEE:mailto:bob@example.org
END:VEVENT
END:VCALENDAR`, 1))
	merged := string(Encode(MergeCopy(mine, CopyFor(restored, "bob@example.org"), "bob@example.org")))
	if strings.Contains(merged, "20261222T100000") {
		t.Errorf("an occurrence the organiser restored stays excluded:\n%s", merged)
	}
	if strings.Contains(merged, "EXDATE;TZID=Europe/Berlin;X-OWNPANEL-DECLINED=TRUE:20261229T100000") || !strings.Contains(merged, "Series, later") {
		t.Errorf("override and EXDATE for the same occurrence:\n%s", merged)
	}
	// Without the override, bob's own EXDATE stays.
	plain := string(Encode(MergeCopy(mine, CopyFor(parse(t, series), "bob@example.org"), "bob@example.org")))
	mustHave(t, plain, "X-OWNPANEL-DECLINED=TRUE:20261229T100000")
}

func TestReplyJobBodyBounded(t *testing.T) {
	alice := &config.Mailbox{StorageID: mailtest.ID('a'), Address: "alice@example.org"}
	own := func(a string) bool { return a == "bob@example.org" }
	old := parse(t, event(attBob))
	big := parse(t, event(strings.Replace(attBob, "NEEDS-ACTION", "ACCEPTED", 1)+"DESCRIPTION:"+strings.Repeat("x", 100000)+"\n"))
	reply, _ := PlanAttendee(old, big, own, now)
	j := ReplyJob(*reply, alice, "alice@example.org", mailtest.ID('b'), mailtest.ID('c'), "carol@example.de")
	body := string(j.Body)
	if len(body) > 1000 || strings.Contains(body, "xxxx") || strings.Contains(body, "SUMMARY") || strings.Contains(body, "DTSTART") {
		t.Fatalf("reply body (%d bytes):\n%s", len(body), body)
	}
	mustHave(t, body, "UID:ev1@example.org", "PARTSTAT=ACCEPTED", "SENT-BY=\"mailto:carol@example.de\"", "ORGANIZER:mailto:alice@example.org", "DTSTAMP:")
	// A newer answer for the master and an older one for an occurrence are
	// joined; the newer master answer wins.
	occ := parse(t, "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\nMETHOD:REPLY\nBEGIN:VEVENT\nUID:ev1@example.org\nRECURRENCE-ID:20261208T100000Z\nDTSTAMP:20261101T000000Z\nATTENDEE;PARTSTAT=DECLINED:mailto:bob@example.org\nEND:VEVENT\nBEGIN:VEVENT\nUID:ev1@example.org\nDTSTAMP:20261101T000000Z\nATTENDEE;PARTSTAT=TENTATIVE:mailto:bob@example.org\nEND:VEVENT\nEND:VCALENDAR\n")
	merged := string(j.Coalesce(Encode(occ)))
	if strings.Count(merged, "BEGIN:VEVENT") != 2 || strings.Contains(merged, "TENTATIVE") || !strings.Contains(merged, "PARTSTAT=DECLINED") {
		t.Fatalf("merged:\n%s", merged)
	}
}
