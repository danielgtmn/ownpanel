package dav

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
)

// Rooms and equipment with the scheduling inbox and the notification mail
// of G5b-1b.

const carolInbox = "/dav/calendars/carol@example.de/~inbox/"

// The reason a room declined reaches the organiser: the answer in their
// scheduling inbox carries it as COMMENT.
func TestBookingDeclineReasonInOrganiserInbox(t *testing.T) {
	e := roomEnv(t, nil, nil)
	expect(t, e.as("PUT", calPath+"a.ics", putHdr, roomEvent("ib-a", alice, "20261210T090000Z", "20261210T100000Z", "")), http.StatusCreated)
	expect(t, e.carol("PUT", carolCal+"c.ics", putHdr, roomEvent("ib-c", carol, "20261210T093000Z", "20261210T103000Z", "")), http.StatusCreated)
	items := e.items(carol, carolPW, carolInbox)
	if len(items) != 1 {
		t.Fatalf("carol's inbox %v", items)
	}
	r := e.carol("GET", carolInbox+items[0], nil, "")
	expect(t, r, http.StatusOK, "METHOD:REPLY", "PARTSTAT=DECLINED")
	if body := unfold(r.body); !strings.Contains(body, "COMMENT:Declined: already booked on 2026-12-10 09:30 UTC") {
		t.Fatalf("no reason in the answer:\n%s", body)
	}
	// Alice's acceptance shows too, without a comment.
	items = e.items(alice, alicePW, aliceInbox)
	if len(items) != 1 {
		t.Fatalf("alice's inbox %v", items)
	}
	if body := e.as("GET", aliceInbox+items[0], nil, "").body; !strings.Contains(body, "PARTSTAT=ACCEPTED") || strings.Contains(body, "COMMENT") {
		t.Fatalf("alice's notice:\n%s", body)
	}
}

// Approvers who turned off mail about invitations get no notice either.
func TestBookingApprovalNoticeRespectsOptOut(t *testing.T) {
	e := roomEnv(t, &config.BookingPolicy{Type: config.ResourceRoom, Auto: config.BookManual}, nil)
	if err := e.srv.Store().SetInvitationMail(context.Background(), mailtest.ID('b'), false); err != nil {
		t.Fatal(err)
	}
	expect(t, e.as("PUT", calPath+"m.ics", putHdr, roomEvent("ib-m", alice, "20261210T090000Z", "20261210T100000Z", "")), http.StatusCreated)
	if l := roomLine(e.bob("GET", roomCal+"ib-m.ics", nil, "").body); !strings.Contains(l, "NEEDS-ACTION") {
		t.Fatalf("room's copy: %s", l)
	}
	if n := len(e.inbox('b')); n != 0 {
		t.Fatalf("bob turned the mails off, got %d", n)
	}
}
