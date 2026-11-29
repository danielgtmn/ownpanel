package sched

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestOverrideSlim: a server-made override carries no description,
// attachments or alarms of the master.
func TestOverrideSlim(t *testing.T) {
	stored := parse(t, event(weeklyRule+attBob+"DESCRIPTION:"+strings.Repeat("long ", 200)+"\nATTACH:https://example.org/a.pdf\n"+
		"BEGIN:VALARM\nACTION:DISPLAY\nDESCRIPTION:x\nTRIGGER:-PT5M\nEND:VALARM\n"))
	if !ApplyReply(stored, parse(t, occurrenceReply("20261208T100000Z", "DECLINED", "20261202T000000Z")), "bob@example.org", later) {
		t.Fatal("not applied")
	}
	ov := events(stored)[1]
	if ov.Props.Get("DESCRIPTION") != nil || ov.Props.Get("ATTACH") != nil || len(ov.Children) != 0 {
		t.Fatalf("override not slim:\n%s", Encode(stored))
	}
	for _, name := range []string{"UID", "DTSTAMP", "SUMMARY", "ORGANIZER", "DTSTART", "RECURRENCE-ID"} {
		if ov.Props.Get(name) == nil {
			t.Errorf("override lacks %s", name)
		}
	}
}

// TestOverridesKeepEventWithinCopySize: answers to single occurrences
// never grow the event past what can be passed on to the attendees.
func TestOverridesKeepEventWithinCopySize(t *testing.T) {
	var many strings.Builder
	for i := range 90 {
		fmt.Fprintf(&many, "ATTENDEE;CN=Person number %d with a long name;PARTSTAT=NEEDS-ACTION:mailto:person%d@remote.test\n", i, i)
	}
	stored := parse(t, event("RRULE:FREQ=DAILY;COUNT=200\n"+attBob+many.String()))
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	refusedAt := 0
	for i := 1; i <= MaxReplyOverrides; i++ {
		rid := start.AddDate(0, 0, i).Format(stampFormat)
		applied, refused := applyReply(stored, parse(t, occurrenceReply(rid, "DECLINED", "20261202T000000Z")), "bob@example.org", later)
		if refused {
			if len(applied) != 0 {
				t.Fatal("refused but applied")
			}
			refusedAt = i
			break
		}
	}
	if refusedAt == 0 {
		t.Fatal("never refused")
	}
	if n := len(Encode(stored)); n > MaxCopyBytes {
		t.Fatalf("event of %d bytes", n)
	}
	// The event can still be copied to its attendees.
	if c := CopyFor(stored, "bob@example.org"); c == nil || len(Encode(c)) > MaxCopyBytes {
		t.Fatal("copy too large")
	}
	// Answers to the series and to existing overrides still apply.
	if applied, _ := applyReply(stored, parse(t, reply("bob@example.org", "ACCEPTED", "0", "20261203T000000Z")), "bob@example.org", later); len(applied) != 1 {
		t.Fatal("answer to the series refused")
	}
}

func TestNotificationMailSenderAndLast(t *testing.T) {
	cal := parse(t, event(attBob))
	n := Notice{Kind: NoticeInvited, FromName: "Office", From: "office@example.org", To: "bob@example.org", Cal: cal, Host: "mail.example.net"}
	plain := string(NotificationMail(n, now))
	if strings.Contains(plain, "Sender:") || strings.Contains(plain, "last message") {
		t.Fatalf("plain:\n%s", plain)
	}
	n.Sender, n.Last = "alice@example.org", true
	got := string(NotificationMail(n, now))
	for _, want := range []string{"From: \"Office\" <office@example.org>\r\n", "Sender: <alice@example.org>\r\n", "last message about events from Office"} {
		if !strings.Contains(strings.ReplaceAll(got, "=\r\n", ""), want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}
