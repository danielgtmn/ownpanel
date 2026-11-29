package dav

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

const bobCalHome = "/dav/calendars/bob@example.org/"

// share shares alice's default calendar with the mailboxes of specs
// (storage id letter and access) and returns the calendar.
func (e *env) share(specs map[byte]string) storage.DAVCollection {
	e.t.Helper()
	ctx := context.Background()
	st := e.srv.Store()
	if err := st.EnsureDefaultDAVCollections(ctx, mailtest.ID('a')); err != nil {
		e.t.Fatal(err)
	}
	c, err := st.DAVCollection(ctx, mailtest.ID('a'), davobj.Calendar, storage.DefaultCalendar)
	if err != nil {
		e.t.Fatal(err)
	}
	var list []storage.DAVShareSpec
	for id, access := range specs {
		list = append(list, storage.DAVShareSpec{Receiver: mailtest.ID(id), Access: access})
	}
	if err := st.SetDAVShares(ctx, mailtest.ID('a'), c.ID, list, nil); err != nil {
		e.t.Fatal(err)
	}
	return c
}

// receivedPath is the URL of alice's calendar in the home of the mailbox
// with storage id letter id.
func (e *env) receivedPath(id byte, home string) string {
	e.t.Helper()
	l, err := e.srv.Store().ReceivedDAVShares(context.Background(), mailtest.ID(id))
	if err != nil || len(l) != 1 {
		e.t.Fatalf("received %+v %v", l, err)
	}
	return home + ShareName(l[0].ID) + "/"
}

func (e *env) bob(method, path string, hdr map[string]string, body string) resp {
	e.t.Helper()
	return e.do(method, path, bob, bobPW, hdr, body)
}

func (e *env) reload() {
	e.t.Helper()
	if err := e.srv.Load(context.Background(), e.cfg); err != nil {
		e.t.Fatal(err)
	}
}

