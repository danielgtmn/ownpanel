package sched

import (
	"strings"
	"testing"
	"time"
)

// Overrides the server makes for answers to single occurrences (G5b-1b).

// occurrenceReply is bob's answer to the occurrence of rid.
func occurrenceReply(rid, partstat, stamp string) string {
	return `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//test//EN
METHOD:REPLY
BEGIN:VEVENT
UID:ev1@example.org
RECURRENCE-ID:` + rid + `
DTSTAMP:` + stamp + `
SEQUENCE:0
ORGANIZER:mailto:alice@example.org
ATTENDEE;PARTSTAT=` + partstat + `:mailto:bob@example.org
END:VEVENT
END:VCALENDAR
`
}

const weeklyRule = "RRULE:FREQ=WEEKLY;COUNT=4\n"

func TestReplyMakesOverride(t *testing.T) {
	stored := parse(t, event(weeklyRule+attBob+attOut))
	if !ApplyReply(stored, parse(t, occurrenceReply("20261208T100000Z", "DECLINED", "20261202T000000Z")), "bob@example.org", later) {
		t.Fatal("answer to one occurrence not applied")
	}
	ev := events(stored)
	if len(ev) != 2 || !marked(ev[1]) || marked(ev[0]) {
		t.Fatalf("components %d", len(ev))
	}
	ov := ev[1]
	for name, want := range map[string]string{"RECURRENCE-ID": "20261208T100000Z", "DTSTART": "20261208T100000Z", "DURATION": "PT3600S", "SUMMARY": "Planning"} {
		if got := propText(ov, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if ov.Props.Get("RRULE") != nil || ov.Props.Get("DTEND") != nil {
		t.Error("the override kept the rule or DTEND")
	}
	if partStat(attendeeIn(ov, "bob@example.org")) != "DECLINED" || partStat(attendeeIn(ev[0], "bob@example.org")) != "NEEDS-ACTION" {
		t.Error("answers")
	}
	if partStat(attendeeIn(ov, "friend@remote.test")) != "NEEDS-ACTION" {
		t.Error("another attendee's answer changed")
	}
	// The mark never leaves the server.
	if strings.Contains(string(Encode(CopyFor(stored, "bob@example.org"))), "X-OWNPANEL") {
		t.Error("mark in the copy")
	}
	p := PlanOrganizer(nil, stored, now)
	if strings.Contains(string(Encode(p.Messages[0].Cal)), "X-OWNPANEL") {
		t.Error("mark in a message")
	}
	// Answering again changes the override, makes no second one.
	if !ApplyReply(stored, parse(t, occurrenceReply("20261208T100000Z", "TENTATIVE", "20261203T000000Z")), "bob@example.org", later) || len(events(stored)) != 2 {
		t.Fatal("second answer")
	}
}

func TestReplyMakesNoOverride(t *testing.T) {
	for name, tc := range map[string]struct{ event, rid, partstat string }{
		"no such occurrence": {weeklyRule + attBob, "20261209T100000Z", "DECLINED"},
		"after the last":     {weeklyRule + attBob, "20261229T100000Z", "DECLINED"},
		"excluded":           {weeklyRule + "EXDATE:20261208T100000Z\n" + attBob, "20261208T100000Z", "DECLINED"},
		"no recurrence":      {attBob, "20261201T100000Z", "DECLINED"},
		"the series' answer": {weeklyRule + attBob, "20261208T100000Z", "NEEDS-ACTION"},
		"not invited":        {weeklyRule + attOut, "20261208T100000Z", "DECLINED"},
	} {
		stored := parse(t, event(tc.event))
		if ApplyReply(stored, parse(t, occurrenceReply(tc.rid, tc.partstat, "20261202T000000Z")), "bob@example.org", later) || len(events(stored)) != 1 {
			t.Errorf("%s: override made", name)
		}
	}
}

func TestReplyOverrideLimit(t *testing.T) {
	stored := parse(t, event("RRULE:FREQ=DAILY;COUNT=200\n"+attBob))
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= MaxReplyOverrides; i++ {
		rid := start.AddDate(0, 0, i).Format(stampFormat)
		if changed, refused := applyReply(stored, parse(t, occurrenceReply(rid, "DECLINED", "20261202T000000Z")), "bob@example.org", later); len(changed) == 0 || refused {
			t.Fatalf("override %d not made", i)
		}
	}
	rid := start.AddDate(0, 0, MaxReplyOverrides+1).Format(stampFormat)
	if changed, refused := applyReply(stored, parse(t, occurrenceReply(rid, "DECLINED", "20261202T000000Z")), "bob@example.org", later); len(changed) > 0 || !refused {
		t.Fatal("more overrides than allowed")
	}
	// An override that exists still takes answers.
	if changed, refused := applyReply(stored, parse(t, occurrenceReply(start.AddDate(0, 0, 1).Format(stampFormat), "ACCEPTED", "20261203T000000Z")),
		"bob@example.org", later); len(changed) == 0 || refused {
		t.Fatal("answer to an existing override")
	}
}

func TestReconcileServerOverrides(t *testing.T) {
	answered := func() string {
		stored := parse(t, event(weeklyRule+attBob))
		ApplyReply(stored, parse(t, occurrenceReply("20261208T100000Z", "DECLINED", "20261202T000000Z")), "bob@example.org", later)
		return string(Encode(stored))
	}
	stored := parse(t, answered())
	// A program that never read the answer: the override is put back and
	// nothing counts as a reschedule.
	stale := parse(t, event(weeklyRule+attBob+"DESCRIPTION:x\n"))
	if !Reconcile(stored, stale) || len(events(stale)) != 2 || !marked(events(stale)[1]) {
		t.Fatal("override not put back")
	}
	if p := PlanOrganizer(stored, stale, now); p.Everyone || len(p.Messages) != 0 {
		t.Fatalf("stale write rescheduled: %+v", p)
	}
	if changedSignificantly(parse(t, event(weeklyRule+attBob)), stored) || changedSignificantly(stored, parse(t, event(weeklyRule+attBob))) {
		t.Error("a server-made override counts as a change")
	}
	// A reschedule does not bring it back.
	moved := parse(t, strings.Replace(event(weeklyRule+attBob), "DTSTART:20261201T100000Z", "DTSTART:20261201T090000Z", 1))
	Reconcile(stored, moved)
	if len(events(moved)) != 1 {
		t.Error("override put back into a rescheduled event")
	}
	// The program sends the override with its end written as DTEND: still
	// the server's.
	asRead := strings.Replace(answered(), "DURATION:PT3600S", "DTEND:20261208T110000Z", 1)
	cur := parse(t, strings.Replace(asRead, "X-OWNPANEL-REPLY-OVERRIDE:1\r\n", "", 1))
	Reconcile(stored, cur)
	if !marked(events(cur)[1]) {
		t.Error("the program's spelling of the end took the mark")
	}
	// Moved by the organiser: hers.
	cur = parse(t, strings.Replace(answered(), "DTSTART:20261208T100000Z", "DTSTART:20261208T150000Z", 1))
	Reconcile(stored, cur)
	if marked(events(cur)[1]) {
		t.Error("an override the organiser changed stayed the server's")
	}
	// A mark a program sets elsewhere is dropped.
	cur = parse(t, event(weeklyRule+attBob+"X-OWNPANEL-REPLY-OVERRIDE:1\n"))
	Reconcile(nil, cur)
	if marked(events(cur)[0]) {
		t.Error("a program's mark kept on a new event")
	}
}
