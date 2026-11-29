package sched

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
)

var (
	now   = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	later = time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
)

func parse(t *testing.T, s string) *ical.Calendar {
	t.Helper()
	cal, err := davobj.DecodeCalendar([]byte(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	return cal
}

func event(extra string) string {
	return `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//test//EN
BEGIN:VEVENT
UID:ev1@example.org
DTSTAMP:20261101T000000Z
DTSTART:20261201T100000Z
DTEND:20261201T110000Z
SUMMARY:Planning
ORGANIZER;CN=Alice:mailto:alice@example.org
ATTENDEE;PARTSTAT=ACCEPTED:mailto:alice@example.org
` + extra + `END:VEVENT
END:VCALENDAR
`
}

const (
	attBob   = "ATTENDEE;CN=Bob;PARTSTAT=NEEDS-ACTION:mailto:bob@example.org\n"
	attOut   = "ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:Friend@Remote.test\n"
	attOwn   = "ATTENDEE;SCHEDULE-AGENT=CLIENT:mailto:self@remote.test\n"
	attCarol = "ATTENDEE:mailto:carol@example.de\n"
)

func methods(p Plan) map[string][]string {
	m := map[string][]string{}
	for _, o := range p.Messages {
		m[o.Method] = append(m[o.Method], o.To...)
	}
	return m
}

func TestPlanNewEvent(t *testing.T) {
	cur := parse(t, event(attBob+attOut+attOwn))
	p := PlanOrganizer(nil, cur, now)
	got := methods(p)
	if !slices.Equal(got[MethodRequest], []string{"bob@example.org", "friend@remote.test"}) || len(got) != 1 {
		t.Fatalf("messages %v", got)
	}
	if p.Changes() {
		t.Error("a new event needs no change")
	}
	data := string(Encode(p.Messages[0].Cal))
	for _, want := range []string{"METHOD:REQUEST", "UID:ev1@example.org", "DTSTAMP:20261129T100000Z"} {
		if !strings.Contains(data, want) {
			t.Errorf("message lacks %q:\n%s", want, data)
		}
	}
	if strings.Contains(data, "SCHEDULE-AGENT") {
		t.Errorf("scheduling parameters leave the server:\n%s", data)
	}
}

func TestPlanChanges(t *testing.T) {
	old := parse(t, event(attBob+attOut))
	// Same event: nothing.
	if p := PlanOrganizer(old, parse(t, event(attBob+attOut)), now); len(p.Messages) != 0 {
		t.Fatalf("unchanged: %v", methods(p))
	}
	// A new attendee only: the invitation goes to them alone.
	p := PlanOrganizer(old, parse(t, event(attBob+attOut+attCarol)), now)
	if got := methods(p); !slices.Equal(got[MethodRequest], []string{"carol@example.de"}) || len(got) != 1 || p.Changes() {
		t.Fatalf("added: %v", got)
	}
	// Another summary: everybody, with the sequence raised.
	cur := parse(t, strings.Replace(event(attBob+attOut), "SUMMARY:Planning", "SUMMARY:Planning (moved)", 1))
	p = PlanOrganizer(old, cur, now)
	if got := methods(p); len(got[MethodRequest]) != 2 || !p.Messages[0].Update {
		t.Fatalf("changed: %v", got)
	}
	if !strings.Contains(string(Encode(p.Messages[0].Cal)), "SEQUENCE:1") {
		t.Error("the message lacks the raised sequence")
	}
	p.Apply(cur)
	if seqOf(master(cur)) != 1 {
		t.Errorf("stored sequence %d", seqOf(master(cur)))
	}
	// The program raised it itself: left alone.
	cur = parse(t, strings.Replace(event(attBob+attOut+"SEQUENCE:4\n"), "DTSTART:20261201T100000Z", "DTSTART:20261201T120000Z", 1))
	if p := PlanOrganizer(old, cur, now); p.Changes() {
		t.Error("raised although the program did")
	}
	// An attendee removed: CANCEL to them only.
	p = PlanOrganizer(old, parse(t, event(attBob)), now)
	got := methods(p)
	if !slices.Equal(got[MethodCancel], []string{"friend@remote.test"}) || len(got) != 1 {
		t.Fatalf("removed: %v", got)
	}
	msg := string(Encode(p.Messages[0].Cal))
	if strings.Contains(msg, "bob@example.org") || !strings.Contains(msg, "STATUS:CANCELLED") {
		t.Errorf("cancel to the removed attendee:\n%s", msg)
	}
}

func TestPlanCancelAndDelete(t *testing.T) {
	old := parse(t, event(attBob+attOut))
	cancelled := parse(t, event(attBob+attOut+"STATUS:CANCELLED\n"))
	if got := methods(PlanOrganizer(old, cancelled, now)); len(got[MethodCancel]) != 2 || len(got) != 1 {
		t.Fatalf("cancelled: %v", got)
	}
	if got := methods(PlanOrganizer(old, nil, now)); len(got[MethodCancel]) != 2 {
		t.Fatalf("deleted: %v", got)
	}
	// Deleting what was cancelled before says nothing more.
	if p := PlanOrganizer(cancelled, nil, now); len(p.Messages) != 0 {
		t.Fatalf("deleted after cancelling: %v", methods(p))
	}
	// SCHEDULE-AGENT=CLIENT on the organiser: the program sends itself.
	client := parse(t, strings.Replace(event(attBob), "ORGANIZER;CN=Alice", "ORGANIZER;SCHEDULE-AGENT=CLIENT;CN=Alice", 1))
	if p := PlanOrganizer(nil, client, now); len(p.Messages) != 0 {
		t.Fatalf("client schedules: %v", methods(p))
	}
}

func TestPlanForceSend(t *testing.T) {
	old := parse(t, event(attBob+attOut))
	cur := parse(t, event(strings.Replace(attBob, "ATTENDEE;", "ATTENDEE;SCHEDULE-FORCE-SEND=REQUEST;", 1)+attOut))
	p := PlanOrganizer(old, cur, now)
	if got := methods(p); !slices.Equal(got[MethodRequest], []string{"bob@example.org"}) || !p.Changes() {
		t.Fatalf("forced: %v", got)
	}
	p.Apply(cur)
	if strings.Contains(string(Encode(cur)), "FORCE-SEND") {
		t.Error("SCHEDULE-FORCE-SEND stays stored")
	}
}

func invitation(partstat string, extra string) string {
	return `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//test//EN
BEGIN:VEVENT
UID:out1@remote.test
DTSTAMP:20261101T000000Z
DTSTART:20261201T100000Z
DTEND:20261201T110000Z
SUMMARY:Their meeting
SEQUENCE:2
ORGANIZER;CN=Friend:mailto:friend@remote.test
ATTENDEE;PARTSTAT=` + partstat + `;CN=Alice:mailto:alice@example.org
ATTENDEE;PARTSTAT=ACCEPTED:mailto:other@remote.test
` + extra + `END:VEVENT
END:VCALENDAR
`
}

func TestPlanAttendee(t *testing.T) {
	own := func(a string) bool { return a == "alice@example.org" }
	// Stored as the invitation came: nothing to say.
	if o, _ := PlanAttendee(nil, parse(t, invitation("NEEDS-ACTION", "")), own, now); o != nil {
		t.Fatal("reply without a change")
	}
	o, from := PlanAttendee(nil, parse(t, invitation("ACCEPTED", "")), own, now)
	if o == nil || from != "alice@example.org" || !slices.Equal(o.To, []string{"friend@remote.test"}) || o.Method != MethodReply {
		t.Fatalf("accept: %+v %s", o, from)
	}
	msg := string(Encode(o.Cal))
	if !strings.Contains(msg, "PARTSTAT=ACCEPTED") || strings.Contains(msg, "other@remote.test") || !strings.Contains(msg, "SEQUENCE:2") {
		t.Errorf("reply:\n%s", msg)
	}
	old := parse(t, invitation("ACCEPTED", ""))
	if o, _ := PlanAttendee(old, parse(t, invitation("ACCEPTED", "")), own, now); o != nil {
		t.Error("reply without a change of PARTSTAT")
	}
	o, _ = PlanAttendee(old, nil, own, now)
	if o == nil || !strings.Contains(string(Encode(o.Cal)), "PARTSTAT=DECLINED") {
		t.Fatal("deleting does not decline")
	}
	if o, _ := PlanAttendee(parse(t, invitation("ACCEPTED", "STATUS:CANCELLED\n")), nil, own, now); o != nil {
		t.Error("declined a cancelled event")
	}
	// An event the mailbox organises is not answered.
	if o, _ := PlanAttendee(nil, parse(t, event(attBob)), own, now); o != nil {
		t.Error("replied to its own event")
	}
}

func reply(from, partstat, seq, stamp string) string {
	return `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//test//EN
METHOD:REPLY
BEGIN:VEVENT
UID:ev1@example.org
DTSTAMP:` + stamp + `
SEQUENCE:` + seq + `
ORGANIZER:mailto:alice@example.org
ATTENDEE;PARTSTAT=` + partstat + `:mailto:` + from + `
END:VEVENT
END:VCALENDAR
`
}

func TestApplyReply(t *testing.T) {
	stored := parse(t, event(attBob+attOut))
	if !ApplyReply(stored, parse(t, reply("friend@remote.test", "ACCEPTED", "0", "20261202T000000Z")), "friend@remote.test", later) {
		t.Fatal("reply not applied")
	}
	at := attendeeIn(master(stored), "friend@remote.test")
	if partStat(at) != "ACCEPTED" || at.Params.Get(ParamScheduleStatus) != StatusSuccess {
		t.Fatalf("attendee %+v", at.Params)
	}
	// From someone else than the attendee in the reply.
	if ApplyReply(stored, parse(t, reply("bob@example.org", "DECLINED", "0", "20261203T000000Z")), "friend@remote.test", later) {
		t.Error("applied a reply whose attendee is not the sender")
	}
	// Someone not invited.
	if ApplyReply(stored, parse(t, reply("eve@remote.test", "ACCEPTED", "0", "20261203T000000Z")), "eve@remote.test", later) {
		t.Error("applied a reply of someone not invited")
	}
	// Older than the last reply applied.
	if ApplyReply(stored, parse(t, reply("friend@remote.test", "DECLINED", "0", "20261201T000000Z")), "friend@remote.test", later) {
		t.Error("applied an older reply")
	}
	// An older sequence.
	newer := parse(t, event(attBob+attOut+"SEQUENCE:3\n"))
	if ApplyReply(newer, parse(t, reply("friend@remote.test", "DECLINED", "2", "20261209T000000Z")), "friend@remote.test", later) {
		t.Error("applied a reply to an older version")
	}
	// Only PARTSTAT changed (and the server's own parameters): the whole
	// output is the same with exactly those tokens substituted.
	unfolded := func(c *ical.Calendar) string { return strings.ReplaceAll(string(Encode(c)), "\r\n ", "") }
	before := unfolded(parse(t, event(attBob+attOut)))
	c := parse(t, event(attBob+attOut))
	if !ApplyReply(c, parse(t, reply("bob@example.org", "TENTATIVE", "0", "20261202T000000Z")), "bob@example.org", later) {
		t.Fatal("not applied")
	}
	want := strings.Replace(before, "ATTENDEE;CN=Bob;PARTSTAT=NEEDS-ACTION:mailto:bob@example.org",
		"ATTENDEE;CN=Bob;PARTSTAT=TENTATIVE;SCHEDULE-STATUS=2.0;X-OWNPANEL-REPLY-STAMP=20261202T000000Z:mailto:bob@example.org", 1)
	if got := unfolded(c); got != want || want == before {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	// A stamp that cannot be read, or one more than a day ahead.
	for _, stamp := range []string{"tomorrow", "20270301T000000Z"} {
		if ApplyReply(parse(t, event(attBob+attOut)), parse(t, reply("bob@example.org", "ACCEPTED", "0", stamp)), "bob@example.org", now) {
			t.Errorf("applied a reply stamped %s", stamp)
		}
	}
}

func TestReconcile(t *testing.T) {
	stored := parse(t, event(attBob+attOut))
	if !ApplyReply(stored, parse(t, reply("friend@remote.test", "ACCEPTED", "0", "20261202T000000Z")), "friend@remote.test", later) {
		t.Fatal("not applied")
	}
	// A program that read the event before the reply stores it again:
	// the reply stays.
	stale := parse(t, strings.Replace(event(attBob+attOut), "SUMMARY:Planning", "SUMMARY:Planning\nDESCRIPTION:Agenda", 1))
	if !Reconcile(stored, stale) {
		t.Fatal("nothing carried over")
	}
	at := attendeeIn(master(stale), "friend@remote.test")
	if partStat(at) != "ACCEPTED" || at.Params.Get(ParamScheduleStatus) != StatusSuccess || at.Params.Get(paramReplyStamp) == "" {
		t.Fatalf("reply lost: %v", at.Params)
	}
	// A program that saw the reply decides itself.
	seen := parse(t, string(Encode(stored)))
	attendeeIn(master(seen), "friend@remote.test").Params.Set(ParamPartStat, "NEEDS-ACTION")
	Reconcile(stored, seen)
	if partStat(attendeeIn(master(seen), "friend@remote.test")) != "NEEDS-ACTION" {
		t.Error("the program's own change was undone")
	}
	// A rescheduled event asks everybody again.
	moved := parse(t, strings.Replace(event(attBob+attOut), "DTSTART:20261201T100000Z", "DTSTART:20261201T090000Z", 1))
	Reconcile(stored, moved)
	if partStat(attendeeIn(master(moved), "friend@remote.test")) != "NEEDS-ACTION" {
		t.Error("an old answer carried into a rescheduled event")
	}
	// The server's own parameters cannot be set by a program.
	forged := parse(t, event(strings.Replace(attOut, "ATTENDEE;", "ATTENDEE;X-OWNPANEL-NOT-INVITED=TRUE;X-OWNPANEL-REPLY-STAMP=20991231T000000Z;", 1)))
	if !Reconcile(nil, forged) || strings.Contains(string(Encode(forged)), "X-OWNPANEL") {
		t.Errorf("own parameters kept:\n%s", Encode(forged))
	}
}

func TestNotInvited(t *testing.T) {
	// A share holder added carol: she is never mailed by later changes
	// of the owner, until the owner forces it.
	old := parse(t, event(attBob))
	cur := parse(t, event(attBob+attCarol))
	p := PlanOrganizer(old, cur, now)
	if !slices.Equal(p.Added, []string{"carol@example.de"}) {
		t.Fatalf("added %v", p.Added)
	}
	MarkNotInvited(cur, p.Added)
	resched := parse(t, strings.Replace(string(Encode(cur)), "SUMMARY:Planning", "SUMMARY:New title", 1))
	if got := methods(PlanOrganizer(cur, resched, now)); !slices.Equal(got[MethodRequest], []string{"bob@example.org"}) {
		t.Fatalf("rescheduled: %v", got)
	}
	if got := methods(PlanOrganizer(cur, nil, now)); slices.Contains(got[MethodCancel], "carol@example.de") {
		t.Fatalf("cancelled to someone never invited: %v", got)
	}
	forced := parse(t, strings.Replace(string(Encode(cur)), "ATTENDEE;X-OWNPANEL", "ATTENDEE;SCHEDULE-FORCE-SEND=REQUEST;X-OWNPANEL", 1))
	fp := PlanOrganizer(cur, forced, now)
	if got := methods(fp); !slices.Equal(got[MethodRequest], []string{"carol@example.de"}) {
		t.Fatalf("forced: %v", got)
	}
	fp.Apply(forced)
	if strings.Contains(string(Encode(forced)), "NOT-INVITED") {
		t.Error("still marked after the owner sent")
	}
}

func TestBusyPeriods(t *testing.T) {
	cal := parse(t, `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//test//EN
BEGIN:VEVENT
UID:r1
DTSTAMP:20261101T000000Z
DTSTART:20261201T090000Z
DTEND:20261201T100000Z
RRULE:FREQ=DAILY;COUNT=5
EXDATE:20261202T090000Z
SUMMARY:Secret title
END:VEVENT
BEGIN:VEVENT
UID:r1
DTSTAMP:20261101T000000Z
RECURRENCE-ID:20261203T090000Z
DTSTART:20261203T140000Z
DTEND:20261203T150000Z
STATUS:TENTATIVE
END:VEVENT
BEGIN:VEVENT
UID:r1
DTSTAMP:20261101T000000Z
RECURRENCE-ID:20261204T090000Z
DTSTART:20261204T090000Z
DTEND:20261204T100000Z
STATUS:CANCELLED
END:VEVENT
END:VCALENDAR
`)
	raw, ok := davobj.BusyPeriods(cal, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), davobj.BusyOptions{})
	ps := davobj.MergePeriods(raw)
	if !ok {
		t.Fatal("budget")
	}
	var got []string
	for _, p := range ps {
		got = append(got, p.Start.Format("02T15")+"-"+p.End.Format("15")+map[bool]string{true: "?", false: ""}[p.Tentative])
	}
	want := []string{"01T09-10", "03T14-15?", "05T09-10"}
	if !slices.Equal(got, want) {
		t.Fatalf("busy %v, want %v", got, want)
	}
	transparent := parse(t, strings.Replace(event(""), "SUMMARY:Planning", "TRANSP:TRANSPARENT", 1))
	if ps, _ := davobj.BusyPeriods(transparent, time.Time{}, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), davobj.BusyOptions{}); len(ps) != 0 {
		t.Fatalf("transparent event busy: %v", ps)
	}
	out := string(FreeBusyCalendar("", "", nil, nil, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), ps, now))
	if strings.Contains(out, "Secret") || !strings.Contains(out, "FREEBUSY;FBTYPE=BUSY:20261201T090000Z/20261201T100000Z") {
		t.Errorf("free/busy:\n%s", out)
	}
}

