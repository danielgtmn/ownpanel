package account

import (
	"context"
	"testing"
)

// TestFreeBusySwitch: showing others when one is busy is on by default and
// is user data of the mail service, changed without the panel.
func TestFreeBusySwitch(t *testing.T) {
	e := newEnv(t)
	cookie := e.signIn(address, password)
	want(t, e.do(req{method: "GET", path: "/account/api/me", cookie: cookie}), 200, `"free_busy_shown":true`)
	rec := e.do(req{method: "PUT", path: "/account/api/free-busy", cookie: cookie, body: `{"shown":false}`})
	want(t, rec, 200, `"free_busy_shown":false`)
	hidden, err := e.srv.Store().FreeBusyHidden(context.Background(), e.mailbox().StorageID)
	if err != nil || !hidden {
		t.Fatalf("hidden %v %v", hidden, err)
	}
	want(t, e.do(req{method: "PUT", path: "/account/api/free-busy", cookie: cookie, body: `{}`}), 400, "")
	want(t, e.do(req{method: "PUT", path: "/account/api/free-busy", cookie: cookie, body: `{"shown":true}`}), 200, `"free_busy_shown":true`)
}
