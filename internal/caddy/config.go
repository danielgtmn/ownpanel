// Package caddy turns desired state into a complete Caddy JSON config and
// loads it through Caddy's admin API.
//
// The whole config is rebuilt and loaded on every change instead of patching
// individual routes. Caddy applies a load gracefully (no dropped connections)
// and ignores it when nothing changed, which makes reconciling idempotent.
package caddy

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// TLS modes.
const (
	TLSOff      = "off"      // plain HTTP only (local development)
	TLSInternal = "internal" // certificates from Caddy's built-in CA (testing)
	TLSACME     = "acme"     // public certificates via ACME (production)
)

// Options are the server-wide settings of the generated config.
type Options struct {
	AdminListen string // admin.listen (see Admin.Listen), kept stable across loads
	StorageDir  string // where Caddy keeps certificates and keys
	TLSMode     string
	HTTPPort    int
	HTTPSPort   int
	ACMEEmail   string // optional contact address for the certificate authority

	// PanelDomain, when set, is proxied to PanelUpstream (the daemon's own
	// host:port), so the panel gets a certificate like any site.
	PanelDomain   string
	PanelUpstream string

	// PanelIPs are the server's own addresses (IPv4/IPv6, without brackets).
	// Requests whose Host is one of them reach the panel directly, with a
	// certificate from Caddy's internal CA (browsers warn once): that is how
	// a fresh install is opened before it has a domain. Clients connecting to
	// a bare address send no SNI; Caddy then picks the certificate of the
	// local address, and falls back to the first public IPv4 (default_sni).
	PanelIPs []string
	// IPRedirect makes the PanelIPs routes redirect to https://PanelDomain
	// instead of serving the panel (once set up with a domain).
	IPRedirect bool

	// MailHost, when set, is the mail server's name: plain HTTP requests
	// for it below /.well-known/acme-challenge/ are passed to the panel,
	// which obtains the mail server's certificate itself. The route goes
	// into the server on the HTTP port only, never into a host matcher on
	// the HTTPS port, so Caddy does not request a certificate for it.
	MailHost string

	// MailWeb, when its Host is set, serves the mail host on the HTTPS
	// port for the people who read mail: see MailWeb.
	MailWeb MailWeb
	// MailWebSocket is the absolute path of the mail service's web socket
	// (ownpaneld mail -web); "" when the mail service has none. Build does
	// not use it: the panel copies it into MailWeb.Socket.
	MailWebSocket string

	// MailSetupHosts are names like autoconfig.<domain> and
	// autodiscover.<domain> that point to this server: the paths where
	// mail programs look for their settings (MailSetupPaths) are passed to
	// the panel, everything else answers 404. They get certificates like
	// sites, so only names known to point here belong in it. They are
	// matched before domain redirects and sites.
	MailSetupHosts []string
	// MailAutoconfigDomains are the active mail domains: when one of them
	// is a site's domain, MailAutoconfigWellKnown is passed to the panel
	// before the site's files.
	MailAutoconfigDomains []string

	// PreviewDomain, when set, serves the Previews of sites on
	// <label>.<PreviewDomain> (see Preview). One wildcard route takes all
	// names below it; names that are no preview answer 404. With TLS their
	// certificates are obtained on demand, during the first handshake for a
	// name, and only after Caddy asked PreviewPermission whether the name is
	// a preview, so no certificate is requested for versions nobody opens
	// and none for names that are not previews.
	PreviewDomain string
	// PreviewPermission is the URL Caddy asks (with "?domain=<name>")
	// before it obtains a certificate for a name below PreviewDomain; any
	// answer but 2xx refuses. Required with TLS when PreviewDomain is set.
	PreviewPermission string
}

// MailWeb is the site of the mail host (wiki/Groupware-Architecture.md,
// "G0"). The self-service API, calendars and contacts go to the mail
// service's web socket; everything else goes to the panel, which serves
// only the self-service web app on this name. The panel's own API and MCP
// are never routed here.
//
// Caddy does not obtain a certificate for Host: the panel already has one
// (it answers the ACME challenges for the name on the HTTP port) and
// Certificates are loaded as they are. Without certificates (none issued
// yet) the site is left out, except with TLSOff.
type MailWeb struct {
	Host         string
	Socket       string
	Certificates []Certificate
}

// Certificate is a PEM certificate chain and its private key. The key only
// travels to Caddy through the admin API; it is never logged.
type Certificate struct {
	CertPEM string
	KeyPEM  string
}

