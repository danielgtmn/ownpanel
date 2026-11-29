package dav

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Scheduling between mailboxes (G5b-1a): invitations inside the
// organisation go straight into the attendees' calendars, answers straight
// into the organiser's.

const bobCal = bobCalHome + "calendar/"

// runJobs runs every scheduling job that may run now.
func (e *env) runJobs() {
	e.t.Helper()
	e.h.drainJobs(context.Background())
}

// jobs lists the scheduling jobs of an event of alice.
func (e *env) jobs(uid string) []storage.SchedJob {
	e.t.Helper()
	list, err := e.srv.Store().SchedJobs(context.Background(), mailtest.ID('a'), uid)
	if err != nil {
		e.t.Fatal(err)
	}
	return list
}

// line is the unfolded line of s that ends with suffix ("" when none).
func line(s, suffix string) string {
	for _, l := range strings.Split(unfold(s), "\r\n") {
		if strings.HasSuffix(l, suffix) {
			return l
		}
	}
	return ""
}

func TestInternalInvitation(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "plan.ics"
	ev := invite("in-1", "Planning", withBob+withFriend+
		"ATTACH;VALUE=BINARY;ENCODING=BASE64;FMTTYPE=text/plain:aGVsbG8=\r\nATTACH:https://example.org/agenda.pdf\r\n"+
		"BEGIN:VALARM\r\nACTION:DISPLAY\r\nDESCRIPTION:Alice's own\r\nTRIGGER:-PT15M\r\nEND:VALARM\r\n")
	r := e.as("PUT", path, putHdr, ev)
	expect(t, r, http.StatusCreated)
	// Mail goes only outside.
	if q := e.queued(); len(q) != 1 || !slices.Equal(q[0].to, []string{friend}) {
		t.Fatalf("queued %+v", q)
	}
	if n := len(e.inbox('b')); n != 0 {
		t.Fatalf("bob was mailed %d messages", n)
	}
	mustContain(t, unfold(e.as("GET", path, nil, "").body), "SCHEDULE-STATUS=1.2:mailto:bob@example.org")
	if j := e.jobs("in-1"); len(j) != 1 || j[0].State != storage.JobPending || j[0].Kind != storage.SchedDeliver {
		t.Fatalf("jobs %+v", j)
	}
	e.runJobs()
	if j := e.jobs("in-1"); j[0].State != storage.JobDone || j[0].Recipients[0].Result != "1.2" {
		t.Fatalf("job %+v", j[0])
	}
	got := e.bob("GET", bobCal+"in-1.ics", nil, "")
	expect(t, got, http.StatusOK, "SUMMARY:Planning", "ATTACH:https://example.org/agenda.pdf")
	copy := unfold(got.body)
	if !strings.Contains(line(copy, ":mailto:bob@example.org"), "PARTSTAT=NEEDS-ACTION") {
		t.Fatalf("bob's copy:\n%s", copy)
	}
	for _, bad := range []string{"SCHEDULE-STATUS", "VALARM", "Alice's own", "aGVsbG8=", "X-OWNPANEL", "RSVP=TRUE;SCHEDULE"} {
		if strings.Contains(copy, bad) {
			t.Errorf("bob's copy shows %q:\n%s", bad, copy)
		}
	}
	if got.hdr.Get("Schedule-Tag") == "" {
		t.Error("the copy has no Schedule-Tag")
	}

	// Bob accepts the way Apple does: the copy as fetched, his PARTSTAT
	// changed, If-Schedule-Tag-Match.
	aliceTag := e.as("GET", path, nil, "").hdr.Get("Schedule-Tag")
	accepted := strings.Replace(got.body, "CN=Bob;PARTSTAT=NEEDS-ACTION", "CN=Bob;PARTSTAT=ACCEPTED", 1)
	if accepted == got.body {
		t.Fatalf("PARTSTAT not found in\n%s", got.body)
	}
	r = e.bob("PUT", bobCal+"in-1.ics", map[string]string{"Content-Type": icalType, "If-Schedule-Tag-Match": got.hdr.Get("Schedule-Tag")}, accepted)
	expect(t, r, http.StatusNoContent)
	bobTag := r.hdr.Get("Schedule-Tag")
	e.runJobs()
	org := e.as("GET", path, nil, "")
	if l := line(org.body, ":mailto:bob@example.org"); !strings.Contains(l, "PARTSTAT=ACCEPTED") || !strings.Contains(l, "SCHEDULE-STATUS=2.0") ||
		!strings.Contains(l, "X-OWNPANEL-REPLY-STAMP=") {
		t.Fatalf("alice's copy: %s", l)
	}
	if org.hdr.Get("Schedule-Tag") != aliceTag {
		t.Error("applying the answer changed the organiser's Schedule-Tag")
	}
	mine := e.bob("GET", bobCal+"in-1.ics", nil, "")
	mustContain(t, unfold(mine.body), "ORGANIZER;CN=Alice;SCHEDULE-STATUS=2.0:mailto:alice@example.org")
	if mine.hdr.Get("Schedule-Tag") != bobTag {
		t.Error("the status of the answer changed the attendee's Schedule-Tag")
	}
	// Bob got a notice of the invitation, not the invitation by mail;
	// Alice got nothing by mail for his answer.
	if len(e.inbox('a')) != 0 || len(e.inbox('b')) != 1 || len(e.queued()) != 1 || strings.Contains(e.inbox('b')[0], "text/calendar") {
		t.Error("invitation mailed inside the organisation")
	}
}