func TestShareReadWrite(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	expect(t, e.as("PUT", calPath+"a.ics", nil, event("a", "")), http.StatusCreated)
	e.share(map[byte]string{'b': storage.ShareReadWrite})
	view := e.receivedPath('b', bobCalHome)

	// The receiver's home lists it under its own URL, named after the
	// owner, with truthful privileges and nothing of the owner.
	ms := parseMS(t, e.bob("PROPFIND", bobCalHome, map[string]string{"Depth": "1"}, propfindCollections))
	if ms.get(bobCalHome+"calendar/") == nil {
		t.Fatal("own calendar missing")
	}
	r := ms.get(view)
	if v := mustProp(t, r, "displayname"); v != "Calendar (Alice Example)" {
		t.Fatalf("displayname %q", v)
	}
	privs := mustProp(t, r, "current-user-privilege-set")
	for _, want := range []string{"<d:read/>", "<d:write/>", "<d:write-content/>", "<d:bind/>", "<d:unbind/>", "<d:write-properties/>", "read-free-busy"} {
		if !strings.Contains(privs, want) {
			t.Fatalf("privileges lack %s: %s", want, privs)
		}
	}
	if strings.Contains(privs, "<d:all/>") || strings.Contains(privs, "write-acl") {
		t.Fatalf("privileges %s", privs)
	}
	for _, hidden := range []string{"owner", "quota-used-bytes", "quota-available-bytes"} {
		if _, ok := r.prop(hidden); ok {
			t.Fatalf("%s shown on a received calendar", hidden)
		}
	}
	for _, x := range ms.Responses {
		if !strings.HasPrefix(x.Href, bobCalHome) {
			t.Fatalf("href outside the home: %s", x.Href)
		}
	}
	// Owner and receiver see the same ETags and tokens.
	ownMS := parseMS(t, e.as("PROPFIND", calPath, map[string]string{"Depth": "0"}, propfindCollections))
	tok := mustProp(t, ownMS.get(calPath), "sync-token")
	if v := mustProp(t, r, "sync-token"); v != tok {
		t.Fatalf("token %s, owner's %s", v, tok)
	}

	// Writes go to the owner's storage and quota.
	before, _ := e.srv.Store().Usage(ctx, mailtest.ID('a'))
	bobBefore, _ := e.srv.Store().Usage(ctx, mailtest.ID('b'))
	put := e.bob("PUT", view+"b.ics", nil, event("b", ""))
	expect(t, put, http.StatusCreated)
	g := e.as("GET", calPath+"b.ics", nil, "")
	expect(t, g, http.StatusOK, "UID:b")
	if g.hdr.Get("ETag") != put.hdr.Get("ETag") {
		t.Fatalf("ETags differ: %s %s", g.hdr.Get("ETag"), put.hdr.Get("ETag"))
	}
	after, _ := e.srv.Store().Usage(ctx, mailtest.ID('a'))
	bobAfter, _ := e.srv.Store().Usage(ctx, mailtest.ID('b'))
	if after.Bytes != before.Bytes+int64(len(event("b", "")))+storage.DAVObjectOverhead || bobAfter.Bytes != bobBefore.Bytes {
		t.Fatalf("usage owner %d -> %d, receiver %d -> %d", before.Bytes, after.Bytes, bobBefore.Bytes, bobAfter.Bytes)
	}
	// UID conflicts name the receiver's URL.
	expect(t, e.bob("PUT", view+"c.ics", nil, event("a", "")), http.StatusForbidden, "no-uid-conflict", view+"a.ics")

	// Sync through the receiver's URL.
	ms = parseMS(t, e.bob("REPORT", view, nil, syncBody("")))
	if len(ms.Responses) != 2 || ms.get(view+"a.ics") == nil || ms.get(view+"b.ics") == nil {
		t.Fatalf("initial sync %+v", ms)
	}
	tok = ms.SyncToken
	expect(t, e.as("PUT", calPath+"d.ics", nil, event("d", "")), http.StatusCreated)
	expect(t, e.as("DELETE", calPath+"a.ics", nil, ""), http.StatusNoContent)
	ms = parseMS(t, e.bob("REPORT", view, nil, syncBody(tok)))
	if ms.get(view+"d.ics") == nil || len(ms.Responses) != 2 {
		t.Fatalf("changes %+v", ms)
	}
	if d := ms.get(view + "a.ics"); d == nil || !strings.Contains(d.Status, "404") {
		t.Fatalf("deletion %+v", d)
	}
	// The same token works on the owner's URL.
	ms = parseMS(t, e.as("REPORT", calPath, nil, syncBody(tok)))
	if ms.get(calPath+"d.ics") == nil {
		t.Fatalf("owner's sync %+v", ms)
	}

	// Multiget and queries answer with the receiver's URLs.
	body := `<?xml version="1.0"?><c:calendar-multiget xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><d:getetag/><c:calendar-data/></d:prop>
<d:href>` + view + `b.ics</d:href><d:href>` + calPath + `b.ics</d:href></c:calendar-multiget>`
	ms = parseMS(t, e.bob("REPORT", view, map[string]string{"Depth": "1"}, body))
	if d := mustProp(t, ms.get(view+"b.ics"), "calendar-data"); !strings.Contains(d, "UID:b") {
		t.Fatal(d)
	}
	if r := ms.get(calPath + "b.ics"); r == nil || !strings.Contains(r.Status, "404") {
		t.Fatalf("owner's URL for the receiver: %+v", r)
	}
	ms = parseMS(t, e.bob("REPORT", view, map[string]string{"Depth": "1"}, calQuery("20250101T000000Z", "20260101T000000Z")))
	for _, x := range ms.Responses {
		if !strings.HasPrefix(x.Href, view) {
			t.Fatalf("query href %s", x.Href)
		}
	}
	// Object properties do not name the owner either.
	ms = parseMS(t, e.bob("PROPFIND", view+"b.ics", map[string]string{"Depth": "0"}, `<d:propfind xmlns:d="DAV:"><d:prop><d:owner/><d:getetag/></d:prop></d:propfind>`))
	if _, ok := ms.get(view + "b.ics").prop("owner"); ok {
		t.Fatal("owner of an object shown")
	}

	// The receiver's name and colour are its own.
	patch := `<?xml version="1.0"?><d:propertyupdate xmlns:d="DAV:" xmlns:a="http://apple.com/ns/ical/"><d:set><d:prop><d:displayname>Family</d:displayname><a:calendar-color>#FF0000FF</a:calendar-color></d:prop></d:set></d:propertyupdate>`
	parseMS(t, e.bob("PROPPATCH", view, nil, patch))
	ms = parseMS(t, e.bob("PROPFIND", view, map[string]string{"Depth": "0"}, propfindCollections))
	if v := mustProp(t, ms.get(view), "displayname"); v != "Family" {
		t.Fatalf("receiver's name %q", v)
	}
	if v := mustProp(t, ms.get(view), "calendar-color"); v != "#FF0000FF" {
		t.Fatalf("receiver's colour %q", v)
	}
	ownMS = parseMS(t, e.as("PROPFIND", calPath, map[string]string{"Depth": "0"}, propfindCollections))
	if v := mustProp(t, ownMS.get(calPath), "displayname"); v != "Calendar" {
		t.Fatalf("owner's name changed to %q", v)
	}
	if _, ok := ownMS.get(calPath).prop("calendar-color"); ok {
		t.Fatal("owner's colour changed")
	}
	// Other properties stay the owner's.
	desc := `<?xml version="1.0"?><d:propertyupdate xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:set><d:prop><c:calendar-description>x</c:calendar-description></d:prop></d:set></d:propertyupdate>`
	if ms := parseMS(t, e.bob("PROPPATCH", view, nil, desc)); !strings.Contains(ms.Responses[0].Propstat[0].Status, "403") {
		t.Fatalf("description changed by the receiver: %+v", ms)
	}
	// Nothing new can be created in a received calendar's place.
	expect(t, e.bob("MKCALENDAR", bobCalHome+"shared~new/", nil, ""), http.StatusForbidden)
}