// Paths of the mail host passed to the mail service's web socket: the
// self-service API, calendars and contacts, and connecting AI programs by
// address (the authorization server of /mcp and its discovery documents).
var MailWebServicePaths = []string{"/dav", "/dav/*", "/.well-known/caldav", "/.well-known/carddav", "/account/api/*",
	"/oauth/*", "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/*",
	"/.well-known/oauth-authorization-server"}

// MailWebMCPPaths are passed to the web socket too, with a body limit of
// their own (MailWebMCPMaxBody): the mailbox's endpoint for AI programs.
// The panel's own /mcp stays on the panel domain.
var MailWebMCPPaths = []string{"/mcp"}

// Paths of the mail host that never reach anything (the panel's API).
var MailWebBlockedPaths = []string{"/api", "/api/*", "/mcp/*"}

// Request size limits on the mail host: uploads of calendar entries and
// contacts, requests of AI programs, and the plain page requests of the
// web app.
const (
	MailWebMaxBody    = 16 << 20
	MailWebMCPMaxBody = 32 << 20
	MailWebAppMaxBody = 64 << 10
)

// mailWebTag marks the loaded certificates of the mail host.
const mailWebTag = "ownpanel-mail-host"

// acmeChallengePath is where ACME HTTP-01 challenges are answered.
const acmeChallengePath = "/.well-known/acme-challenge/*"

// Where mail programs look for their settings.
const (
	MailAutoconfigPath      = "/mail/config-v1.1.xml"
	MailAutoconfigWellKnown = "/.well-known/autoconfig/mail/config-v1.1.xml"
	MailAutodiscoverPath    = "/autodiscover/autodiscover.xml"
)

// MailSetupPaths are the paths of MailSetupHosts passed to the panel.
var MailSetupPaths = []string{MailAutoconfigPath, MailAutoconfigWellKnown, MailAutodiscoverPath}

// Site is what the web server needs to know about one site.
type Site struct {
	Name    string
	Domains []string
	Root    string // absolute path served as web root
	Live    bool   // false until the first deployment exists
	// Previews are the site's releases served below Options.PreviewDomain.
	Previews []Preview
	// App, when set, makes the site an app (#143): its domains are passed
	// to the live version instead of serving Root (see App).
	App *App
}

// App is how the domains of a site that runs as an app reach it.
type App struct {
	// Upstream is the address of the live version ("127.0.0.1:port", see
	// AppUpstream), "" when it does not run: then a plain page says so.
	Upstream string
}

// Preview is one release served on <Label>.<PreviewDomain>. Only a request
// that carries Key, as PreviewQuery in the address or later in the cookie
// the first such request sets, gets the files: the host name alone is not a
// secret once a public certificate for it exists (certificates are logged
// publicly).
type Preview struct {
	Label string // lowercase DNS label
	Root  string // absolute path of the release directory
	Key   string // lowercase letters and digits, at least 20
	// App, when set, is a version of an app instead of files: every
	// request first asks the panel (AppPreviewPath), which records it and
	// starts the version when it does not run; only when the panel
	// answers 2xx is the request passed to Upstream.
	App *PreviewApp
}

// PreviewApp is the app part of a Preview.
type PreviewApp struct {
	// Upstream is where the version runs ("" while it does not).
	Upstream string
}

// AppPreviewPath is the panel's address Caddy asks before it passes a
// request to the preview of an app; the label follows. The request carries
// the preview's key in AppPreviewKeyHeader, set by Caddy.
const (
	AppPreviewPath      = "/api/previews/app/"
	AppPreviewKeyHeader = "X-Ownpanel-Preview-Key"
	// AppPreviewUpstreamHeader carries the address the config passes the
	// request on to ("" while it names none): the panel lets the request
	// through only when that is where the version runs now.
	AppPreviewUpstreamHeader = "X-Ownpanel-Preview-Upstream"
)

// PreviewQuery is the query parameter of a preview link that carries its
// key. A request with it is redirected to the same path without a query,
// setting the preview's cookie.
const PreviewQuery = "ownpanel-preview"

// Names of the cookie of a preview. Over HTTPS the prefix makes browsers
// insist on Secure, Path=/ and no Domain, so another preview (a sibling
// name) cannot set or overwrite it.
const (
	previewCookie       = "ownpanel_preview"
	securePreviewCookie = "__Host-ownpanel_preview"
	// previewCookieMaxAge is how long a browser may keep opening a preview
	// after its link was used once.
	previewCookieMaxAge = 7 * 24 * 60 * 60
)