func TestInternalUpdatesKeepAttendeeData(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "u.ics"
	expect(t, e.as("PUT", path, putHdr, invite("up-1", "Weekly", withBob)), http.StatusCreated)
	e.runJobs()
	got := e.bob("GET", bobCal+"up-1.ics", nil, "").body
	// Bob accepts and adds his own alarm, transparency and category.
	mine := strings.Replace(got, "CN=Bob;PARTSTAT=NEEDS-ACTION", "CN=Bob;PARTSTAT=ACCEPTED", 1)
	mine = strings.Replace(mine, "END:VEVENT", "TRANSP:TRANSPARENT\r\nCATEGORIES:Mine\r\nX-BOB-NOTE:x\r\nBEGIN:VALARM\r\nACTION:DISPLAY\r\nDESCRIPTION:Bob's\r\nTRIGGER:-PT5M\r\nEND:VALARM\r\nEND:VEVENT", 1)
	r := e.bob("PUT", bobCal+"up-1.ics", putHdr, mine)
	expect(t, r, http.StatusNoContent)
	tag := r.hdr.Get("Schedule-Tag")
	e.runJobs()
	// Alice adds a description: no reschedule.
	cur := e.as("GET", path, nil, "").body
	expect(t, e.as("PUT", path, putHdr, strings.Replace(cur, "SUMMARY:Weekly", "SUMMARY:Weekly\r\nDESCRIPTION:Agenda", 1)), http.StatusNoContent)
	if q := e.queued(); len(q) != 0 {
		t.Fatalf("queued %d", len(q))
	}
	e.runJobs()
	r = e.bob("GET", bobCal+"up-1.ics", nil, "")
	copy := unfold(r.body)
	mustContain(t, copy, "DESCRIPTION:Agenda", "TRANSP:TRANSPARENT", "CATEGORIES:Mine", "X-BOB-NOTE:x", "DESCRIPTION:Bob's",
		"ORGANIZER;CN=Alice;SCHEDULE-STATUS=2.0")
	if !strings.Contains(line(copy, ":mailto:bob@example.org"), "PARTSTAT=ACCEPTED") {
		t.Fatalf("bob's answer lost:\n%s", copy)
	}
	if r.hdr.Get("Schedule-Tag") == tag {
		t.Error("a real update kept the attendee's Schedule-Tag")
	}
	// A reschedule: alice's program asks everybody again.
	cur = e.as("GET", path, nil, "").body
	moved := strings.Replace(strings.Replace(cur, "DTSTART:20261210T090000Z", "DTSTART:20261211T090000Z", 1), "DTEND:20261210T100000Z", "DTEND:20261211T100000Z", 1)
	moved = strings.Replace(moved, "CN=Bob;PARTSTAT=ACCEPTED", "CN=Bob;PARTSTAT=NEEDS-ACTION", 1)
	expect(t, e.as("PUT", path, putHdr, moved), http.StatusNoContent)
	e.runJobs()
	copy = unfold(e.bob("GET", bobCal+"up-1.ics", nil, "").body)
	mustContain(t, copy, "DTSTART:20261211T090000Z", "SEQUENCE:1", "DESCRIPTION:Bob's")
	if !strings.Contains(line(copy, ":mailto:bob@example.org"), "PARTSTAT=NEEDS-ACTION") {
		t.Fatalf("a reschedule kept the old answer:\n%s", copy)
	}
}