func TestMessage(t *testing.T) {
	cur := parse(t, strings.Replace(event(attOut), "SUMMARY:Planning", "SUMMARY:Planning\\nBcc: evil@x", 1))
	p := PlanOrganizer(nil, cur, now)
	msg := string(Message(p.Messages[0], Sending{FromName: "Alice Example", From: "alice@example.org", Host: "mail.example.net"}, now))
	for _, want := range []string{"From: \"Alice Example\" <alice@example.org>\r\n", "To: <friend@remote.test>\r\n",
		"Subject: Invitation: Planning Bcc: evil@x\r\n", "Content-Type: text/calendar; charset=utf-8; method=REQUEST\r\n"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "\r\nBcc:") {
		t.Errorf("header injected:\n%s", msg)
	}
	// The message as delivered gives the calendar back.
	cal, from := FindReply(strings.NewReader(msg), int64(len(msg)))
	if cal != nil || from != "" {
		t.Error("a REQUEST found as a reply")
	}
	o, _ := PlanAttendee(nil, parse(t, invitation("ACCEPTED", "")), func(a string) bool { return a == "alice@example.org" }, now)
	rm := string(Message(*o, Sending{From: "alice@example.org"}, now))
	cal, from = FindReply(strings.NewReader(rm), int64(len(rm)))
	if cal == nil || from != "alice@example.org" || UID(cal) != "out1@remote.test" {
		t.Fatalf("reply not found: %v %q", cal, from)
	}
}

