package oauth

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"time"
)

// Fetching Client ID Metadata Documents: the address comes from whoever
// starts an authorization, so it is untrusted. The host is resolved here
// and every address it has must be public; the connection then goes to
// that checked address (no second lookup a rebinding name could answer
// differently). No proxy, no redirects, 5 s in all, small headers; the
// caller reads at most MaxDocumentBytes.

// MaxDocumentBytes bounds a metadata document.
const MaxDocumentBytes = 5 << 10

// FetchTimeout bounds one fetch.
const FetchTimeout = 5 * time.Second

// errRefusedAddress: the host has an address that is not public.
var errRefusedAddress = errors.New("refusing a non-public address")

// NewFetchClient returns the client that fetches metadata documents. res
// nil means net.DefaultResolver, allow nil PublicAddress.
func NewFetchClient(res Resolver, allow func(netip.Addr) bool, tc *tls.Config) *http.Client {
	if res == nil {
		res = net.DefaultResolver
	}
	if allow == nil {
		allow = PublicAddress
	}
	if tc == nil {
		tc = &tls.Config{}
	} else {
		tc = tc.Clone()
	}
	tc.MinVersion = tls.VersionTLS12
	dialer := &net.Dialer{Timeout: FetchTimeout}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		host, portStr, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		port, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil {
			return nil, err
		}
		var addrs []netip.Addr
		if ip, err := netip.ParseAddr(host); err == nil {
			addrs = []netip.Addr{ip}
		} else if addrs, err = res.LookupNetIP(ctx, "ip", host); err != nil {
			return nil, err
		}
		if len(addrs) == 0 {
			return nil, fmt.Errorf("%s has no address", host)
		}
		for _, a := range addrs {
			if !allow(a.Unmap()) {
				return nil, errRefusedAddress
			}
		}
		return dialer.DialContext(ctx, network, netip.AddrPortFrom(addrs[0].Unmap(), uint16(port)).String())
	}
	return &http.Client{
		Timeout: FetchTimeout,
		Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            dial,
			TLSClientConfig:        tc,
			TLSHandshakeTimeout:    FetchTimeout,
			ResponseHeaderTimeout:  FetchTimeout,
			MaxResponseHeaderBytes: 16 << 10,
			DisableKeepAlives:      true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

var refusedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // shared address space (carrier NAT)
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64: may lead to private IPv4
	netip.MustParsePrefix("64:ff9b:1::/48"), // local NAT64
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), // 6to4 embeds IPv4
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("::/96"), // IPv4-compatible (deprecated): embeds IPv4
}

// PublicAddress tells whether a is an address on the internet: not
// loopback, private, link-local, multicast, unspecified or reserved.
func PublicAddress(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsUnspecified() || a.IsLinkLocalUnicast() ||
		a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.Zone() != "" {
		return false
	}
	for _, p := range refusedPrefixes {
		if p.Contains(a) {
			return false
		}
	}
	return true
}
