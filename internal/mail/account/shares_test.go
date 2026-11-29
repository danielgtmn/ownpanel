package account

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
)

// Sharing calendars and address books from the self-service area (G4b).
func TestCollectionShares(t *testing.T) {
	e := newEnv(t)
	cfg := *e.cfg
	cfg.Domains = append(cfg.Domains, config.Domain{Name: "other.example"})
	cfg.Mailboxes = append(cfg.Mailboxes,
		config.Mailbox{StorageID: mailtest.ID('c'), Address: "carl@other.example", PasswordHash: mailtest.CheapHash("carl-password-1")},
		config.Mailbox{StorageID: mailtest.ID('d'), Address: "team@example.org", Kind: config.KindShared},
		config.Mailbox{StorageID: mailtest.ID('e'), Address: "office@other.example", Kind: config.KindShared},
	)
	if err := e.srv.Load(context.Background(), &cfg); err != nil {
		t.Fatal(err)
	}
	cookie := e.signIn(address, password)
	const path = "/account/api/collections/calendar/calendar/shares"
	// The default calendar is made by the listing.
	want(t, e.do(req{method: "GET", path: "/account/api/collections", cookie: cookie}), 200, `"shares":[]`)
	want(t, e.do(req{method: "GET", path: path, cookie: cookie}), 200, `{"shares":[]}`)
	// Suggestions: the personal mailboxes of the organisation but one's own.
	want(t, e.do(req{method: "GET", path: "/account/api/collections/people", cookie: cookie}), 200, `{"people":[{"address":"bob@example.org","display_name":""}]}`)

	for body, msg := range map[string]string{
		`{"shares":[{"address":"alice@example.org","access":"read"}]}`:                                                   "yourself",
		`{"shares":[{"address":"carl@other.example","access":"read"}]}`:                                                  "no mailbox carl@other.example in your organisation",
		`{"shares":[{"address":"nobody@example.org","access":"read"}]}`:                                                  "no mailbox",
		`{"shares":[{"address":"team@example.org","access":"read"}]}`:                                                    "shared mailbox",
		`{"shares":[{"address":"bob@example.org","access":"all"}]}`:                                                      "Choose what",
		`{"shares":[{"address":"bob@example.org","access":"read"},{"address":"BOB@example.org","access":"read-write"}]}`: "twice",
	} {
		want(t, e.do(req{method: "PUT", path: path, body: body, cookie: cookie}), 400, msg)
	}
	// A shared mailbox of another organisation answers like a missing
	// one: nothing about other organisations shows.
	outside := e.do(req{method: "PUT", path: path, body: `{"shares":[{"address":"office@other.example","access":"read"}]}`, cookie: cookie})
	want(t, outside, 400, "There is no mailbox office@other.example in your organisation.")
	if strings.Contains(outside.Body.String(), "shared") {
		t.Fatalf("revealed a shared mailbox of another organisation: %s", outside.Body)
	}
	want(t, e.do(req{method: "PUT", path: "/account/api/collections/calendar/nope/shares", body: `{"shares":[]}`, cookie: cookie}), 404, "")
	// Changing needs the app's own requests.
	want(t, e.do(req{method: "PUT", path: path, body: `{"shares":[]}`, cookie: cookie, header: map[string]string{CSRFHeader: ""}}), 403, "")
	want(t, e.do(req{method: "PUT", path: path, body: `{"shares":[]}`}), 401, "")

	want(t, e.do(req{method: "PUT", path: path, cookie: cookie, body: `{"shares":[{"address":"Bob@example.org","access":"read-write"}]}`}),
		200, `{"shares":[{"address":"bob@example.org","display_name":"","access":"read-write","active":true}]}`)
	want(t, e.do(req{method: "GET", path: "/account/api/collections", cookie: cookie}), 200, `"shares":[{"address":"bob@example.org"`)

	// Bob sees it and may remove it from his list.
	bobCookie := e.signIn("bob@example.org", "bob-password-1")
	rec := e.do(req{method: "GET", path: "/account/api/collections/received", cookie: bobCookie})
	want(t, rec, 200, `"display_name":"Calendar (alice@example.org)"`)
	var got struct {
		Received []receivedView `json:"received"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Received) != 1 {
		t.Fatalf("%s %v", rec.Body, err)
	}
	r := got.Received[0]
	if r.Kind != "calendar" || r.OwnerAddress != address || r.Access != "read-write" || r.Name != "Calendar" {
		t.Fatalf("%+v", r)
	}
	// Alice cannot remove it as if she were the receiver.
	want(t, e.do(req{method: "DELETE", path: "/account/api/collections/received/" + r.ID, cookie: cookie}), 404, "")
	want(t, e.do(req{method: "DELETE", path: "/account/api/collections/received/" + r.ID, cookie: bobCookie}), 204, "")
	want(t, e.do(req{method: "GET", path: path, cookie: cookie}), 200, `{"shares":[]}`)

	// A share whose receiver left the organisation is kept and shown as
	// not in effect; it can stay in the list, but not be made anew.
	want(t, e.do(req{method: "PUT", path: path, cookie: cookie, body: `{"shares":[{"address":"bob@example.org","access":"read"}]}`}), 200, `"active":true`)
	moved := cfg
	moved.Domains = []config.Domain{{Name: "example.org", Organisation: "org-a"}, {Name: "other.example"}}
	moved.Mailboxes = append([]config.Mailbox{}, cfg.Mailboxes...)
	moved.Mailboxes[1].Address = "bob@other.example"
	if err := e.srv.Load(context.Background(), &moved); err != nil {
		t.Fatal(err)
	}
	cookie = e.signIn(address, password)
	want(t, e.do(req{method: "GET", path: path, cookie: cookie}), 200, `"address":"bob@other.example","display_name":"","access":"read","active":false`)
	want(t, e.do(req{method: "PUT", path: path, cookie: cookie, body: `{"shares":[{"address":"bob@other.example","access":"read-write"}]}`}), 200, `"active":false`)
	want(t, e.do(req{method: "PUT", path: path, cookie: cookie, body: `{"shares":[{"address":"carl@other.example","access":"read"}]}`}), 400, "in your organisation")
	bobCookie = e.signIn("bob@other.example", "bob-password-1")
	want(t, e.do(req{method: "GET", path: "/account/api/collections/received", cookie: bobCookie}), 200, `{"received":[]}`)
}