func TestForeignObjectWithSameUIDNotOverwritten(t *testing.T) {
	e := schedEnv(t, nil)
	// Bob's own event and an invitation from carol share UIDs alice uses.
	own := strings.ReplaceAll(invite("dup-1", "Bob's own", ""), "alice@example.org", bob)
	expect(t, e.bob("PUT", bobCal+"own.ics", putHdr, own), http.StatusCreated)
	carols := strings.ReplaceAll(invite("dup-2", "Carol's", withBob), "mailto:alice@example.org", "mailto:"+carol)
	expect(t, e.bob("PUT", bobCal+"carol.ics", putHdr, carols), http.StatusCreated)
	e.runJobs()
	for _, uid := range []string{"dup-1", "dup-2"} {
		expect(t, e.as("PUT", calPath+uid+".ics", putHdr, invite(uid, "Alice's", withBob)), http.StatusCreated)
	}
	e.runJobs()
	if b := e.bob("GET", bobCal+"own.ics", nil, "").body; !strings.Contains(b, "SUMMARY:Bob's own") {
		t.Fatalf("bob's own event overwritten:\n%s", b)
	}
	if b := e.bob("GET", bobCal+"carol.ics", nil, "").body; !strings.Contains(b, "SUMMARY:Carol's") {
		t.Fatalf("carol's event overwritten:\n%s", b)
	}
	for _, uid := range []string{"dup-1", "dup-2"} {
		if l := line(e.as("GET", calPath+uid+".ics", nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "SCHEDULE-STATUS=5.1") {
			t.Errorf("%s: %s", uid, l)
		}
	}
}

func TestOrganiserOwnAddressNotDelivered(t *testing.T) {
	e := schedEnv(t, nil)
	ev := invite("self-1", "Me", "ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:info@example.org\r\n")
	expect(t, e.as("PUT", calPath+"self.ics", putHdr, ev), http.StatusCreated)
	e.runJobs()
	if len(e.jobs("self-1")) != 0 || len(e.queued()) != 0 || len(e.inbox('a')) != 0 {
		t.Fatal("an attendee leading to the organiser was invited")
	}
	if strings.Contains(e.as("GET", calPath+"self.ics", nil, "").body, "SCHEDULE-STATUS") {
		t.Error("status for the organiser's own address")
	}
	// A team calendar inviting its own shared mailbox.
	team := bobCalHome + TeamName(mailtest.ID('9'), "calendar") + "/"
	ev = strings.ReplaceAll(invite("self-2", "Team", "ATTENDEE:mailto:"+office+"\r\n"), "alice@example.org", office)
	expect(t, e.bob("PUT", team+"t.ics", putHdr, ev), http.StatusCreated)
	e.runJobs()
	if j, _ := e.srv.Store().SchedJobs(context.Background(), mailtest.ID('9'), "self-2"); len(j) != 0 {
		t.Fatalf("jobs %+v", j)
	}
}

func TestStaleOrganiserPutDoesNotReinvite(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "s.ics"
	expect(t, e.as("PUT", path, putHdr, invite("st-1", "Stale", withBob)), http.StatusCreated)
	e.runJobs()
	read := e.as("GET", path, nil, "")
	got := e.bob("GET", bobCal+"st-1.ics", nil, "").body
	expect(t, e.bob("PUT", bobCal+"st-1.ics", putHdr, strings.Replace(got, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1)), http.StatusNoContent)
	e.runJobs()
	// Alice's program writes what it read before the answer.
	r := e.as("PUT", path, map[string]string{"Content-Type": icalType, "If-Schedule-Tag-Match": read.hdr.Get("Schedule-Tag")},
		strings.Replace(read.body, "SUMMARY:Stale", "SUMMARY:Stale\r\nDESCRIPTION:More", 1))
	expect(t, r, http.StatusNoContent)
	if l := line(e.as("GET", path, nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "PARTSTAT=ACCEPTED") {
		t.Fatalf("the stale write undid the answer: %s", l)
	}
	e.runJobs()
	copy := e.bob("GET", bobCal+"st-1.ics", nil, "").body
	if !strings.Contains(line(copy, ":mailto:bob@example.org"), "PARTSTAT=ACCEPTED") || !strings.Contains(copy, "DESCRIPTION:More") {
		t.Fatalf("bob's copy:\n%s", copy)
	}
	if strings.Contains(copy, "SEQUENCE:1") {
		t.Error("the stale write rescheduled")
	}
}

func TestAttendeeRaisedSequenceIsReset(t *testing.T) {
	e := schedEnv(t, nil)
	expect(t, e.as("PUT", calPath+"q.ics", putHdr, invite("seq-1", "Seq", withBob)), http.StatusCreated)
	e.runJobs()
	got := e.bob("GET", bobCal+"seq-1.ics", nil, "").body
	// A DAVx5-style write: re-serialised, SEQUENCE raised with the answer.
	mine := strings.Replace(got, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=TENTATIVE", 1)
	mine = strings.Replace(mine, "END:VEVENT", "SEQUENCE:3\r\nEND:VEVENT", 1)
	r := e.bob("PUT", bobCal+"seq-1.ics", putHdr, mine)
	expect(t, r, http.StatusNoContent)
	if r.hdr.Get("ETag") != "" {
		t.Error("ETag although the server changed the copy")
	}
	stored := e.bob("GET", bobCal+"seq-1.ics", nil, "").body
	if strings.Contains(stored, "SEQUENCE:3") {
		t.Fatalf("raised SEQUENCE stored:\n%s", stored)
	}
	e.runJobs()
	if l := line(e.as("GET", calPath+"q.ics", nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "PARTSTAT=TENTATIVE") {
		t.Fatalf("answer not applied: %s", l)
	}
	// The organiser's next update is not older than the copy.
	cur := e.as("GET", calPath+"q.ics", nil, "").body
	expect(t, e.as("PUT", calPath+"q.ics", putHdr, strings.Replace(cur, "SUMMARY:Seq", "SUMMARY:Seq 2", 1)), http.StatusNoContent)
	e.runJobs()
	mustContain(t, e.bob("GET", bobCal+"seq-1.ics", nil, "").body, "SUMMARY:Seq 2")
}

func TestOtherAttendeesAnswersKept(t *testing.T) {
	e := schedEnv(t, nil)
	withCarol := "ATTENDEE;CN=Carol;PARTSTAT=NEEDS-ACTION:mailto:carol@example.de\r\n"
	expect(t, e.as("PUT", calPath+"r.ics", putHdr, invite("ref-1", "Refresh", withBob+withCarol)), http.StatusCreated)
	e.runJobs()
	carolCopy := "/dav/calendars/carol@example.de/calendar/ref-1.ics"
	before := e.do("GET", carolCopy, carol, carolPW, nil, "")
	expect(t, before, http.StatusOK)
	got := e.bob("GET", bobCal+"ref-1.ics", nil, "").body
	expect(t, e.bob("PUT", bobCal+"ref-1.ics", putHdr, strings.Replace(got, "CN=Bob;PARTSTAT=NEEDS-ACTION", "CN=Bob;PARTSTAT=ACCEPTED", 1)), http.StatusNoContent)
	e.runJobs()
	// The refresh waits.
	var refresh []storage.SchedJob
	for _, j := range e.jobs("ref-1") {
		if j.Kind == storage.SchedRefresh {
			refresh = append(refresh, j)
		}
	}
	if len(refresh) != 1 || refresh[0].State != storage.JobPending || time.Until(refresh[0].NotBefore) < 30*time.Second {
		t.Fatalf("refresh %+v", refresh)
	}
	// Carol's program tries to set bob's answer: ignored.
	cc := before.body
	expect(t, e.do("PUT", carolCopy, carol, carolPW, putHdr, strings.Replace(cc, "CN=Bob;PARTSTAT=NEEDS-ACTION", "CN=Bob;PARTSTAT=DECLINED", 1)), http.StatusNoContent)
	if l := line(e.do("GET", carolCopy, carol, carolPW, nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "PARTSTAT=NEEDS-ACTION") {
		t.Fatalf("an attendee changed another's answer: %s", l)
	}
	carolTag := e.do("GET", carolCopy, carol, carolPW, nil, "").hdr.Get("Schedule-Tag")
	e.h.jobs.Now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	defer func() { e.h.jobs.Now = nil }()
	e.runJobs()
	after := e.do("GET", carolCopy, carol, carolPW, nil, "")
	if l := line(after.body, ":mailto:bob@example.org"); !strings.Contains(l, "PARTSTAT=ACCEPTED") {
		t.Fatalf("carol's copy not refreshed: %s", l)
	}
	if strings.Contains(line(after.body, ":mailto:bob@example.org"), "SCHEDULE-STATUS") {
		t.Error("status on an attendee in a copy")
	}
	if after.hdr.Get("Schedule-Tag") != carolTag {
		t.Error("a refresh changed the Schedule-Tag")
	}
	// Apple writes with the tag it had before the refresh: passes, and
	// bob's answer stays.
	r := e.do("PUT", carolCopy, carol, carolPW, map[string]string{"Content-Type": icalType, "If-Schedule-Tag-Match": carolTag},
		strings.Replace(cc, "PARTSTAT=NEEDS-ACTION:mailto:carol", "PARTSTAT=ACCEPTED:mailto:carol", 1))
	expect(t, r, http.StatusNoContent)
	if l := line(e.do("GET", carolCopy, carol, carolPW, nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "PARTSTAT=ACCEPTED") {
		t.Fatalf("an older copy undid bob's answer: %s", l)
	}
}

func TestDeletedCopyAndRecreate(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "d.ics"
	expect(t, e.as("PUT", path, putHdr, invite("del-1", "Gone", withBob)), http.StatusCreated)
	e.runJobs()
	// Schedule-Reply: F: deleted without an answer.
	expect(t, e.bob("DELETE", bobCal+"del-1.ics", map[string]string{"Schedule-Reply": "F"}, ""), http.StatusNoContent)
	e.runJobs()
	if l := line(e.as("GET", path, nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "PARTSTAT=NEEDS-ACTION") {
		t.Fatalf("Schedule-Reply: F answered: %s", l)
	}
	// A reschedule brings the copy back; then bob deletes it, answering.
	cur := e.as("GET", path, nil, "").body
	expect(t, e.as("PUT", path, putHdr, strings.Replace(cur, "SUMMARY:Gone", "SUMMARY:Gone again", 1)), http.StatusNoContent)
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"del-1.ics", nil, ""), http.StatusOK)
	expect(t, e.bob("DELETE", bobCal+"del-1.ics", nil, ""), http.StatusNoContent)
	e.runJobs()
	if l := line(e.as("GET", path, nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "PARTSTAT=DECLINED") {
		t.Fatalf("deleting did not decline: %s", l)
	}
	// A silent update does not bring it back, nor a reschedule while bob
	// declined.
	cur = e.as("GET", path, nil, "").body
	expect(t, e.as("PUT", path, putHdr, strings.Replace(cur, "SUMMARY:Gone again", "SUMMARY:Gone again\r\nDESCRIPTION:x", 1)), http.StatusNoContent)
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"del-1.ics", nil, ""), http.StatusNotFound)
	cur = e.as("GET", path, nil, "").body
	expect(t, e.as("PUT", path, putHdr, strings.Replace(cur, "SUMMARY:Gone again", "SUMMARY:Third", 1)), http.StatusNoContent)
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"del-1.ics", nil, ""), http.StatusNotFound)
	// Asked again (PARTSTAT reset, as programs do): back.
	cur = e.as("GET", path, nil, "").body
	again := strings.Replace(strings.Replace(cur, "SUMMARY:Third", "SUMMARY:Fourth", 1), "PARTSTAT=DECLINED", "PARTSTAT=NEEDS-ACTION", 1)
	expect(t, e.as("PUT", path, putHdr, again), http.StatusNoContent)
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"del-1.ics", nil, ""), http.StatusOK, "SUMMARY:Fourth")
}