func TestShareReadOnly(t *testing.T) {
	e := newEnv(t)
	expect(t, e.as("PUT", calPath+"a.ics", nil, event("a", "")), http.StatusCreated)
	e.share(map[byte]string{'b': storage.ShareRead})
	view := e.receivedPath('b', bobCalHome)
	ms := parseMS(t, e.bob("PROPFIND", view, map[string]string{"Depth": "0"}, propfindCollections))
	privs := mustProp(t, ms.get(view), "current-user-privilege-set")
	if !strings.Contains(privs, "<d:read/>") || !strings.Contains(privs, "read-free-busy") || !strings.Contains(privs, "read-current-user-privilege-set") || strings.Contains(privs, "write") || strings.Contains(privs, "bind") {
		t.Fatalf("privileges %s", privs)
	}
	expect(t, e.bob("GET", view+"a.ics", nil, ""), http.StatusOK, "UID:a")
	expect(t, e.bob("PUT", view+"b.ics", nil, event("b", "")), http.StatusForbidden, "need-privileges")
	expect(t, e.bob("PUT", view+"a.ics", nil, event("a", "LOCATION:x\r\n")), http.StatusForbidden, "need-privileges")
	expect(t, e.bob("DELETE", view+"a.ics", nil, ""), http.StatusForbidden, "need-privileges")
	patch := `<?xml version="1.0"?><d:propertyupdate xmlns:d="DAV:"><d:set><d:prop><d:displayname>Mine</d:displayname></d:prop></d:set></d:propertyupdate>`
	if ms := parseMS(t, e.bob("PROPPATCH", view, nil, patch)); !strings.Contains(ms.Responses[0].Propstat[0].Status, "403") {
		t.Fatalf("read-only receiver renamed it: %+v", ms)
	}
	expect(t, e.as("GET", calPath+"a.ics", nil, ""), http.StatusOK, "UID:a")
}

