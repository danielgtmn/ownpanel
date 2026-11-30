package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// runAppsPublicAllow is `ownpaneld apps-public-allow`, run as root by
// ownpanel-apps-setup (#240): it reads the networks the app service
// allows on the public ports of databases (state/public-allow on the app
// disk, a file of the app user's) and prints them for root's packet
// filter, one "4|6 <port> <prefix>" line each. The file is opened below
// the app disk without following a link, must be a small regular file of
// the owner of the disk, and every line is checked: only ports of -ports,
// only network addresses with their prefix length, at most
// apps.MaxPublicAllow networks per port. Otherwise it fails and the
// filter stays as it is. A network inside another one of the same port is
// left out (the filter's sets refuse overlapping ranges).
func runAppsPublicAllow(args []string) error {
	fs := flag.NewFlagSet("apps-public-allow", flag.ExitOnError)
	work := fs.String("work", "/var/lib/ownpanel-apps/work", "the app disk")
	ports := fs.String("ports", "", "OWNPANEL_APPS_PUBLIC_PORTS")
	fs.Parse(args)
	first, last, err := parsePorts(*ports)
	if err != nil {
		return fmt.Errorf("-ports: %w", err)
	}
	f, err := openBelow(*work, "state", "public-allow")
	var data []byte
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		data, err = io.ReadAll(io.LimitReader(f, 64<<10))
		f.Close()
		if err != nil {
			return err
		}
	}
	allow, err := parsePublicAllow(data, first, last)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(os.Stdout)
	for _, a := range allow {
		family := 4
		if a.prefix.Addr().Is6() {
			family = 6
		}
		fmt.Fprintf(w, "%d %d %s\n", family, a.port, a.prefix)
	}
	return w.Flush()
}

// publicAllow is one network allowed on a public port.
type publicAllow struct {
	port   int
	prefix netip.Prefix
}

// parsePublicAllow checks the allow file: "<port> <prefix>" per line, the
// port within first-last, the prefix a network address (no host bits, no
// zone, no IPv4 in IPv6). The result is sorted, without duplicates and
// without networks inside another of the same port.
func parsePublicAllow(data []byte, first, last int) ([]publicAllow, error) {
	var out []publicAllow
	count := map[int]int{}
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil, nil
	}
	for n, line := range strings.Split(text, "\n") {
		port, pfx, ok := strings.Cut(line, " ")
		p, err1 := strconv.Atoi(port)
		prefix, err2 := netip.ParsePrefix(pfx)
		if !ok || err1 != nil || err2 != nil || strconv.Itoa(p) != port || p < first || p > last ||
			prefix != prefix.Masked() || prefix.Addr().Zone() != "" || prefix.Addr().Is4In6() || prefix.String() != pfx {
			return nil, fmt.Errorf("line %d of the allowed networks is not valid", n+1)
		}
		if count[p]++; count[p] > apps.MaxPublicAllow {
			return nil, fmt.Errorf("line %d: too many networks for port %d", n+1, p)
		}
		out = append(out, publicAllow{p, prefix})
	}
	slices.SortFunc(out, func(a, b publicAllow) int {
		if a.port != b.port {
			return a.port - b.port
		}
		if c := a.prefix.Addr().Compare(b.prefix.Addr()); c != 0 {
			return c
		}
		return a.prefix.Bits() - b.prefix.Bits()
	})
	out = slices.Compact(out)
	// Drop the networks another of the same port contains: two prefixes
	// either nest or do not meet at all.
	return slices.DeleteFunc(slices.Clone(out), func(a publicAllow) bool {
		return slices.ContainsFunc(out, func(b publicAllow) bool {
			return b != a && b.port == a.port && b.prefix.Bits() <= a.prefix.Bits() && b.prefix.Contains(a.prefix.Addr())
		})
	}), nil
}