var (
	previewLabelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	previewKeyRE   = regexp.MustCompile(`^[a-z0-9]{20,128}$`)
)

type obj = map[string]any

// Build returns the full Caddy config for the given sites and redirects
// (see Redirect; path redirects are only served for domains of a site).
func Build(opts Options, sites []Site, redirects ...Redirect) (obj, error) {
	switch opts.TLSMode {
	case TLSOff, TLSInternal, TLSACME:
	default:
		return nil, fmt.Errorf("unknown TLS mode %q", opts.TLSMode)
	}

	sorted := append([]Site(nil), sites...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	if len(opts.PanelIPs) > 0 && opts.PanelUpstream == "" {
		return nil, fmt.Errorf("access by IP address needs the panel's address")
	}
	ips, err := canonicalIPs(opts.PanelIPs)
	if err != nil {
		return nil, err
	}
	redirect := opts.IPRedirect && opts.PanelDomain != ""
	domainRedirects, pathRedirects, err := splitRedirects(redirects)
	if err != nil {
		return nil, err
	}

	routes := []obj{}
	if opts.PanelDomain != "" {
		if opts.PanelUpstream == "" {
			return nil, fmt.Errorf("panel domain %s needs the panel's address", opts.PanelDomain)
		}
		// reverse_proxy sets X-Forwarded-For/-Proto and has no body size
		// limit; ownpaneld enforces its own (512 MB uploads).
		routes = append(routes, obj{
			"match":    []obj{{"host": []string{opts.PanelDomain}}},
			"handle":   []obj{proxyTo(opts.PanelUpstream)},
			"terminal": true,
		})
	}
	if len(ips) > 0 {
		// Caddy's host matcher ignores the port and the brackets of IPv6
		// addresses, so the plain address matches "[2001:db8::1]:443" too.
		h := proxyTo(opts.PanelUpstream)
		if redirect {
			h = redirectTo(opts.panelURL() + "{http.request.uri}")
		}
		routes = append(routes, obj{
			"match":    []obj{{"host": ips}},
			"handle":   []obj{h},
			"terminal": true,
		})
	}
	mailWeb, err := opts.mailWebRoute()
	if err != nil {
		return nil, err
	}
	if mailWeb != nil {
		routes = append(routes, mailWeb)
	}
	// The setup names come before domain redirects and sites: the panel
	// lists only names that nobody but the mail domain's owner claimed,
	// so another person's redirect or site must not answer them.
	if len(opts.MailSetupHosts) > 0 {
		if opts.PanelUpstream == "" {
			return nil, fmt.Errorf("names for setting up mail programs need the panel's address")
		}
		hosts := append([]string(nil), opts.MailSetupHosts...)
		sort.Strings(hosts)
		routes = append(routes, obj{
			"match": []obj{{"host": hosts}},
			"handle": []obj{{"handler": "subroute", "routes": []obj{
				{"match": []obj{{"path": MailSetupPaths}}, "handle": []obj{proxyTo(opts.PanelUpstream)}},
				{"handle": []obj{{"handler": "static_response", "status_code": 404, "body": "Not found.\n"}}},
			}}},
			"terminal": true,
		})
	}
	previewRoute, err := buildPreviews(opts, sorted)
	if err != nil {
		return nil, err
	}
	if previewRoute != nil {
		routes = append(routes, previewRoute)
	}
	routes = append(routes, domainRedirects...)
	mailDomains := map[string]bool{}
	for _, d := range opts.MailAutoconfigDomains {
		mailDomains[d] = true
	}
	for _, s := range sorted {
		if len(s.Domains) == 0 {
			continue
		}
		var siteRoutes []obj
		var autoconfig []string
		for _, d := range s.Domains {
			if mailDomains[d] {
				autoconfig = append(autoconfig, d)
			}
		}
		if len(autoconfig) > 0 {
			if opts.PanelUpstream == "" {
				return nil, fmt.Errorf("settings for mail programs need the panel's address")
			}
			siteRoutes = append(siteRoutes, obj{
				"match":    []obj{{"host": autoconfig, "path": []string{MailAutoconfigWellKnown}}},
				"handle":   []obj{proxyTo(opts.PanelUpstream)},
				"terminal": true,
			})
		}
		var handlers []obj
		switch {
		case s.App != nil && s.Live:
			if s.App.Upstream == "" {
				handlers = []obj{{
					"handler":     "static_response",
					"status_code": 502,
					"headers":     obj{"Retry-After": []string{"10"}, "Cache-Control": []string{"no-store"}},
					"body":        "This site is not running right now.\n",
				}}
				break
			}
			if !ValidAppUpstream(s.App.Upstream) {
				return nil, fmt.Errorf("the address %q of the app of site %s is not an app's address", s.App.Upstream, s.Name)
			}
			handlers = appHandlers(s.App.Upstream, false)
		case s.Live && s.App == nil:
			handlers = []obj{
				{"handler": "vars", "root": s.Root},
				{"handler": "encode", "encodings": obj{"zstd": obj{}, "gzip": obj{}}},
				{"handler": "file_server"},
			}
		default:
			handlers = []obj{{
				"handler":     "static_response",
				"status_code": 503,
				"body":        "This site has no content yet.\n",
			}}
		}
		routes = append(routes, obj{
			"match":    []obj{{"host": s.Domains}},
			"handle":   []obj{{"handler": "subroute", "routes": append(append(siteRoutes, sitePathRedirects(pathRedirects, s.Domains)...), obj{"handle": handlers})}},
			"terminal": true,
		})
	}
	// Requests for hosts nobody claimed.
	routes = append(routes, obj{
		"handle": []obj{{"handler": "static_response", "status_code": 404, "body": "Unknown site.\n"}},
	})

	var mailRoute obj
	if opts.MailHost != "" {
		if opts.PanelUpstream == "" {
			return nil, fmt.Errorf("mail host %s needs the panel's address", opts.MailHost)
		}
		mailRoute = obj{
			"match":    []obj{{"host": []string{opts.MailHost}, "path": []string{acmeChallengePath}}},
			"handle":   []obj{proxyTo(opts.PanelUpstream)},
			"terminal": true,
		}
	}

	server := withTimeouts(obj{"routes": routes})
	servers := obj{"sites": server}
	if opts.TLSMode == TLSOff {
		server["listen"] = []string{fmt.Sprintf(":%d", opts.HTTPPort)}
		server["automatic_https"] = obj{"disable": true}
		if mailRoute != nil {
			server["routes"] = append([]obj{mailRoute}, routes...)
		}
	} else {
		server["listen"] = []string{fmt.Sprintf(":%d", opts.HTTPSPort)}
		if len(ips) > 0 {
			server["tls_connection_policies"] = []obj{{"default_sni": defaultSNI(ips)}}
			// Caddy's automatic HTTP->HTTPS redirect drops a non-standard
			// port and writes IPv6 addresses without brackets, so the
			// addresses get their own redirects. Caddy still adds its
			// redirects for domains to this server, after these routes.
			var redirects []obj
			for _, ip := range ips {
				to := opts.panelURL()
				if !redirect {
					to = "https://" + hostPort(bracket(ip), opts.HTTPSPort, 443)
				}
				redirects = append(redirects, obj{
					"match":    []obj{{"host": []string{ip}}},
					"handle":   []obj{redirectTo(to + "{http.request.uri}")},
					"terminal": true,
				})
			}
			servers["ip_http"] = withTimeouts(obj{"listen": []string{fmt.Sprintf(":%d", opts.HTTPPort)}, "routes": redirects})
		}
		// One server on the HTTP port: the mail host's challenges go first
		// into the existing one, or into one of their own. Caddy adds its
		// HTTP->HTTPS redirects (and answers its own challenges) there too.
		if mailRoute != nil {
			if httpServer, ok := servers["ip_http"].(obj); ok {
				httpServer["routes"] = append([]obj{mailRoute}, httpServer["routes"].([]obj)...)
			} else {
				servers["mail_http"] = withTimeouts(obj{"listen": []string{fmt.Sprintf(":%d", opts.HTTPPort)}, "routes": []obj{mailRoute}})
			}
		}
	}

	apps := obj{
		"http": obj{
			"http_port":  opts.HTTPPort,
			"https_port": opts.HTTPSPort,
			"servers":    servers,
		},
	}
	var policies []obj
	if len(ips) > 0 && opts.TLSMode != TLSOff {
		// No public CA issues certificates for these addresses here; the
		// internal CA does, whatever the mode.
		policies = append(policies, obj{"subjects": ips, "issuers": []obj{{"module": "internal"}}})
	}
	var issuers []obj
	switch opts.TLSMode {
	case TLSInternal:
		issuers = []obj{{"module": "internal"}}
	case TLSACME:
		if opts.ACMEEmail != "" {
			issuers = []obj{{"module": "acme", "email": opts.ACMEEmail}}
		}
	}
	tlsApp := obj{}
	var skip []string
	if opts.PreviewDomain != "" && opts.TLSMode != TLSOff {
		// Certificates for previews only on demand, one per name that is
		// opened, after asking the panel; never for the wildcard itself.
		p := obj{"subjects": []string{"*." + opts.PreviewDomain}, "on_demand": true}
		if issuers != nil {
			p["issuers"] = issuers
		}
		policies = append(policies, p)
		skip = append(skip, "*."+opts.PreviewDomain)
	}
	if issuers != nil {
		policies = append(policies, obj{"issuers": issuers})
	}
	automation := obj{}
	if len(policies) > 0 {
		automation["policies"] = policies
	}
	if opts.PreviewDomain != "" && opts.TLSMode != TLSOff {
		automation["on_demand"] = obj{"permission": obj{"module": "http", "endpoint": opts.PreviewPermission}}
	}
	if len(automation) > 0 {
		tlsApp["automation"] = automation
	}
	if mailWeb != nil && opts.TLSMode != TLSOff {
		// The panel's certificate for the mail host, and no certificate
		// management of Caddy's own for it.
		var pems []obj
		for _, c := range opts.MailWeb.Certificates {
			pems = append(pems, obj{"certificate": c.CertPEM, "key": c.KeyPEM, "tags": []string{mailWebTag}})
		}
		tlsApp["certificates"] = obj{"load_pem": pems}
		skip = append(skip, opts.MailWeb.Host)
	}
	if len(skip) > 0 {
		server["automatic_https"] = obj{"skip_certificates": skip}
	}
	if len(tlsApp) > 0 {
		apps["tls"] = tlsApp
	}
	if opts.TLSMode == TLSInternal || (len(ips) > 0 && opts.TLSMode != TLSOff) {
		// Never try to modify the system trust store from a daemon.
		apps["pki"] = obj{"certificate_authorities": obj{"local": obj{"install_trust": false}}}
	}

	return obj{
		"admin":   obj{"listen": opts.AdminListen},
		"storage": obj{"module": "file_system", "root": opts.StorageDir},
		"apps":    apps,
	}, nil
}

// buildPreviews returns the route that serves the previews below
// opts.PreviewDomain, or nil if previews are off.
func buildPreviews(opts Options, sites []Site) (obj, error) {
	pd := opts.PreviewDomain
	if pd == "" {
		return nil, nil
	}
	if !validHost(pd) {
		return nil, fmt.Errorf("preview domain %q is not a host name", pd)
	}
	if opts.TLSMode != TLSOff && opts.PreviewPermission == "" {
		return nil, fmt.Errorf("previews with certificates need the address Caddy asks for permission")
	}
	cookie := securePreviewCookie + "=%s; Path=/; Max-Age=%d; Secure; HttpOnly; SameSite=Lax"
	if opts.TLSMode == TLSOff {
		cookie = previewCookie + "=%s; Path=/; Max-Age=%d; HttpOnly; SameSite=Lax"
	}
	name := securePreviewCookie
	if opts.TLSMode == TLSOff {
		name = previewCookie
	}
	seen := map[string]bool{}
	var hosts []obj
	for _, s := range sites {
		for _, p := range s.Previews {
			switch {
			case !previewLabelRE.MatchString(p.Label):
				return nil, fmt.Errorf("preview label %q of site %s is not a DNS label", p.Label, s.Name)
			case !previewKeyRE.MatchString(p.Key):
				return nil, fmt.Errorf("preview key of site %s is not valid", s.Name)
			case p.App == nil && !filepath.IsAbs(p.Root):
				return nil, fmt.Errorf("preview root %q of site %s is not absolute", p.Root, s.Name)
			case p.App != nil && p.App.Upstream != "" && !ValidAppUpstream(p.App.Upstream):
				return nil, fmt.Errorf("the address %q of a preview of site %s is not an app's address", p.App.Upstream, s.Name)
			case p.App != nil && opts.PanelUpstream == "":
				return nil, fmt.Errorf("previews of apps need the panel's address")
			case seen[p.Label]:
				return nil, fmt.Errorf("preview label %q is used twice", p.Label)
			}
			seen[p.Label] = true
			hosts = append(hosts, obj{
				"match": []obj{{"host": []string{p.Label + "." + pd}}},
				"handle": []obj{{"handler": "subroute", "routes": []obj{
					{
						// The link from the panel: remember the key, drop it
						// from the address. The location is absolute, so a
						// path like //other.example stays on this host.
						"match": []obj{{"query": obj{PreviewQuery: []string{p.Key}}}},
						"handle": []obj{{
							"handler":     "static_response",
							"status_code": 303,
							"headers": obj{
								"Location":      []string{"{http.request.scheme}://{http.request.hostport}{http.request.uri.path}"},
								"Set-Cookie":    []string{fmt.Sprintf(cookie, p.Key, previewCookieMaxAge)},
								"Cache-Control": []string{"no-store"},
							},
						}},
						"terminal": true,
					},
					{
						"match":    []obj{{"header": obj{"Cookie": []string{"*" + name + "=" + p.Key + "*"}}}},
						"handle":   previewHandlers(opts, p),
						"terminal": true,
					},
					{"handle": []obj{{"handler": "static_response", "status_code": 403, "body": "Open this preview with its link from the panel.\n"}}},
				}}},
				"terminal": true,
			})
		}
	}
	sort.Slice(hosts, func(i, j int) bool {
		return hosts[i]["match"].([]obj)[0]["host"].([]string)[0] < hosts[j]["match"].([]obj)[0]["host"].([]string)[0]
	})
	inner := append(hosts, obj{"handle": []obj{{"handler": "static_response", "status_code": 404, "body": "Unknown preview.\n"}}})
	return obj{
		"match": []obj{{"host": []string{"*." + pd}}},
		"handle": []obj{
			// Previews are not for search engines.
			{"handler": "headers", "response": obj{"set": obj{"X-Robots-Tag": []string{"noindex, nofollow"}}}},
			{"handler": "subroute", "routes": inner},
		},
		"terminal": true,
	}, nil
}

// previewHandlers serve a preview whose key was shown.
func previewHandlers(opts Options, p Preview) []obj {
	if p.App == nil {
		return []obj{
			{"handler": "vars", "root": p.Root},
			{"handler": "encode", "encodings": obj{"zstd": obj{}, "gzip": obj{}}},
			{"handler": "file_server"},
		}
	}
	// Ask the panel first, like a forward-auth: the request goes to the
	// panel as a GET without its body, with the preview's key set here
	// (never the client's). A 2xx answer lets the request go on to the
	// next handler; any other answer is what the client gets.
	gate := proxyTo(opts.PanelUpstream)
	gate["rewrite"] = obj{"method": "GET", "uri": AppPreviewPath + p.Label}
	gate["headers"] = obj{"request": obj{
		"set": obj{AppPreviewKeyHeader: []string{p.Key}, AppPreviewUpstreamHeader: []string{orNone(p.App.Upstream)},
			"Content-Length": []string{"0"}},
		"delete": []string{"Cookie", "Authorization"},
	}}
	gate["transport"].(obj)["response_header_timeout"] = "30s"
	gate["handle_response"] = []obj{{
		"match":  obj{"status_code": []int{2}},
		"routes": []obj{{"handle": []obj{{"handler": "vars"}}}},
	}}
	if p.App.Upstream == "" {
		// The panel said it runs, but this config does not know where
		// yet: the next one will.
		return []obj{gate, {
			"handler": "static_response", "status_code": 503,
			"headers": obj{"Retry-After": []string{"3"}, "Cache-Control": []string{"no-store"}},
			"body":    "This preview is starting. Reload the page in a moment.\n",
		}}
	}
	return append([]obj{gate}, appHandlers(p.App.Upstream, true)...)
}

// Limits of requests to apps.
const (
	// AppMaxBody is the largest request body passed to an app.
	AppMaxBody = 100 << 20
	// AppResponseHeaderTimeout bounds how long an app may take to start
	// answering, counted once the request was passed on.
	AppResponseHeaderTimeout = "5m"
	// AppStreamCloseDelay is how long WebSockets and other upgraded
	// connections to an app stay open after a new config was loaded
	// (every change in the panel loads one); the version they reach is
	// stopped by then anyway when it was replaced.
	AppStreamCloseDelay = "1h"
)

// appClientHeaders are headers about the client or earlier proxies that a
// client could send to make an app believe something about it: they are
// removed before a request reaches an app. X-Forwarded-For, -Proto and
// -Host are set by the proxy itself (Caddy keeps a client's only from
// trusted proxies, and there are none); X-Real-Ip is replaced.
var appClientHeaders = []string{
	"Forwarded", "X-Forwarded-Port", "X-Forwarded-Server", "X-Forwarded-Prefix",
	"X-Forwarded-Ssl", "X-Forwarded-Scheme", "X-Url-Scheme", "X-Client-Ip", "X-Cluster-Client-Ip",
	"True-Client-Ip", "Cf-Connecting-Ip", "Fastly-Client-Ip", "X-Original-Forwarded-For",
	AppPreviewKeyHeader, AppPreviewUpstreamHeader,
}

// orNone is s, or "none" for an empty one (a header is never empty).
func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// appHandlers pass a request to an app listening on upstream.
// With preview, the preview's own cookie (its key) is taken out of the
// request's cookies, so it reaches neither the app nor its logs; the app's
// cookies stay.
func appHandlers(upstream string, preview bool) []obj {
	p := proxyTo(upstream)
	t := p["transport"].(obj)
	t["response_header_timeout"] = AppResponseHeaderTimeout
	p["stream_close_delay"] = AppStreamCloseDelay
	req := obj{
		"delete": appClientHeaders,
		"set":    obj{"X-Real-Ip": []string{"{http.request.remote.host}"}},
	}
	if preview {
		req["replace"] = obj{"Cookie": []obj{
			{"search_regexp": `(?:^|;\s*)(?:__Host-)?` + previewCookie + `=[^;]*`, "replace": ""},
			{"search_regexp": `^;\s*`, "replace": ""},
		}}
	}
	p["headers"] = obj{"request": req}
	return []obj{
		{"handler": "request_body", "max_size": AppMaxBody},
		p,
	}
}

// AppFirstPort is the lowest port an app may be reached on.
const (
	AppFirstPort = 1024
)

// ValidAppUpstream tells whether s is an address an app may be reached
// on: 127.0.0.1 and a port, nothing else.
func ValidAppUpstream(s string) bool {
	ap, err := netip.ParseAddrPort(s)
	if err != nil || ap.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) {
		return false
	}
	return int(ap.Port()) >= AppFirstPort && ap.String() == s
}