func TestShareRevokedAtOnce(t *testing.T) {
	e := newEnv(t)
	expect(t, e.as("PUT", calPath+"a.ics", nil, event("a", "")), http.StatusCreated)
	c := e.share(map[byte]string{'b': storage.ShareReadWrite})
	view := e.receivedPath('b', bobCalHome)
	expect(t, e.bob("PUT", view+"b.ics", nil, event("b", "")), http.StatusCreated)
	// Made read-only: the next write is refused.
	if err := e.srv.Store().SetDAVShares(context.Background(), mailtest.ID('a'), c.ID, []storage.DAVShareSpec{{Receiver: mailtest.ID('b'), Access: storage.ShareRead}}, nil); err != nil {
		t.Fatal(err)
	}
	expect(t, e.bob("PUT", view+"c.ics", nil, event("c", "")), http.StatusForbidden, "need-privileges")
	// Removed: gone on the next request.
	if err := e.srv.Store().SetDAVShares(context.Background(), mailtest.ID('a'), c.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	expect(t, e.bob("GET", view+"a.ics", nil, ""), http.StatusNotFound)
	expect(t, e.bob("PROPFIND", view, map[string]string{"Depth": "0"}, ""), http.StatusNotFound)
	expect(t, e.bob("REPORT", view, nil, syncBody("")), http.StatusNotFound)
	ms := parseMS(t, e.bob("PROPFIND", bobCalHome, map[string]string{"Depth": "1"}, propfindCollections))
	if ms.get(view) != nil {
		t.Fatal("removed share still listed")
	}
}

func TestShareOtherOrganisation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	// Carol is in the same organisation through another domain.
	c := e.share(map[byte]string{'c': storage.ShareRead})
	carolHome := "/dav/calendars/carol@example.de/"
	view := e.receivedPath('c', carolHome)
	expect(t, e.do("PROPFIND", view, carol, carolPW, map[string]string{"Depth": "0"}, ""), http.StatusMultiStatus)
	// The domain moves to another organisation: ignored, but kept.
	e.cfg.Domains[1].Organisation = "org-other"
	e.reload()
	expect(t, e.do("PROPFIND", view, carol, carolPW, map[string]string{"Depth": "0"}, ""), http.StatusNotFound)
	ms := parseMS(t, e.do("PROPFIND", carolHome, carol, carolPW, map[string]string{"Depth": "1"}, propfindCollections))
	if ms.get(view) != nil {
		t.Fatal("share across organisations listed")
	}
	if l, _ := e.srv.Store().DAVShares(ctx, mailtest.ID('a'), c.ID); len(l) != 1 {
		t.Fatalf("share not kept: %+v", l)
	}
	// Back in the organisation, it works again.
	e.cfg.Domains[1].Organisation = "org-acme"
	e.reload()
	expect(t, e.do("PROPFIND", view, carol, carolPW, map[string]string{"Depth": "0"}, ""), http.StatusMultiStatus)

	// A share with a mailbox of another organisation (not made through
	// the account page) never counts.
	if err := e.srv.Store().SetDAVShares(ctx, mailtest.ID('a'), c.ID, []storage.DAVShareSpec{{Receiver: mailtest.ID('d'), Access: storage.ShareReadWrite}}, nil); err != nil {
		t.Fatal(err)
	}
	daveView := e.receivedPath('d', "/dav/calendars/dave@other.test/")
	expect(t, e.do("PUT", daveView+"x.ics", dave, davePW, nil, event("x", "")), http.StatusNotFound)
	expect(t, e.do("GET", daveView, dave, davePW, nil, ""), http.StatusNotFound)
}