func TestCancellationKeepsCopies(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "c.ics"
	withCarol := "ATTENDEE;CN=Carol;PARTSTAT=NEEDS-ACTION:mailto:carol@example.de\r\n"
	expect(t, e.as("PUT", path, putHdr, invite("can-1", "Cancel", withBob+withCarol)), http.StatusCreated)
	e.runJobs()
	// Carol removed: her copy is cancelled, kept.
	cur := e.as("GET", path, nil, "").body
	var kept []string
	for _, l := range strings.Split(cur, "\r\n") {
		if !strings.Contains(l, "carol@") {
			kept = append(kept, l)
		}
	}
	expect(t, e.as("PUT", path, putHdr, strings.Join(kept, "\r\n")), http.StatusNoContent)
	e.runJobs()
	carolCopy := "/dav/calendars/carol@example.de/calendar/can-1.ics"
	expect(t, e.do("GET", carolCopy, carol, carolPW, nil, ""), http.StatusOK, "STATUS:CANCELLED")
	// Invited again: the cancelled copy takes it, although its SEQUENCE
	// (from the cancellation) is higher.
	cur = e.as("GET", path, nil, "").body
	expect(t, e.as("PUT", path, putHdr, strings.Replace(cur, "END:VEVENT", withCarol+"END:VEVENT", 1)), http.StatusNoContent)
	e.runJobs()
	if b := e.do("GET", carolCopy, carol, carolPW, nil, "").body; strings.Contains(b, "STATUS:CANCELLED") {
		t.Fatalf("re-invited copy still cancelled:\n%s", b)
	}
	// The event deleted: every copy cancelled and kept; deleting it then
	// answers nothing.
	expect(t, e.as("DELETE", path, nil, ""), http.StatusNoContent)
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"can-1.ics", nil, ""), http.StatusOK, "STATUS:CANCELLED")
	expect(t, e.do("GET", carolCopy, carol, carolPW, nil, ""), http.StatusOK, "STATUS:CANCELLED")
	n := len(e.jobs("can-1"))
	expect(t, e.bob("DELETE", bobCal+"can-1.ics", nil, ""), http.StatusNoContent)
	if len(e.jobs("can-1")) != n {
		t.Error("deleting a cancelled copy answered")
	}
}

