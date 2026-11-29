package oauth_test

import (
	"context"
	"net/netip"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/oauth"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// A code from a request that named redirect_uri needs it at the token
// endpoint too (RFC 6749 4.1.3).
func TestTokenNeedsRedirectWhenGiven(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	id := e.registerClient("Claude")
	p := newPKCE("abc")
	code := e.consent(e.authorize(id, p), "read")
	status, tk := e.token(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {id}, "code_verifier": {p.verifier}})
	if status != 400 || tk.Error != "invalid_grant" {
		t.Fatalf("without redirect_uri: %d %+v", status, tk)
	}
}

// Requests from one network are bounded; the oldest makes room instead of
// refusing (others are not locked out by a flood).
func TestPendingPerNetwork(t *testing.T) {
	e := newEnv(t)
	id := e.registerClient("Claude")
	p := newPKCE("abc")
	first := e.authorize(id, p)
	for i := 0; i < oauth.MaxPendingPerNetwork; i++ {
		e.clk.add(time.Millisecond)
		e.authorize(id, p)
	}
	if resp, _ := e.do("GET", "/account/api/connect/"+first, "", "", nil); resp.StatusCode != 404 {
		t.Fatalf("oldest request kept: %d", resp.StatusCode)
	}
	// Another network is not affected.
	e.client.Transport = hostTransport{"198.51.100.7"}
	e.authorize(id, p)
}

// Two answers at once create one grant.
func TestDecideOnce(t *testing.T) {
	e := newEnv(t)
	e.signIn()
	id := e.registerClient("Claude")
	req := e.authorize(id, newPKCE("abc"))
	var wg sync.WaitGroup
	codes := make(chan int, 8) // 200 once, 404 (request used up) for the others
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, _ := e.account("POST", "/account/api/connect/"+req, `{"accept":true,"rights":["read"]}`)
			codes <- c
		}()
	}
	wg.Wait()
	close(codes)
	ok := 0
	for c := range codes {
		if c == 200 {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("%d answers succeeded", ok)
	}
}

// When the program table is full, a program with an authorization request
// in progress is not evicted by new registrations.
func TestRegistrationKeepsPendingPrograms(t *testing.T) {
	e := newEnv(t)
	st := e.srv.Store()
	ctx := context.Background()
	id := e.registerClient("Claude")
	e.authorize(id, newPKCE("abc"))
	// Fill the table with programs never authorised, all newer.
	for i := 1; i < oauth.MaxClients; i++ {
		if err := st.PutMCPClient(ctx, storage.MCPClient{ID: "fill-" + itoa(i), Kind: storage.MCPClientRegistered,
			RedirectURIs: []string{redirect}, Created: time.Now().Add(time.Hour)}, oauth.MaxClients); err != nil {
			t.Fatal(err)
		}
	}
	e.registerClient("Newcomer")
	if _, ok, _ := st.MCPClient(ctx, id); !ok {
		t.Fatal("program with a pending request was evicted")
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for ; i > 0; i /= 10 {
		s = string(rune('0'+i%10)) + s
	}
	return s
}

func TestIPv4CompatibleRefused(t *testing.T) {
	if oauth.PublicAddress(netip.MustParseAddr("::a00:1")) || oauth.PublicAddress(netip.MustParseAddr("::7f00:1")) {
		t.Fatal("IPv4-compatible addresses must be refused")
	}
}