// mailWebRoute is the route of the mail host's site, or nil when there is
// none (see MailWeb).
func (o Options) mailWebRoute() (obj, error) {
	w := o.MailWeb
	if w.Host == "" || w.Socket == "" {
		return nil, nil
	}
	if w.Host == o.PanelDomain {
		// The panel domain is the panel; a mail host of the same name gets
		// no self-service site (the panel's mail health says so).
		return nil, nil
	}
	if o.TLSMode != TLSOff && len(w.Certificates) == 0 {
		return nil, nil
	}
	if o.PanelUpstream == "" {
		return nil, fmt.Errorf("mail host %s needs the panel's address", w.Host)
	}
	if !filepath.IsAbs(w.Socket) || filepath.Clean(w.Socket) != w.Socket {
		return nil, fmt.Errorf("the mail service's web socket %q is not an absolute path", w.Socket)
	}
	service := proxyTo("unix/" + w.Socket)
	service["transport"].(obj)["response_header_timeout"] = MailWebResponseHeaderTimeout
	return obj{
		"match": []obj{{"host": []string{w.Host}}},
		"handle": []obj{{"handler": "subroute", "routes": []obj{
			{
				"match":    []obj{{"path": MailWebServicePaths}},
				"handle":   []obj{{"handler": "request_body", "max_size": MailWebMaxBody}, service},
				"terminal": true,
			},
			{
				"match":    []obj{{"path": MailWebMCPPaths}},
				"handle":   []obj{{"handler": "request_body", "max_size": MailWebMCPMaxBody}, service},
				"terminal": true,
			},
			{
				"match":    []obj{{"path": MailWebBlockedPaths}},
				"handle":   []obj{{"handler": "static_response", "status_code": 404, "body": "Not found.\n"}},
				"terminal": true,
			},
			{"handle": []obj{{"handler": "request_body", "max_size": MailWebAppMaxBody}, proxyTo(o.PanelUpstream)}},
		}}},
		"terminal": true,
	}, nil
}