func TestQuotaFullIsPermanent(t *testing.T) {
	e := schedEnv(t, func(c *config.Config) { c.Mailboxes[1].QuotaBytes = 100 })
	expect(t, e.as("PUT", calPath+"f.ics", putHdr, invite("full-1", "Full", withBob)), http.StatusCreated)
	e.runJobs()
	j := e.jobs("full-1")
	if len(j) != 1 || j[0].State != storage.JobDone || j[0].Recipients[0].Result != "5.1" || j[0].Attempts != 0 {
		t.Fatalf("job %+v", j)
	}
	if l := line(e.as("GET", calPath+"f.ics", nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "SCHEDULE-STATUS=5.1") {
		t.Fatalf("status: %s", l)
	}
}

func TestJobResumesAfterLease(t *testing.T) {
	e := schedEnv(t, nil)
	expect(t, e.as("PUT", calPath+"l.ics", putHdr, invite("lease-1", "Lease", withBob)), http.StatusCreated)
	st := e.srv.Store()
	ctx := context.Background()
	// A worker claims the job and dies.
	if _, ok, err := st.ClaimSchedJob(ctx, time.Now()); err != nil || !ok {
		t.Fatal("not claimed", err)
	}
	e.restart()
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"lease-1.ics", nil, ""), http.StatusNotFound)
	// Once the lease ran out, the next worker takes it.
	e.h.jobs.Now = func() time.Time { return time.Now().Add(storage.SchedLease + time.Second) }
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"lease-1.ics", nil, ""), http.StatusOK)
}