func TestShareDelete(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	expect(t, e.as("PUT", calPath+"a.ics", nil, event("a", "")), http.StatusCreated)
	c := e.share(map[byte]string{'b': storage.ShareRead, 'c': storage.ShareReadWrite})
	view := e.receivedPath('b', bobCalHome)
	// The receiver's DELETE removes only its share, even read-only.
	expect(t, e.bob("DELETE", view, nil, ""), http.StatusNoContent)
	expect(t, e.as("GET", calPath+"a.ics", nil, ""), http.StatusOK, "UID:a")
	if l, _ := e.srv.Store().DAVShares(ctx, mailtest.ID('a'), c.ID); len(l) != 1 || l[0].Receiver != mailtest.ID('c') {
		t.Fatalf("shares %+v", l)
	}
	expect(t, e.bob("PROPFIND", view, map[string]string{"Depth": "0"}, ""), http.StatusNotFound)
	// The owner deleting the calendar removes its shares.
	expect(t, e.as("DELETE", calPath, nil, ""), http.StatusNoContent)
	if l, _ := e.srv.Store().ReceivedDAVShares(ctx, mailtest.ID('c')); len(l) != 0 {
		t.Fatalf("shares of a deleted calendar: %+v", l)
	}
}

func TestShareQuotaOfOwner(t *testing.T) {
	e := newEnv(t)
	e.cfg.Mailboxes[0].QuotaBytes = 2000
	e.reload()
	e.share(map[byte]string{'b': storage.ShareReadWrite})
	view := e.receivedPath('b', bobCalHome)
	expect(t, e.bob("PUT", view+"a.ics", nil, event("a", "")), http.StatusCreated)
	big := event("b", "DESCRIPTION:"+strings.Repeat("x", 2000)+"\r\n")
	expect(t, e.bob("PUT", view+"b.ics", nil, big), http.StatusInsufficientStorage, "quota-not-exceeded")
	if u, _ := e.srv.Store().Usage(context.Background(), mailtest.ID('b')); u.Bytes != 0 {
		t.Fatalf("receiver charged %d", u.Bytes)
	}
}