// validHost: a lowercase host name with a dot and no wildcard.
func validHost(h string) bool {
	if len(h) > 253 || !strings.Contains(h, ".") {
		return false
	}
	for _, l := range strings.Split(h, ".") {
		if !previewLabelRE.MatchString(l) {
			return false
		}
	}
	return true
}

// Timeouts of the HTTP servers. Sites and the panel share a server, so the
// values must suit both: downloads of large files and uploads of archives
// (up to 512 MB) on slow links. The idle timeouts are reset on every read
// or write that makes progress, so only a stalled connection is cut; the
// overall read limit bounds a client that trickles just enough to never
// stall. There is deliberately no overall write limit: it would cut off
// slow downloads of large files.
const (
	ServerReadHeaderTimeout = "10s" // all request headers
	ServerReadIdleTimeout   = "1m"  // a request body that stops arriving
	ServerReadTimeout       = "1h"  // a whole request (512 MB at ~1.2 Mbit/s)
	ServerWriteIdleTimeout  = "1m"  // a client that stops reading the response
	ServerIdleTimeout       = "2m"  // a kept-alive connection between requests
)

// Timeouts between Caddy and the panel.
const (
	ProxyDialTimeout = "5s"
	// ProxyResponseHeaderTimeout counts from the moment the request,
	// including its body, has been passed on: the panel needs it to unpack
	// and publish an archive.
	ProxyResponseHeaderTimeout = "10m"
	// MailWebResponseHeaderTimeout bounds the mail service's answers.
	MailWebResponseHeaderTimeout = "2m"
)

