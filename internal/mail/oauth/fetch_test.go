package oauth_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/oauth"
)

// fakeResolver answers every name from a table.
type fakeResolver map[string][]string

func (f fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	list, ok := f[host]
	if !ok {
		return nil, errors.New("no such host")
	}
	var out []netip.Addr
	for _, s := range list {
		out = append(out, netip.MustParseAddr(s))
	}
	return out, nil
}

func TestPublicAddress(t *testing.T) {
	for s, want := range map[string]bool{
		"93.184.216.34": true, "2606:2800:220:1::1": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false, "169.254.169.254": false,
		"100.64.0.1": false, "0.0.0.0": false, "255.255.255.255": false, "224.0.0.1": false, "198.18.0.1": false,
		"::1": false, "::": false, "fe80::1": false, "fd00::1": false, "ff02::1": false, "::ffff:127.0.0.1": false,
		"::ffff:10.0.0.1": false, "64:ff9b::a00:1": false, "2002:a00:1::": false,
	} {
		if got := oauth.PublicAddress(netip.MustParseAddr(s)); got != want {
			t.Errorf("%s: %v", s, got)
		}
	}
}

// The fetch client refuses names that resolve to anything not public,
// before connecting.
func TestFetchRefusesPrivateAddresses(t *testing.T) {
	res := fakeResolver{
		"loopback.test": {"127.0.0.1"}, "private.test": {"10.0.0.5"}, "metadata.test": {"169.254.169.254"},
		"v6loop.test": {"::1"}, "v6local.test": {"fe80::1"}, "ula.test": {"fd12::1"}, "cgnat.test": {"100.64.1.1"},
		"mixed.test": {"93.184.216.34", "10.0.0.1"}, "mapped.test": {"::ffff:192.168.0.1"},
	}
	c := oauth.NewFetchClient(res, nil, nil)
	for host := range res {
		_, err := c.Get("https://" + host + "/client.json")
		if err == nil || !strings.Contains(err.Error(), "non-public") {
			t.Errorf("%s: %v", host, err)
		}
	}
	// IP literals are checked too.
	for _, u := range []string{"https://127.0.0.1/x", "https://[::1]/x", "https://10.0.0.1/x"} {
		if _, err := c.Get(u); err == nil || !strings.Contains(err.Error(), "non-public") {
			t.Errorf("%s: %v", u, err)
		}
	}
}

// docServer serves metadata documents over TLS on 127.0.0.1, reachable as
// example.com (the name in httptest's certificate).
type docServer struct {
	srv     *httptest.Server
	base    string
	fetches atomic.Int32
	docs    map[string]func(id string) (int, string)
}

func newDocServer(t *testing.T) *docServer {
	d := &docServer{docs: map[string]func(string) (int, string){}}
	d.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.fetches.Add(1)
		f, ok := d.docs[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		status, body := f(d.base + r.URL.Path)
		if status == http.StatusFound {
			w.Header().Set("Location", "https://example.com/elsewhere")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(d.srv.Close)
	u, _ := url.Parse(d.srv.URL)
	d.base = "https://example.com:" + u.Port()
	return d
}

func (d *docServer) options(o *oauth.Options) {
	pool := x509.NewCertPool()
	pool.AddCert(d.srv.Certificate())
	o.Resolver = fakeResolver{"example.com": {"127.0.0.1"}}
	o.AllowAddress = func(a netip.Addr) bool { return a.IsLoopback() }
	o.TLSConfig = &tls.Config{RootCAs: pool}
}

func goodDoc(name string) func(string) (int, string) {
	return func(id string) (int, string) {
		return 200, `{"client_id":"` + id + `","client_name":"` + name + `","redirect_uris":["` + redirect + `"],` +
			`"grant_types":["authorization_code","refresh_token"],"response_types":["code"],"token_endpoint_auth_method":"none"}`
	}
}

func TestMetadataDocuments(t *testing.T) {
	d := newDocServer(t)
	d.docs["/good.json"] = goodDoc("Claude")
	d.docs["/other-id.json"] = func(string) (int, string) {
		return 200, `{"client_id":"https://evil.example/x.json","redirect_uris":["` + redirect + `"]}`
	}
	d.docs["/large.json"] = func(id string) (int, string) {
		return 200, `{"client_id":"` + id + `","redirect_uris":["` + redirect + `"],"x":"` + strings.Repeat("a", oauth.MaxDocumentBytes) + `"}`
	}
	d.docs["/secret.json"] = func(id string) (int, string) {
		return 200, `{"client_id":"` + id + `","redirect_uris":["` + redirect + `"],"token_endpoint_auth_method":"client_secret_basic"}`
	}
	d.docs["/moved.json"] = func(string) (int, string) { return http.StatusFound, "" }
	d.docs["/http-return.json"] = func(id string) (int, string) {
		return 200, `{"client_id":"` + id + `","redirect_uris":["http://app.example.com/cb"]}`
	}
	e := newEnv(t, d.options)
	p := newPKCE("abc")

	// A good document: the program connects by its address.
	id := d.base + "/good.json"
	e.signIn()
	req := e.authorize(id, p)
	resp, body := e.do("GET", "/account/api/connect/"+req, "", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"name":"Claude"`) || !strings.Contains(body, `"host":"example.com"`) ||
		!strings.Contains(body, `"self_reported":true`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	code := e.consent(req, "read")
	if status, tk := e.exchange(id, code, p); status != 200 {
		t.Fatalf("exchange: %d %+v", status, tk)
	}
	// It is cached: a second authorization does not fetch again.
	n := d.fetches.Load()
	e.authorize(id, p)
	if d.fetches.Load() != n {
		t.Fatal("fetched again within the cache time")
	}
	e.clk.add(oauth.MetadataTTL + time.Second)
	e.authorize(id, p)
	if d.fetches.Load() != n+1 {
		t.Fatal("not fetched again after the cache time")
	}

	// Bad documents are refused in the browser, never redirected to.
	for _, path := range []string{"/other-id.json", "/large.json", "/secret.json", "/moved.json", "/http-return.json", "/missing.json"} {
		resp, body := e.do("GET", authorizeURL(d.base+path, p, nil), "", "", nil)
		if resp.StatusCode != 400 || resp.Header.Get("Location") != "" || !strings.Contains(body, "description could not be loaded") {
			t.Errorf("%s: %d %s", path, resp.StatusCode, body)
		}
	}
	// Addresses that are not documents: http, a query, no path.
	for _, bad := range []string{"http://example.com/c.json", d.base + "/c.json?x=1", d.base + "/", d.base + "/a/../c.json"} {
		resp, _ := e.do("GET", authorizeURL(bad, p, nil), "", "", nil)
		if resp.StatusCode != 400 {
			t.Errorf("%s: %d", bad, resp.StatusCode)
		}
	}
}

// Without the test's allowance, a document on a loopback address is never
// fetched.
func TestMetadataDocumentOnLoopbackRefused(t *testing.T) {
	d := newDocServer(t)
	d.docs["/good.json"] = goodDoc("Claude")
	e := newEnv(t, func(o *oauth.Options) {
		d.options(o)
		o.AllowAddress = nil
	})
	resp, _ := e.do("GET", authorizeURL(d.base+"/good.json", newPKCE("abc"), nil), "", "", nil)
	if resp.StatusCode != 400 || d.fetches.Load() != 0 {
		t.Fatalf("%d, %d fetches", resp.StatusCode, d.fetches.Load())
	}
}