func TestTeamCollections(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	const team = "office@example.org"
	teamID := mailtest.ID('e')
	e.cfg.Mailboxes = append(e.cfg.Mailboxes, config.Mailbox{StorageID: teamID, Address: team, Kind: config.KindShared, DisplayName: "Office",
		Grants: []config.Grant{{StorageID: mailtest.ID('b'), Rights: []string{config.RightRead}}, {StorageID: mailtest.ID('a'), Rights: []string{config.RightWrite}}}})
	e.reload()
	view := bobCalHome + TeamName(teamID, storage.DefaultCalendar) + "/"
	aliceView := "/dav/calendars/alice@example.org/" + TeamName(teamID, storage.DefaultCalendar) + "/"

	// Created on first use, listed in each holder's home.
	ms := parseMS(t, e.bob("PROPFIND", bobCalHome, map[string]string{"Depth": "1"}, propfindCollections))
	r := ms.get(view)
	if v := mustProp(t, r, "displayname"); v != "Calendar (Office)" {
		t.Fatalf("displayname %q", v)
	}
	if privs := mustProp(t, r, "current-user-privilege-set"); strings.Contains(privs, "write") {
		t.Fatalf("Read gives %s", privs)
	}
	ms = parseMS(t, e.bob("PROPFIND", "/dav/addressbooks/bob@example.org/", map[string]string{"Depth": "1"}, propfindCollections))
	if ms.get("/dav/addressbooks/bob@example.org/"+TeamName(teamID, storage.DefaultAddressBook)+"/") == nil {
		t.Fatal("team contacts missing")
	}
	expect(t, e.bob("PUT", view+"x.ics", nil, event("x", "")), http.StatusForbidden, "need-privileges")
	// Write gives read-write; data and quota are the team's.
	expect(t, e.as("PUT", aliceView+"t.ics", nil, event("t", "")), http.StatusCreated)
	expect(t, e.bob("GET", view+"t.ics", nil, ""), http.StatusOK, "UID:t")
	if u, _ := e.srv.Store().Usage(ctx, teamID); u.Bytes == 0 {
		t.Fatal("team not charged")
	}
	if u, _ := e.srv.Store().Usage(ctx, mailtest.ID('a')); u.Bytes != 0 {
		t.Fatalf("holder charged %d", u.Bytes)
	}
	// A name set by a holder keeps the team out of the stored one.
	patch := `<?xml version="1.0"?><d:propertyupdate xmlns:d="DAV:"><d:set><d:prop><d:displayname>Rota (Office)</d:displayname></d:prop></d:set></d:propertyupdate>`
	parseMS(t, e.as("PROPPATCH", aliceView, nil, patch))
	if c, _ := e.srv.Store().DAVCollection(ctx, teamID, davobj.Calendar, storage.DefaultCalendar); c.DisplayName != "Rota" {
		t.Fatalf("team calendar named %q", c.DisplayName)
	}
	// Holders cannot delete a team calendar over the protocol.
	expect(t, e.as("DELETE", aliceView, nil, ""), http.StatusForbidden)
	// Without the grant, it is gone at once.
	e.cfg.Mailboxes[len(e.cfg.Mailboxes)-1].Grants = e.cfg.Mailboxes[len(e.cfg.Mailboxes)-1].Grants[1:]
	e.reload()
	expect(t, e.bob("GET", view+"t.ics", nil, ""), http.StatusNotFound)
	// A personal mailbox's calendars are not team calendars, even for
	// someone it is delegated to with Read.
	e.cfg.Mailboxes[0].Grants = []config.Grant{{StorageID: mailtest.ID('b'), Rights: []string{config.RightRead}}}
	e.reload()
	if !e.srv.Directory().Rights(mailtest.ID('a'), mailtest.ID('b')).Has(config.Read) {
		t.Fatal("the delegation is not in effect")
	}
	aliceAsTeam := bobCalHome + TeamName(mailtest.ID('a'), storage.DefaultCalendar) + "/"
	expect(t, e.bob("PROPFIND", aliceAsTeam, map[string]string{"Depth": "0"}, ""), http.StatusNotFound)
	expect(t, e.bob("GET", aliceAsTeam+"x.ics", nil, ""), http.StatusNotFound)
	ms = parseMS(t, e.bob("PROPFIND", bobCalHome, map[string]string{"Depth": "1"}, propfindCollections))
	for _, x := range ms.Responses {
		if strings.Contains(x.Href, mailtest.ID('a')) {
			t.Fatalf("a delegated personal calendar is listed: %s", x.Href)
		}
	}
}

// A read-write receiver may not set more on an address book than its
// owner may: Apple's calendar properties are refused there for both.
func TestShareAddressBookProperties(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	st := e.srv.Store()
	if err := st.EnsureDefaultDAVCollections(ctx, mailtest.ID('a')); err != nil {
		t.Fatal(err)
	}
	book, err := st.DAVCollection(ctx, mailtest.ID('a'), davobj.AddressBook, storage.DefaultAddressBook)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetDAVShares(ctx, mailtest.ID('a'), book.ID, []storage.DAVShareSpec{{Receiver: mailtest.ID('b'), Access: storage.ShareReadWrite}}, nil); err != nil {
		t.Fatal(err)
	}
	view := e.receivedPath('b', "/dav/addressbooks/bob@example.org/")
	for _, prop := range []string{`<a:calendar-order>1</a:calendar-order>`, `<a:calendar-color>#FF0000</a:calendar-color>`} {
		patch := `<?xml version="1.0"?><d:propertyupdate xmlns:d="DAV:" xmlns:a="http://apple.com/ns/ical/"><d:set><d:prop>` + prop + `</d:prop></d:set></d:propertyupdate>`
		for who, r := range map[string]resp{
			"owner":    e.as("PROPPATCH", "/dav/addressbooks/alice@example.org/contacts/", nil, patch),
			"receiver": e.bob("PROPPATCH", view, nil, patch),
		} {
			if ms := parseMS(t, r); !strings.Contains(ms.Responses[0].Propstat[0].Status, "403") {
				t.Fatalf("%s set %s on an address book: %+v", who, prop, ms)
			}
		}
	}
}