func withTimeouts(server obj) obj {
	server["read_header_timeout"] = ServerReadHeaderTimeout
	server["read_idle_timeout"] = ServerReadIdleTimeout
	server["read_timeout"] = ServerReadTimeout
	server["write_idle_timeout"] = ServerWriteIdleTimeout
	server["idle_timeout"] = ServerIdleTimeout
	return server
}

func proxyTo(upstream string) obj {
	return obj{
		"handler":   "reverse_proxy",
		"upstreams": []obj{{"dial": upstream}},
		"transport": obj{
			"protocol":                "http",
			"dial_timeout":            ProxyDialTimeout,
			"response_header_timeout": ProxyResponseHeaderTimeout,
		},
	}
}

func redirectTo(location string) obj {
	return obj{"handler": "static_response", "status_code": 308, "headers": obj{"Location": []string{location}}}
}

// panelURL is the panel's address on its domain, without a trailing slash.
func (o Options) panelURL() string {
	if o.TLSMode == TLSOff {
		return "http://" + hostPort(o.PanelDomain, o.HTTPPort, 80)
	}
	return "https://" + hostPort(o.PanelDomain, o.HTTPSPort, 443)
}

func hostPort(host string, port, standard int) string {
	if port == standard || port == 0 {
		return host
	}
	return host + ":" + strconv.Itoa(port)
}