func TestAttendeeWritesDuringJob(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "w.ics"
	expect(t, e.as("PUT", path, putHdr, invite("race-1", "Race", withBob)), http.StatusCreated)
	e.runJobs()
	cur := e.as("GET", path, nil, "").body
	expect(t, e.as("PUT", path, putHdr, strings.Replace(cur, "SUMMARY:Race", "SUMMARY:Race\r\nDESCRIPTION:New", 1)), http.StatusNoContent)
	// Bob's program writes between the job's read and its write.
	written := false
	e.h.jobs.BeforeWrite = func(storage.SchedJob, string) {
		if written {
			return
		}
		written = true
		got := e.bob("GET", bobCal+"race-1.ics", nil, "").body
		expect(t, e.bob("PUT", bobCal+"race-1.ics", putHdr, strings.Replace(got, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=TENTATIVE", 1)), http.StatusNoContent)
	}
	e.runJobs()
	e.h.jobs.BeforeWrite = nil
	copy := e.bob("GET", bobCal+"race-1.ics", nil, "").body
	if !strings.Contains(copy, "DESCRIPTION:New") || !strings.Contains(line(copy, ":mailto:bob@example.org"), "PARTSTAT=TENTATIVE") {
		t.Fatalf("copy after the race:\n%s", copy)
	}
	e.runJobs()
	if l := line(e.as("GET", path, nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "PARTSTAT=TENTATIVE") {
		t.Fatalf("bob's answer lost: %s", l)
	}
}

func TestInternalLimits(t *testing.T) {
	e := schedEnv(t, func(c *config.Config) { c.Mailboxes[0].SendPerHour = 1 })
	expect(t, e.as("PUT", calPath+"a.ics", putHdr, invite("lim-a", "A", withBob)), http.StatusCreated)
	expect(t, e.as("PUT", calPath+"b.ics", putHdr, invite("lim-b", "B", withBob)), http.StatusCreated)
	if len(e.jobs("lim-b")) != 0 {
		t.Fatal("a change over the sending limit wrote a job")
	}
	mustContain(t, unfold(e.as("GET", calPath+"b.ics", nil, "").body), "SCHEDULE-STATUS=5.1:mailto:bob@example.org")
	// New copies per (organiser, recipient) and day.
	ctx := context.Background()
	key := "schedcopy:" + mailtest.ID('a') + ":" + mailtest.ID('b')
	if ok, err := e.srv.Store().ReserveMarks(ctx, key, 49, 50, time.Now().Add(-time.Hour), time.Now()); err != nil || !ok {
		t.Fatal(err)
	}
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"lim-a.ics", nil, ""), http.StatusOK)
}

func TestBlockedOrganiserRefusedAtOnce(t *testing.T) {
	// Far from any sending limit: only the block refuses.
	e := schedEnv(t, nil)
	if err := e.srv.Store().SetBlocked(context.Background(), mailtest.ID('a'), "test"); err != nil {
		t.Fatal(err)
	}
	expect(t, e.as("PUT", calPath+"c.ics", putHdr, invite("lim-c", "C", withBob)), http.StatusCreated)
	if len(e.jobs("lim-c")) != 0 {
		t.Fatal("a blocked organiser wrote a job")
	}
	mustContain(t, unfold(e.as("GET", calPath+"c.ics", nil, "").body), "SCHEDULE-STATUS=5.1:mailto:bob@example.org")
}

func TestAnswerFlippingCostsConstantStorage(t *testing.T) {
	e := schedEnv(t, nil)
	expect(t, e.as("PUT", calPath+"flip.ics", putHdr, invite("flip-1", "Flip", withBob)), http.StatusCreated)
	e.runJobs()
	copy := e.bob("GET", bobCal+"flip-1.ics", nil, "").body
	stats := []string{"ACCEPTED", "DECLINED", "TENTATIVE"}
	for round := 0; round < 4; round++ {
		for i := 0; i < 15; i++ {
			body := strings.Replace(copy, "CN=Bob;PARTSTAT=NEEDS-ACTION", "CN=Bob;PARTSTAT="+stats[(round+i)%3], 1)
			body = strings.Replace(body, "SUMMARY:Flip", "SUMMARY:Flip\r\nDESCRIPTION:"+strings.Repeat("x", 5000), 1)
			expect(t, e.bob("PUT", bobCal+"flip-1.ics", putHdr, body), http.StatusNoContent)
		}
		e.runJobs()
	}
	var replies []storage.SchedJob
	for _, j := range e.jobs("flip-1") {
		if j.Kind == storage.SchedReply {
			replies = append(replies, j)
			if len(j.Body) > 1000 {
				t.Errorf("reply job of %d bytes", len(j.Body))
			}
		}
	}
	if len(replies) > 2 {
		t.Fatalf("%d reply jobs for one attendee", len(replies))
	}
	want := stats[(3+14)%3]
	if l := line(e.as("GET", calPath+"flip.ics", nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "PARTSTAT="+want) {
		t.Fatalf("last answer %s not applied: %s", want, l)
	}
}

func TestTooManyWaitingJobs(t *testing.T) {
	e := schedEnv(t, nil)
	var many []storage.SchedJob
	for i := 0; i < storage.MaxPendingSchedJobs; i++ {
		many = append(many, storage.SchedJob{Kind: storage.SchedDeliver, OrganiserSID: mailtest.ID('a'), UID: "w", SourceSID: mailtest.ID('a'), Method: "REQUEST"})
	}
	if err := e.srv.Store().AddSchedJobs(context.Background(), many...); err != nil {
		t.Fatal(err)
	}
	r := e.as("PUT", calPath+"t.ics", putHdr, invite("many-1", "Many", withBob))
	expect(t, r, http.StatusTooManyRequests)
	if r.hdr.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	expect(t, e.as("GET", calPath+"t.ics", nil, ""), http.StatusNotFound)
}

func TestNewCopyNameTaken(t *testing.T) {
	e := schedEnv(t, nil)
	// Bob has an unrelated entry under the name the copy would get.
	expect(t, e.bob("PUT", bobCal+"name-1.ics", putHdr, event("something-else", "")), http.StatusCreated)
	expect(t, e.as("PUT", calPath+"n.ics", putHdr, invite("name-1", "Named", withBob)), http.StatusCreated)
	e.runJobs()
	if j := e.jobs("name-1"); j[0].Recipients[0].Result != "1.2" {
		t.Fatalf("job %+v", j[0])
	}
	r := e.bob("REPORT", bobCal, nil, `<c:calendar-query xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:d="DAV:"><d:prop><c:calendar-data/></d:prop>`+
		`<c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:prop-filter name="UID"><c:text-match>name-1</c:text-match></c:prop-filter></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`)
	expect(t, r, http.StatusMultiStatus, "SUMMARY:Named", "name-1-")
	expect(t, e.bob("GET", bobCal+"name-1.ics", nil, ""), http.StatusOK, "UID:something-else")
}

func TestNewCopyCountedOncePerJob(t *testing.T) {
	e := schedEnv(t, nil)
	expect(t, e.as("PUT", calPath+"o.ics", putHdr, invite("once-1", "Once", withBob)), http.StatusCreated)
	// The first try fails: bob's program stores its own entry of the UID
	// just then.
	first := true
	e.h.jobs.BeforeWrite = func(storage.SchedJob, string) {
		if first {
			first = false
			own := strings.ReplaceAll(invite("once-1", "Bob's", ""), "alice@example.org", bob)
			expect(t, e.bob("PUT", bobCal+"mine.ics", putHdr, own), http.StatusCreated)
		}
	}
	e.runJobs()
	e.h.jobs.BeforeWrite = nil
	j := e.jobs("once-1")
	if j[0].State != storage.JobPending || !j[0].Recipients[0].Counted {
		t.Fatalf("job %+v", j[0])
	}
	expect(t, e.bob("DELETE", bobCal+"mine.ics", nil, ""), http.StatusNoContent)
	e.h.jobs.Now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	e.runJobs()
	e.h.jobs.Now = nil
	expect(t, e.bob("GET", bobCal+"once-1.ics", nil, ""), http.StatusOK, "SUMMARY:Once")
	key := "schedcopy:" + mailtest.ID('a') + ":" + mailtest.ID('b')
	if n, _ := e.srv.Store().CountMarks(context.Background(), key, time.Now().Add(-time.Hour)); n != 1 {
		t.Fatalf("new copy counted %d times", n)
	}
}

func TestCopyNotMovedIntoCalendarForOtherComponents(t *testing.T) {
	e := schedEnv(t, nil)
	expect(t, e.as("PUT", calPath+"k.ics", putHdr, invite("kind-1", "Kind", withBob)), http.StatusCreated)
	e.runJobs()
	// Bob keeps it in a calendar for events only.
	expect(t, e.bob("MKCALENDAR", bobCalHome+"events/", nil, `<c:mkcalendar xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:set><d:prop>`+
		`<c:supported-calendar-component-set><c:comp name="VEVENT"/></c:supported-calendar-component-set></d:prop></d:set></c:mkcalendar>`), http.StatusCreated)
	copy := e.bob("GET", bobCal+"kind-1.ics", nil, "").body
	expect(t, e.bob("PUT", bobCalHome+"events/kind-1.ics", putHdr, copy), http.StatusCreated)
	expect(t, e.bob("DELETE", bobCal+"kind-1.ics", nil, ""), http.StatusNoContent)
	// Alice turns the event into a task.
	task := strings.NewReplacer("BEGIN:VEVENT", "BEGIN:VTODO", "END:VEVENT", "END:VTODO", "DTEND:", "DUE:").Replace(e.as("GET", calPath+"k.ics", nil, "").body)
	expect(t, e.as("PUT", calPath+"k.ics", putHdr, task), http.StatusNoContent)
	e.runJobs()
	expect(t, e.bob("GET", bobCalHome+"events/kind-1.ics", nil, ""), http.StatusOK, "BEGIN:VEVENT")
	if l := line(e.as("GET", calPath+"k.ics", nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "SCHEDULE-STATUS=5.1") {
		t.Fatalf("status: %s", l)
	}
}

func TestNewCopiesPerDay(t *testing.T) {
	e := schedEnv(t, nil)
	ctx := context.Background()
	key := "schedcopy:" + mailtest.ID('a') + ":" + mailtest.ID('b')
	if ok, err := e.srv.Store().ReserveMarks(ctx, key, 50, 50, time.Now().Add(-time.Hour), time.Now()); err != nil || !ok {
		t.Fatal(err)
	}
	expect(t, e.as("PUT", calPath+"n.ics", putHdr, invite("new-1", "New", withBob)), http.StatusCreated)
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"new-1.ics", nil, ""), http.StatusNotFound)
	if l := line(e.as("GET", calPath+"n.ics", nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "SCHEDULE-STATUS=5.1") {
		t.Fatalf("status: %s", l)
	}
}

func TestBlockedOrganiserAtRunTime(t *testing.T) {
	e := schedEnv(t, nil)
	expect(t, e.as("PUT", calPath+"b.ics", putHdr, invite("blk-1", "Blocked", withBob)), http.StatusCreated)
	if err := e.srv.Store().SetBlocked(context.Background(), mailtest.ID('a'), "test"); err != nil {
		t.Fatal(err)
	}
	e.runJobs()
	expect(t, e.bob("GET", bobCal+"blk-1.ics", nil, ""), http.StatusNotFound)
	if l := line(e.as("GET", calPath+"b.ics", nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "SCHEDULE-STATUS=5.1") {
		t.Fatalf("status: %s", l)
	}
}

func TestRecipientGoneAtRunTime(t *testing.T) {
	e := schedEnv(t, nil)
	expect(t, e.as("PUT", calPath+"g.ics", putHdr, invite("gone-1", "Gone", withBob)), http.StatusCreated)
	// Bob's mailbox is removed before the job runs.
	cfg := *e.cfg
	cfg.Mailboxes = slices.DeleteFunc(slices.Clone(cfg.Mailboxes), func(m config.Mailbox) bool { return m.Address == bob || m.Kind == config.KindShared })
	cfg.Aliases = slices.DeleteFunc(slices.Clone(cfg.Aliases), func(a config.Alias) bool { return slices.Contains(a.Targets, bob) })
	if err := e.srv.Load(context.Background(), &cfg); err != nil {
		t.Fatal(err)
	}
	e.runJobs()
	j := e.jobs("gone-1")
	if len(j) != 1 || j[0].Recipients[0].Result != "3.7" {
		t.Fatalf("job %+v", j)
	}
	if l := line(e.as("GET", calPath+"g.ics", nil, "").body, ":mailto:bob@example.org"); !strings.Contains(l, "SCHEDULE-STATUS=3.7") {
		t.Fatalf("status: %s", l)
	}
}

func TestTeamCalendarAnswersWithSentBy(t *testing.T) {
	e := schedEnv(t, nil)
	expect(t, e.as("PUT", calPath+"o.ics", putHdr, invite("team-a", "With office", "ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:"+office+"\r\n")), http.StatusCreated)
	e.runJobs()
	team := bobCalHome + TeamName(mailtest.ID('9'), "calendar") + "/"
	got := e.bob("GET", team+"team-a.ics", nil, "")
	expect(t, got, http.StatusOK)
	expect(t, e.bob("PUT", team+"team-a.ics", putHdr, strings.Replace(got.body, "PARTSTAT=NEEDS-ACTION:mailto:office", "PARTSTAT=ACCEPTED:mailto:office", 1)), http.StatusNoContent)
	j := e.jobs("team-a")
	if len(j) != 2 || !strings.Contains(unfold(string(j[1].Body)), "SENT-BY=\"mailto:bob@example.org\"") || j[1].ActorSID != mailtest.ID('b') {
		t.Fatalf("reply job %+v\n%s", j, j[len(j)-1].Body)
	}
	e.runJobs()
	if l := line(e.as("GET", calPath+"o.ics", nil, "").body, ":mailto:"+office); !strings.Contains(l, "PARTSTAT=ACCEPTED") ||
		!strings.Contains(l, `SENT-BY="mailto:bob@example.org"`) {
		t.Fatalf("office's answer: %s", l)
	}
}

func TestOtherOrganisationStaysMail(t *testing.T) {
	e := schedEnv(t, nil)
	expect(t, e.as("PUT", calPath+"x.ics", putHdr, invite("org-1", "Across", "ATTENDEE:mailto:"+dave+"\r\n")), http.StatusCreated)
	if len(e.jobs("org-1")) != 0 {
		t.Fatal("a job across organisations")
	}
	if in := e.inbox('d'); len(in) != 1 || !strings.Contains(in[0], "method=REQUEST") {
		t.Fatalf("dave's inbox %d", len(in))
	}
}

func TestScheduleReplyFOnMailReply(t *testing.T) {
	e := schedEnv(t, nil)
	path := calPath + "theirs.ics"
	expect(t, e.as("PUT", path, putHdr, outsideInvitation("ACCEPTED", "")), http.StatusCreated)
	n := len(e.queued())
	expect(t, e.as("DELETE", path, map[string]string{"Schedule-Reply": "F"}, ""), http.StatusNoContent)
	if len(e.queued()) != n {
		t.Fatal("Schedule-Reply: F sent a reply")
	}
}
