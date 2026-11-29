package smtpd

import (
	"net/netip"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/mail/auth"
)

// TestFromAligned: only SPF or DKIM of exactly the From domain makes a
// message From-aligned (G5a: replies to invitations), never a sibling
// domain, the HELO name, or several From addresses.
func TestFromAligned(t *testing.T) {
	ss := &session{ip: netip.MustParseAddr("198.51.100.20")}
	pass := func(d string) []auth.DKIMResult { return []auth.DKIMResult{{Result: auth.Pass, Domain: d}} }
	for _, c := range []struct {
		name string
		v    verdict
		want bool
	}{
		{"spf of the from domain", verdict{fromDomains: []string{"remote.test"}, spf: auth.SPFResult{Result: auth.Pass, Domain: "remote.test"}}, true},
		{"dkim of the from domain", verdict{fromDomains: []string{"remote.test"}, dkim: pass("remote.test")}, true},
		{"dkim of a sibling", verdict{fromDomains: []string{"a.remote.test"}, dkim: pass("b.remote.test")}, false},
		{"dkim of the parent", verdict{fromDomains: []string{"a.remote.test"}, dkim: pass("remote.test")}, false},
		{"spf of the helo name", verdict{fromDomains: []string{"remote.test"}, spf: auth.SPFResult{Result: auth.Pass, Domain: "remote.test", Helo: true}}, false},
		{"dkim failed", verdict{fromDomains: []string{"remote.test"}, dkim: []auth.DKIMResult{{Result: auth.Fail, Domain: "remote.test"}}}, false},
		{"two from domains", verdict{fromDomains: []string{"remote.test", "other.test"}, dkim: pass("remote.test")}, false},
		{"nothing", verdict{fromDomains: []string{"remote.test"}}, false},
	} {
		if got := ss.fromAligned(c.v); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