func bracket(ip string) string {
	if a, err := netip.ParseAddr(ip); err == nil && a.Is6() {
		return "[" + ip + "]"
	}
	return ip
}

// canonicalIPs checks the addresses and returns them in canonical form,
// sorted (IPv4 first) and without duplicates.
func canonicalIPs(in []string) ([]string, error) {
	var addrs []netip.Addr
	for _, v := range in {
		a, err := netip.ParseAddr(v)
		if err != nil || a.Zone() != "" {
			return nil, fmt.Errorf("%q is not an IP address", v)
		}
		addrs = append(addrs, a.Unmap())
	}
	sort.Slice(addrs, func(i, j int) bool { return addrs[i].Less(addrs[j]) })
	var out []string
	for i, a := range addrs {
		if i == 0 || a != addrs[i-1] {
			out = append(out, a.String())
		}
	}
	return out, nil
}

// defaultSNI is the address whose certificate is served to clients that
// send no SNI and reached an address Caddy has no certificate for (e.g.
// behind NAT): the first public-looking IPv4, else the first public-looking
// address, else the first one.
func defaultSNI(ips []string) string {
	for _, want4 := range []bool{true, false} {
		for _, v := range ips {
			a := netip.MustParseAddr(v)
			if (!want4 || a.Is4()) && !a.IsLoopback() && !a.IsPrivate() {
				return v
			}
		}
	}
	return ips[0]
}
