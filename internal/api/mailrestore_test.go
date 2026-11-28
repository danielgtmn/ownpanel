package api

import (
	"testing"
)

// The routes of restoring a mailbox: the panel decides; without backup
// targets that can be used here a restore is a conflict.
func TestMailRestoreRoutes(t *testing.T) {
	e := newMailEnvWith(t, &fakeTransferService{})
	wantStatus(t, e.as("PUT", "/api/settings", `{"mail_host":"mail.example.net"}`), 200, "")
	wantStatus(t, e.as("POST", "/api/mail/domains", `{"domain":"example.com"}`), 201, "")
	wantStatus(t, e.as("POST", "/api/mail/domains/example.com/mailboxes", `{"local_part":"info","password":"mailbox-password-1"}`), 201, "")
	base := "/api/mail/domains/example.com/mailboxes/info"

	rec := e.as("GET", base+"/restore", "")
	wantStatus(t, rec, 200, "")
	if rec.Body.String() != "null\n" {
		t.Fatalf("no restore yet: %q", rec.Body)
	}
	wantStatus(t, e.as("GET", base+"/backups", ""), 409, "not available")
	wantStatus(t, e.as("POST", base+"/restore", `{"target":"t","snapshot":"20261128T030000Z-0123456789abcdef"}`), 409, "not available")
	wantStatus(t, e.as("POST", base+"/restore", `{"target":1}`), 400, "JSON")
	wantStatus(t, e.as("DELETE", base+"/restore", ""), 404, "")
	for _, m := range []string{"GET", "POST", "DELETE"} {
		wantStatus(t, e.as(m, "/api/mail/domains/example.com/mailboxes/nobody/restore", `{}`), 404, "")
	}
	wantStatus(t, e.as("GET", "/api/mail/domains/example.com/mailboxes/nobody/backups", ""), 404, "")
}