func TestBusyOwnAnswer(t *testing.T) {
	own := []string{"carol@example.de"}
	q0, q1 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		partstat string
		busy     bool
		tent     bool
	}{{"DECLINED", false, false}, {"NEEDS-ACTION", true, true}, {"TENTATIVE", true, true}, {"ACCEPTED", true, false}} {
		cal := parse(t, event("ATTENDEE;PARTSTAT="+c.partstat+":mailto:carol@example.de\n"))
		ps, _ := davobj.BusyPeriods(cal, q0, q1, davobj.BusyOptions{Attendance: attendance(own)})
		if (len(ps) == 1) != c.busy || c.busy && ps[0].Tentative != c.tent {
			t.Errorf("%s: %+v", c.partstat, ps)
		}
	}
	// The budget stops a long rule.
	cal := parse(t, strings.Replace(event(""), "SUMMARY:Planning", "RRULE:FREQ=DAILY", 1))
	budget := 10
	if _, ok := davobj.BusyPeriods(cal, q0, time.Date(2027, 12, 1, 0, 0, 0, 0, time.UTC), davobj.BusyOptions{Budget: &budget}); ok {
		t.Error("budget not enforced")
	}
}

func TestAttendeeNoReplyWithoutAnswer(t *testing.T) {
	own := func(a string) bool { return a == "alice@example.org" }
	old := parse(t, invitation("ACCEPTED", ""))
	// Set back to NEEDS-ACTION: nothing to say.
	if o, _ := PlanAttendee(old, parse(t, invitation("NEEDS-ACTION", "")), own, now); o != nil {
		t.Error("replied NEEDS-ACTION")
	}
	// The organiser's update arrived (SEQUENCE raised) and the program
	// changed the answer with it: not a reply.
	upd := strings.Replace(invitation("DECLINED", ""), "SEQUENCE:2", "SEQUENCE:3", 1)
	if o, _ := PlanAttendee(old, parse(t, upd), own, now); o != nil {
		t.Error("replied to the organiser's own update")
	}
}

func TestGroupAddressesNotOwn(t *testing.T) {
	cfg := &config.Config{
		Hostname:  "mail.example.net",
		Domains:   []config.Domain{{Name: "example.org"}},
		Mailboxes: []config.Mailbox{{StorageID: mailtest.ID('a'), Address: "alice@example.org"}, {StorageID: mailtest.ID('b'), Address: "bob@example.org"}},
		Aliases: []config.Alias{
			{Address: "all@example.org", Targets: []string{"alice@example.org", "bob@example.org"}},
			{Address: "info@example.org", Targets: []string{"alice@example.org"}},
			{Address: "secret@example.org", Targets: []string{"alice@example.org"}, HideFromDirectory: true},
			{Address: "*@example.org", Targets: []string{"alice@example.org"}},
		},
	}
	dir := directory.New(cfg)
	m, _ := dir.Mailbox("alice@example.org")
	if got := Addresses(dir, m); !slices.Equal(got, []string{"alice@example.org", "info@example.org", "secret@example.org"}) {
		t.Fatalf("addresses %v", got)
	}
	if got := DirectoryAddresses(dir, m); !slices.Equal(got, []string{"alice@example.org", "info@example.org"}) {
		t.Fatalf("directory addresses %v", got)
	}
}
