// Package panel is the single place where the panel's operations are
// defined, including who may do what. HTTP, MCP and other front doors only
// authenticate and translate to and from it, so every one of them does
// exactly the same thing and enforces the same permissions.
package panel

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtmn/sesam/v2"
	"github.com/danielgtmn/sesam/v2/plugins/oauthserver"
	"github.com/danielgtmn/sesam/v2/plugins/password"
	"github.com/danielgtmn/sesam/v2/plugins/twofactor"

	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/deploy"
	"github.com/danielgtmn/ownpanel/internal/dns"
	"github.com/danielgtmn/ownpanel/internal/github"
	"github.com/danielgtmn/ownpanel/internal/gitsource"
	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/ownpanel/templates"
	"github.com/danielgtmn/panzerschrank"
)

// WebServer is what the service needs from the web server.
type WebServer interface {
	Load(ctx context.Context, cfg any) error
}

// Config is what New needs.
type Config struct {
	Store   *store.Store
	Deploys *deploy.Manager
	Web     WebServer
	// Caddy are the web server options. PanelDomain and ACMEEmail, when set,
	// come from the startup flags: they override (and lock) the settings.
	// PanelUpstream should always be set: without it the panel is not
	// served through the web server at all.
	Caddy caddy.Options
	// SetupCodeFile holds the one-time code for creating the first admin.
	SetupCodeFile string

	// ClientIP returns the address of the client of a request, for the
	// limits sesam counts itself (registering programs for OAuth). Behind
	// the local web server the peer is always the loopback address, so
	// the front door's own logic (X-Forwarded-For from loopback) goes
	// here. Nil: the peer address.
	ClientIP func(*http.Request) string
	// Secrets encrypts the tokens of DNS connections. Without it no DNS
	// connection can be added or used.
	Secrets *panzerschrank.Box
	// ServerIPs are the server's public addresses from -server-ip, which
	// domains should point at (see ParseServerIPs). Set, they override (and
	// lock) the addresses from the settings.
	ServerIPs []netip.Addr
	// Interfaces lists the machine's addresses, offered as suggestions and
	// served for the panel before setup; nil means DetectAddresses.
	Interfaces func() ([]netip.Addr, error)
	// CertRoots verify the panel domain's certificate in the readiness
	// check; nil means the system roots. Tests pass their own CA.
	CertRoots *x509.CertPool
	// CertCheckAddr is where that check connects; "" means
	// 127.0.0.1:<HTTPSPort>.
	CertCheckAddr string
	// NewDNSProvider returns a client for a DNS provider account; nil means
	// DefaultDNSProvider. Tests pass a fake.
	NewDNSProvider func(provider, token string) (dns.Provider, error)
	// Resolver looks up where domains point; nil means asking the domain's
	// authoritative nameservers directly (which sees a new record at once,
	// unlike a recursive resolver that caches "no such domain" for an hour),
	// falling back to the system resolver.
	Resolver dns.Resolver
	// Updates says where new releases come from and where the root-side
	// updater picks up requests. Without Dir, updates are not offered.
	Updates UpdatesConfig
	// Backups says where the root-side backup worker picks up its job and
	// requests, and how the panel connects to backup targets (backups.go).
	Backups BackupConfig

	// Mail is the mail service's admin socket (-mail-admin); nil means no
	// mail service is set up: mail domains, mailboxes and aliases are still
	// stored, but nothing is pushed. *config.Client satisfies it.
	Mail MailService
	// MailHost, when set, comes from -mail-host: it overrides (and locks)
	// the setting.
	MailHost string
	// MailTLSDir keeps the ACME account and the certificates of the mail
	// host; "" means none are obtained (tests).
	MailTLSDir string
	// Builds is the build service's socket (-build-worker); nil means
	// builds are not set up for this panel. *build.Client satisfies it.
	Builds BuildService
	// Runs hears about the steps of builds, on top of the runs they belong
	// to (which the panel updates itself); nil means nobody else does.
	Runs RunReporter
	// Sources fetches the source of a site's commit; nil means the site's
	// linked GitHub repository (runner.go).
	Sources SourceFetcher
	// Apps is the app service's socket (-app-service); nil means apps are
	// not set up for this panel. *apps.Client satisfies it.
	Apps AppService
	// AppsStateFile is install.sh's record of the app service
	// (apps.StateFile), read when the service does not answer.
	AppsStateFile string
	// BuildsStateFile is install.sh's record of the build environment
	// (build.StateFile); "" means there is none.
	BuildsStateFile string
	// MXResolver looks up MX records to activate mail domains; nil means
	// Resolver if it can, else (only when Resolver is nil too) asking the
	// authoritative nameservers.
	MXResolver dns.MXResolver

	// GitHub is where GitHub connections are made (github.go); nil means
	// github.com. Tests pass a client for a fake.
	GitHub *github.Client
	// TempDir is where large temporary files go: repositories fetched
	// from Git hosts for builds (up to about 2.5 GB each, two at a time).
	// "" means the system's temporary directory.
	TempDir string
}

// Service owns every use case of the panel.
type Service struct {
	store         *store.Store
	deploys       *deploy.Manager
	web           WebServer
	opts          caddy.Options
	setupCodeFile string

	now func() time.Time
	// auth signs people in (users, passwords, sessions, reset links; see
	// signin.go), pw is its password plugin, tf its two-factor plugin (nil
	// without Config.Secrets, see twofactor.go). passwordChecks bounds the
	// password checks in flight.
	auth *sesam.Auth
	pw   *password.Plugin
	tf   *twofactor.Plugin
	// oa is the OAuth server for programs like MCP connectors (oauth.go);
	// nil without a panel domain at startup. oauthBase is its address.
	oa             *oauthserver.Plugin
	oauthBase      string
	clientIP       func(*http.Request) string
	passwordChecks chan struct{}
	uploads        uploads

	// syncMu serializes Sync so concurrent changes cannot load configs out
	// of order.
	syncMu sync.Mutex
	// siteJobs are the scans of and restores from backups per site in
	// flight (backupsites.go).
	siteJobs siteJobs
	// unhealthyRetry is how soon Run retries while the web server is out of
	// sync. A field so tests can lower it.
	unhealthyRetry time.Duration
	// startupGrace is how long Run waits quietly at startup for the web
	// server, retrying every startupRetry. Fields so tests can lower them.
	startupGrace time.Duration
	startupRetry time.Duration

	secrets     *panzerschrank.Box
	serverIPs   []netip.Addr
	newProvider func(provider, token string) (dns.Provider, error)
	resolver    dns.Resolver
	dnsCache    *dnsCache

	// settingsMu guards settings; settingsWrite serializes changes to them.
	settingsMu    sync.RWMutex
	settings      settingsState
	settingsWrite sync.Mutex
	interfaces    func() ([]netip.Addr, error)
	certRoots     *x509.CertPool
	certAddr      string

	updates *updater
	backups *backups

	mail         MailService
	mailHostFlag string
	mx           dns.MXResolver
	certs        *mailCerts
	// mailSyncMu serializes mailSync, independent of syncMu.
	mailSyncMu sync.Mutex
	// mailEventsMu serializes recordMailEvents (the background loop and
	// an admin's change that catches up first).
	mailEventsMu sync.Mutex
	// failAccountEvent, when set (tests), makes recording an account event
	// fail.
	failAccountEvent func(config.Event) error
	// mailLeftOut is what buildMailConfig last left out, so it is logged
	// once (mailsync.go).
	mailLeftOutMu sync.Mutex
	mailLeftOut   string
	// mailHealth caches the outbound port check of MailHealth.
	mailHealth mailHealthState
	// setupHosts knows which names for setting up mail programs point
	// here (mailsetup.go).
	setupHosts setupHostsState
	// importRate limits imports per person (mailtransfer.go).
	importRate importRate
	// mailRestores are the restores of mailboxes from backups
	// (mailrestore.go).
	mailRestores mailRestores
	// mailboxBackupLists keep each mailbox's list of backups for a moment
	mailboxBackupLists mailboxBackupLists
	// previewSecret derives the addresses and keys of previews
	// (previews.go). Set once in New.
	previewSecret []byte
	// appKeyMu guards appKey, the app password key once read or made
	// (mailaccounts.go).
	appKeyMu sync.Mutex
	appKey   string

	appSites appSites
	// dbWork tracks databases being created (#241).
	dbWork databaseWork
	// installs are the installs of templates that run (#260);
	// installPoll, when set (tests), how often one reads the state of a
	// database it waits for.
	installs    installWork
	installPoll time.Duration
	// runCtx is the context of Run while it runs (runContext).
	runCtx atomic.Pointer[context.Context]
	// templates is the catalog of app templates (#243); nil is the
	// built-in one (tests set their own).
	templates []templates.Template
	// dbCA guards making the certificate authority of databases and
	// dbCACache (the one last unsealed), dbPorts choosing a public port
	// for one (#240).
	dbCA, dbPorts sync.Mutex
	dbCACache     databaseCACache

	builds          BuildService
	buildsStateFile string
	apps            AppService
	appsStateFile   string
	// build runs builds of sites (sitebuild.go); runner builds runs
	// (runner.go).
	build  buildConfig
	runner *buildRunner
	// github talks to GitHub; githubFlows are connections waiting for the
	// person to come back from GitHub; githubRepos caches repository
	// lists (github.go).
	github      *github.Client
	githubFlows githubFlows
	githubRepos githubRepoCache
	// githubHooks limits GitHub's deliveries (github_webhook.go).
	githubHooks githubHooks
	// gitChecks limits connections people make to Git hosts, gitHooks
	// the notifications of Git hosts (gitsource.go, gitnotify.go).
	gitChecks gitChecks
	gitHooks  gitHooks
	// gitCheckSlots and gitFetchSlots bound connections to Git hosts
	// (gitslots.go); gitTips resolves branches after notifications
	// (gitnotify.go); gitTempDir is where fetches keep temporary files.
	gitCheckSlots slotLimiter
	gitFetchSlots slotLimiter
	gitTips       gitTips
	gitTempDir    string
}

// New returns a Service. It rejects invalid web server options up front, and
// a panel domain that a site already uses.
func New(cfg Config) (*Service, error) {
	if _, err := caddy.Build(cfg.Caddy, nil); err != nil {
		return nil, err
	}
	s := &Service{
		store:           cfg.Store,
		deploys:         cfg.Deploys,
		web:             cfg.Web,
		opts:            cfg.Caddy,
		setupCodeFile:   cfg.SetupCodeFile,
		now:             time.Now,
		passwordChecks:  make(chan struct{}, maxPasswordChecks),
		unhealthyRetry:  2 * time.Second,
		startupGrace:    15 * time.Second,
		startupRetry:    250 * time.Millisecond,
		secrets:         cfg.Secrets,
		clientIP:        cfg.ClientIP,
		serverIPs:       slices.Clone(cfg.ServerIPs),
		newProvider:     cfg.NewDNSProvider,
		resolver:        cfg.Resolver,
		dnsCache:        newDNSCache(),
		interfaces:      cfg.Interfaces,
		certRoots:       cfg.CertRoots,
		certAddr:        cfg.CertCheckAddr,
		updates:         newUpdater(cfg.Updates),
		backups:         newBackups(cfg.Backups),
		mail:            cfg.Mail,
		builds:          cfg.Builds,
		buildsStateFile: cfg.BuildsStateFile,
		apps:            cfg.Apps,
		appsStateFile:   cfg.AppsStateFile,
		build:           newBuildConfig(cfg.Runs, cfg.Sources, time.Now()),
		runner:          newBuildRunner(),
		mx:              cfg.MXResolver,
		certs:           newMailCerts(cfg.MailTLSDir, cfg.Caddy.TLSMode),
		github:          cfg.GitHub,
	}
	if s.github == nil {
		s.github = DefaultGitHub()
	}
	s.gitTempDir = cfg.TempDir
	s.gitCheckSlots = slotLimiter{size: gitCheckSlots, perKey: gitCheckPerKey}
	s.gitFetchSlots = slotLimiter{size: gitFetchSlots, perKey: gitFetchPerKey}
	// Repository addresses may not point back at this server.
	gitsource.SetOwnAddresses(func() []netip.Addr {
		own := s.effectiveServerIPs()
		if ifs, err := s.interfaces(); err == nil {
			own = append(own, ifs...)
		}
		return own
	})
	// Builds report to their runs (and to cfg.Runs); commits come from the
	// site's repository (GitHub or any Git host) unless the caller fetches them itself.
	s.build.runs = runReporter{s: s, extra: cfg.Runs}
	if cfg.Sources == nil {
		s.build.sources = siteSources{s}
	}
	if cfg.MailHost != "" {
		d, err := store.NormalizeDomain(cfg.MailHost)
		if err != nil {
			return nil, fmt.Errorf("mail host: %w", err)
		}
		s.mailHostFlag = d
	}
	if s.interfaces == nil {
		s.interfaces = DetectAddresses
	}
	if s.newProvider == nil {
		s.newProvider = DefaultDNSProvider
	}
	if s.resolver == nil {
		s.resolver = dns.NewAuthoritative(net.DefaultResolver)
	}
	if s.mx == nil {
		if mx, ok := s.resolver.(dns.MXResolver); ok {
			s.mx = mx
		} else {
			s.mx = noMX{}
		}
	}
	if d := cfg.Caddy.PanelDomain; d != "" && s.store != nil {
		sites, err := s.store.Sites(context.Background())
		if err != nil {
			return nil, err
		}
		for _, site := range sites {
			if slices.Contains(site.Domains, d) {
				return nil, fmt.Errorf("panel domain %s is already used by site %q", d, site.Name)
			}
		}
	}
	if d := s.mailHostFlag; d != "" && s.store != nil {
		sites, err := s.store.Sites(context.Background())
		if err != nil {
			return nil, err
		}
		for _, site := range sites {
			if slices.Contains(site.Domains, d) {
				return nil, fmt.Errorf("mail host %s is already used by site %q", d, site.Name)
			}
		}
	}
	if s.store != nil {
		if err := s.loadSettings(context.Background()); err != nil {
			return nil, err
		}
		if err := s.initPreviewSecret(context.Background()); err != nil {
			return nil, fmt.Errorf("preview secret: %w", err)
		}
		if err := s.initAuth(context.Background()); err != nil {
			return nil, fmt.Errorf("sign-in: %w", err)
		}
	}
	return s, nil
}

// Site is what callers see of a site.
type Site struct {
	Name    string   `json:"name"`
	Domains []string `json:"domains"`
	Owner   string   `json:"owner"`
	// Kind is "static" (files) or "app" (a program that keeps running).
	Kind string `json:"kind"`
	// App are the settings of an app site (nil for static sites).
	App      *AppSettings `json:"app,omitempty"`
	Current  string       `json:"current_release"`
	Releases []string     `json:"releases"`
	// Versions are the kept releases, newest first, with their state.
	Versions []Version `json:"versions"`
	// PreviewAddresses: versions can be opened on their own address (an
	// admin has set a domain for previews).
	PreviewAddresses bool `json:"preview_addresses"`
	// Backups: older versions can be looked for in backups (backup targets
	// are set up). Only set when a single site is read (Site).
	Backups bool `json:"backups,omitempty"`
	// BackupExcluded: the site's files are left out of every backup.
	BackupExcluded bool `json:"backup_excluded"`
	// BackupExclusionOffered: the actor may leave the site out of backups
	// (or take it in again) and it matters: a target backs up sites, or
	// the site is left out already.
	BackupExclusionOffered bool `json:"backup_exclusion_offered"`
	// Install is how far the install of the template the site comes from
	// got, while it runs (#260). Only set when a single site is read.
	Install *TemplateInstallState `json:"install,omitempty"`
}

// Version is one kept release of a site.
type Version struct {
	ID string `json:"id"`
	// Kind is "static" (files) or "app". A site keeps the versions of the
	// kind it had before (#216); they cannot be made live.
	Kind string `json:"kind"`
	Live bool   `json:"live"`
	// Pending: published without being made live, and not live since.
	Pending bool `json:"pending"`
	// PreviewURL opens this version on its own address, whether it is live
	// or not; "" when previews have no addresses. Anyone with the link can
	// open it.
	PreviewURL string `json:"preview_url"`
	// PullRequest is the number of the pull request this version is the
	// preview of (0 for none); it is removed when the pull request is
	// closed, unless it was made live.
	PullRequest int `json:"pull_request,omitempty"`
	// RestoredFrom is the id of the version in a backup this one was
	// restored from ("" if it was not restored).
	RestoredFrom string `json:"restored_from,omitempty"`
	// App is the state of a version of an app site (nil for static
	// sites).
	App *AppVersionState `json:"app,omitempty"`
}

func (s *Service) view(site store.Site) Site {
	return Site{
		Name:             site.Name,
		Domains:          site.Domains,
		Owner:            site.Owner,
		Kind:             siteKind(site),
		Current:          s.deploys.Current(site.Name),
		Releases:         s.deploys.Releases(site.Name),
		Versions:         s.versionsView(site),
		PreviewAddresses: s.previewsServed(),
		BackupExcluded:   site.BackupExcluded,
	}
}

func siteKind(site store.Site) string {
	if site.Kind == store.SiteKindApp {
		return "app"
	}
	return "static"
}

// visibleSite returns a site the actor may see. Sites it may not see answer
// NotFound like missing ones, so names do not leak.
func (s *Service) visibleSite(ctx context.Context, a Actor, name string) (store.Site, error) {
	if err := needAuth(a); err != nil {
		return store.Site{}, err
	}
	site, err := s.store.Site(ctx, name)
	if err != nil {
		return store.Site{}, storeError(err)
	}
	if !a.canSee(site) {
		return store.Site{}, errorf(NotFound, "site not found")
	}
	return site, nil
}

func needWrite(a Actor) error {
	if a.ReadOnly {
		return errorf(Forbidden, "this access token can only read")
	}
	return nil
}

// Sites lists the sites the actor may see, sorted by name.
func (s *Service) Sites(ctx context.Context, a Actor) ([]Site, error) {
	if err := needAuth(a); err != nil {
		return nil, err
	}
	all, err := s.store.Sites(ctx)
	if err != nil {
		return nil, storeError(err)
	}
	out := []Site{}
	for _, site := range all {
		if a.canSee(site) {
			out = append(out, s.view(site))
		}
	}
	views := make([]*Site, len(out))
	for i := range out {
		views[i] = &out[i]
	}
	s.offerSiteExclusion(ctx, a, views...)
	s.withApp(ctx, views...)
	return out, nil
}

// Site returns one site.
func (s *Service) Site(ctx context.Context, a Actor, name string) (Site, error) {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return Site{}, err
	}
	v := s.view(site)
	// One look at the targets for both: Backups counts any target (older
	// backups of one that no longer backs up sites can still hold
	// versions); the switch only one that backs up sites now.
	c := s.backupCover(ctx)
	if ok, _ := backupVersionsOpen(a, site); ok && !a.ReadOnly && site.Kind != store.SiteKindApp {
		v.Backups = c.Any
	}
	v.BackupExclusionOffered = needWrite(a) == nil && (c.Sites || v.BackupExcluded)
	s.withApp(ctx, &v)
	v.Install = s.siteInstall(ctx, site)
	return v, nil
}

// SaveSite creates a site (owned by the actor) or replaces its domains. If
// only the web server update fails, the site is saved: it is returned
// together with a NotSynced error.
func (s *Service) SaveSite(ctx context.Context, a Actor, name string, domains []string) (view Site, _ error) {
	defer s.offerSiteExclusion(ctx, a, &view)
	return s.saveSite(ctx, a, name, domains, nil)
}

// saveSite is SaveSite; with app it creates a site that runs as an app
// (CreateAppSite), and never changes an existing one.
func (s *Service) saveSite(ctx context.Context, a Actor, name string, domains []string, app *AppSettings) (Site, error) {
	if err := needAuth(a); err != nil {
		return Site{}, err
	}
	clean, err := store.NormalizeDomains(domains)
	if err != nil {
		return Site{}, storeError(err)
	}
	if d := s.PanelDomain(); d != "" && slices.Contains(clean, d) {
		return Site{}, errorf(Invalid, "domain %q is the address of the panel itself", d)
	}
	if d := s.MailHost(); d != "" && slices.Contains(clean, d) {
		return Site{}, errorf(Invalid, "domain %q is the name of the mail server", d)
	}
	for _, d := range clean {
		if s.underPreviewDomain(d) {
			return Site{}, errUnderPreviewDomain(d, s.PreviewDomain())
		}
	}

	existing, err := s.store.Site(ctx, name)
	var site store.Site
	action := "site.domains"
	switch {
	case err == nil:
		if !a.canSee(existing) || app != nil {
			// Creating would fail anyway; say so without revealing more.
			return Site{}, errorf(Conflict, "the site name %q is already taken", name)
		}
		if err := needWrite(a); err != nil {
			return Site{}, err
		}
		if err := s.othersMailDomainName(ctx, a, clean, existing.Domains); err != nil {
			return Site{}, err
		}
		site, err = s.store.SetDomains(ctx, name, clean)
	case errors.Is(err, store.ErrNotFound):
		if err := needWrite(a); err != nil {
			return Site{}, err
		}
		if a.Sites != nil {
			return Site{}, errorf(Forbidden, "this access token is limited to certain sites and cannot create new ones")
		}
		if a.Via == ViaSystem {
			return Site{}, errorf(Forbidden, "sites must be created by a user")
		}
		if err := s.othersMailDomainName(ctx, a, clean, nil); err != nil {
			return Site{}, err
		}
		if err := store.ValidateName(name); err != nil {
			return Site{}, storeError(err)
		}
		action = "site.create"
		if app != nil {
			action = "site.create-app"
		}
		site, err = s.createSite(ctx, name, clean, a.UserID, app)
	}
	if err != nil {
		return Site{}, s.domainError(ctx, a, err)
	}
	s.record(ctx, a, action, name, strings.Join(site.Domains, ", "))
	v := s.view(site)
	s.withApp(ctx, &v)
	return v, s.syncSaved(ctx)
}

// createSite stores a new site. Files left behind by an earlier site of
// the same name (a removal that failed) are removed first, so they never
// become the new site's releases. syncMu keeps removeOrphanSites from
// deciding about the name meanwhile.
func (s *Service) createSite(ctx context.Context, name string, domains []string, owner string, app *AppSettings) (store.Site, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if err := s.deploys.Remove(name); err != nil {
		return store.Site{}, newError(Internal, err)
	}
	if app != nil {
		return s.store.CreateAppSite(ctx, name, domains, owner, store.SiteApp{HealthPath: app.HealthPath,
			HealthTimeoutSeconds: app.HealthTimeoutSeconds, Preset: app.Preset, Dockerfile: app.Dockerfile, Image: app.Image,
			User: app.User, MemoryBytes: app.MemoryBytes}, app.Port)
	}
	return s.store.CreateSite(ctx, name, domains, owner)
}

// domainError hides the name of a site the actor may not see when a domain
// is taken by it.
func (s *Service) domainError(ctx context.Context, a Actor, err error) error {
	var taken *store.DomainTakenError
	if errors.As(err, &taken) {
		if other, e := s.store.Site(ctx, taken.Site); e != nil || !a.canSee(other) {
			return &Error{Kind: Invalid, Msg: fmt.Sprintf("domain %q is already used by another site", taken.Domain), Err: err}
		}
	}
	return storeError(err)
}

// DeleteSite stops serving a site, then removes its files. If the web server
// cannot be updated the files stay for now, so nothing is served from a
// half-removed directory; the next successful sync removes them
// (removeOrphanSites).
func (s *Service) DeleteSite(ctx context.Context, a Actor, name string) error {
	return s.deleteSite(ctx, a, name, false)
}

// deleteSite is DeleteSite; byInstall: an install of a template removes
// the site it created (no one else may while it runs, installHolds).
func (s *Service) deleteSite(ctx context.Context, a Actor, name string, byInstall bool) error {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return err
	}
	if err := needWrite(a); err != nil {
		return err
	}
	if a.Sites != nil {
		return errorf(Forbidden, "this access token is limited to certain sites and cannot delete sites")
	}
	if !byInstall {
		if err := s.installHolds(ctx, name); err != nil {
			return err
		}
	}
	// A restore from a backup that is still running would otherwise add its
	// version to a new site of the same name created meanwhile. Holding its
	// slot also keeps a restore from starting while the site goes away.
	if !s.siteJobs.start("restore " + name) {
		return errorf(Conflict, "a version of this site is being restored from a backup; delete the site when that is done")
	}
	defer s.siteJobs.done("restore " + name)
	if err := s.store.DeleteSite(ctx, name); err != nil {
		return storeError(err)
	}
	s.record(ctx, a, "site.delete", name, "")
	if site.BackupExcluded {
		s.backupExclusionGone(ctx)
	}
	if err := s.syncSaved(ctx); err != nil {
		return err
	}
	if err := s.deploys.Remove(name); err != nil {
		return newError(Internal, err)
	}
	if site.Kind == store.SiteKindApp {
		s.removeAppOf(ctx, name)
		s.removeAppDataOf(ctx, name)
	}
	return nil
}

// removeAppOf removes every version of a deleted site's app from the app
// service, with their images (reconcileApps catches what fails here).
func (s *Service) removeAppOf(ctx context.Context, site string) {
	r := s.appRunner()
	if r == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	unlock := s.appLock(site)
	defer unlock()
	list, err := r.List(ctx)
	if err == nil {
		for _, in := range list {
			if in.App == site {
				_ = r.Remove(ctx, site, in.Version)
			}
		}
	}
	if imgs, err := r.Images(ctx); err == nil {
		for _, img := range imgs {
			for _, k := range img.Kept {
				if app, ver, ok := strings.Cut(k, "/"); ok && app == site {
					_ = r.Remove(ctx, site, ver)
				}
			}
		}
	}
}

// Publish unpacks an archive as a new release and makes it live.
func (s *Service) Publish(ctx context.Context, a Actor, name string, archive io.Reader) (Site, error) {
	p, err := s.PublishVersion(ctx, a, name, archive, true)
	return p.Site, err
}

// Publication is the site after publishing, with the new version.
type Publication struct {
	Site
	// Release is the id of the new version.
	Release string `json:"published_release"`
	// Live: the new version is what visitors see now.
	Live bool `json:"published_live"`
	// PreviewURL opens the new version on its own address; "" when
	// previews have no addresses.
	PreviewURL string `json:"preview_url"`
}

// PublishVersion unpacks an archive as a new release. With live it is made
// live at once; without, the live release stays as it is (a site that has
// none keeps showing that it has no content yet) and the new one can be
// opened as a preview and made live later with MakeLive. If only the web
// server update fails, the publication is returned with a NotSynced error.
func (s *Service) PublishVersion(ctx context.Context, a Actor, name string, archive io.Reader, live bool) (view Publication, _ error) {
	defer s.offerSiteExclusion(ctx, a, &view.Site)
	return s.publishVersion(ctx, a, name, archive, live, "", "site.publish", "site.publish-not-live")
}

// publishVersion is PublishVersion with the activity entries to write;
// builds publish their output through it too (sitebuild.go).
// publishVersion publishes like PublishVersion. A tag (only without live)
// marks the version as the preview of a pull request (deploy.AddTagged).
func (s *Service) publishVersion(ctx context.Context, a Actor, name string, archive io.Reader, live bool, tag, actionLive, actionNotLive string) (Publication, error) {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return Publication{}, err
	}
	if err := needWrite(a); err != nil {
		return Publication{}, err
	}
	if site.Kind == store.SiteKindApp {
		return Publication{}, errRunsAsApp
	}
	first := s.deploys.Current(site.Name) == ""
	add, action := s.deploys.Deploy, actionLive
	switch {
	case live && tag != "":
		return Publication{}, errorf(Internal, "a live version cannot have a tag")
	case tag != "":
		add = func(ctx context.Context, site string, archive io.Reader) (string, error) {
			return s.deploys.AddTagged(ctx, site, archive, tag)
		}
		action = actionNotLive
	case !live:
		add, action = s.deploys.Add, actionNotLive
	}
	id, err := add(ctx, site.Name, archive)
	if err != nil {
		kind := Internal
		if errors.Is(err, deploy.ErrBadArchive) {
			kind = Invalid
		}
		return Publication{}, newError(kind, err)
	}
	slog.Info("deployed", "site", site.Name, "release", id, "live", live)
	s.record(ctx, a, action, site.Name, id)
	p := Publication{Site: s.view(site), Release: id, Live: live, PreviewURL: s.previewURL(site.Name, id)}
	// Making a release live is a symlink switch; the web server config
	// changes only for the first one (placeholder -> files) and for
	// previews (one route per kept release).
	if (live && first) || s.previewsServed() {
		return p, s.syncSaved(ctx)
	}
	return p, nil
}

// MakeLive switches a site to an existing release; an empty release means the
// one before the current that was live itself.
func (s *Service) MakeLive(ctx context.Context, a Actor, name, release string) (view Site, _ error) {
	defer s.offerSiteExclusion(ctx, a, &view)
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return Site{}, err
	}
	if err := needWrite(a); err != nil {
		return Site{}, err
	}
	isApp := site.Kind == store.SiteKindApp
	target := release
	if target == "" {
		target = s.deploys.Previous(site.Name)
	}
	// Versions of the kind the site had before stay listed but don't go
	// live (#216).
	if s.deploys.HasRelease(site.Name, target) && s.deploys.IsApp(site.Name, target) != isApp {
		return Site{}, errOtherKind(target, isApp)
	}
	if isApp {
		if err := s.makeAppLive(ctx, a, site, release); err != nil {
			return Site{}, err
		}
		v := s.view(site)
		s.withApp(ctx, &v)
		return v, nil
	}
	first := s.deploys.Current(site.Name) == ""
	id, err := s.deploys.Rollback(site.Name, target)
	if err != nil {
		kind := Internal
		if errors.Is(err, deploy.ErrNoRelease) {
			kind = Conflict
		}
		return Site{}, newError(kind, err)
	}
	slog.Info("made live", "site", site.Name, "release", id)
	s.record(ctx, a, "site.make-live", site.Name, id)
	if first {
		// The site had only versions that were never live: it served the
		// placeholder until now.
		return s.view(site), s.syncSaved(ctx)
	}
	return s.view(site), nil
}

// Sync is the reconciler: desired state in, full web server config out.
// Only the system and unrestricted admins may trigger it.
func (s *Service) Sync(ctx context.Context, a Actor) error {
	if a.Via != ViaSystem {
		if err := needAdmin(a); err != nil {
			return err
		}
	}
	return s.sync(ctx)
}

func (s *Service) sync(ctx context.Context) error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	return s.syncLocked(ctx)
}

// syncLocked is sync for a caller that holds syncMu (an app switch holds it
// from changing the live version until the web server took it, so no
// other load can come in between).
func (s *Service) syncLocked(ctx context.Context) error {
	all, err := s.store.Sites(ctx)
	if err != nil {
		return err
	}
	var appNames []string
	for _, site := range all {
		if site.Kind == store.SiteKindApp {
			appNames = append(appNames, site.Name)
		}
	}
	appRows, err := s.store.AppVersions(ctx, appNames...)
	if err != nil {
		return err
	}
	var sites []caddy.Site
	for _, site := range all {
		cs := caddy.Site{
			Name:     site.Name,
			Domains:  site.Domains,
			Root:     s.deploys.Root(site.Name),
			Live:     s.deploys.Current(site.Name) != "",
			App:      s.caddyApp(site, appRows[site.Name]),
			Previews: s.sitePreviews(site, appRows[site.Name]),
		}
		sites = append(sites, cs)
	}
	redirects, err := s.caddyRedirects(ctx)
	if err != nil {
		return err
	}
	opts := s.caddyOptions()
	if err := s.mailSetupCaddy(ctx, &opts, all); err != nil {
		return err
	}
	cfg, err := caddy.Build(opts, sites, redirects...)
	if err != nil {
		return err
	}
	if err := s.web.Load(ctx, cfg); err != nil {
		return err
	}
	s.removeOrphanSites(ctx)
	return nil
}

// removeOrphanSites deletes the files of sites that no longer exist, e.g.
// after a removal whose web server update failed. It runs only after a
// successful sync, so the web server no longer serves them, and under
// syncMu.
func (s *Service) removeOrphanSites(ctx context.Context) {
	names, err := s.deploys.Sites()
	if err != nil {
		slog.Error("listing site files failed", "err", err)
		return
	}
	for _, name := range names {
		if store.ValidateName(name) != nil {
			continue // not a site's directory
		}
		if _, err := s.store.Site(ctx, name); !errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err := s.deploys.Remove(name); err != nil {
			slog.Error("removing the files of a deleted site failed", "site", name, "err", err)
			continue
		}
		slog.Info("removed the files of a deleted site", "site", name)
	}
}

// syncSaved syncs after a change that is already saved. On failure the
// background loop will retry; the caller is still told.
func (s *Service) syncSaved(ctx context.Context) error {
	err := s.sync(ctx)
	if err == nil {
		return nil
	}
	slog.Error("sync failed", "err", err)
	return &Error{
		Kind: NotSynced,
		Msg:  "saved, but the web server could not be updated yet: " + err.Error(),
		Err:  err,
	}
}

// Run syncs once, then every interval until ctx is done, so drift (e.g. a
// restarted Caddy) heals by itself. While out of sync it retries sooner.
// The mail service is kept in sync next to it, independently (runMail).
//
// At startup the web server may not be listening yet: systemd starts Caddy
// first, but Caddy opens its admin socket a moment after it counts as
// started. Until the first successful sync, for up to startupGrace, Run
// retries often and quietly; only then does it warn.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	s.runCtx.Store(&ctx)
	go s.runMail(ctx, interval)
	go s.runApps(ctx)
	go s.cleanUpAuth(ctx)
	go s.resumeTemplateInstalls(ctx)
	healthy := true
	starting := true
	graceEnd := time.Now().Add(s.startupGrace)
	for {
		err := s.Sync(ctx, System)
		if err == nil || !time.Now().Before(graceEnd) {
			starting = false
		}
		switch {
		case err != nil && ctx.Err() == nil && starting:
			slog.Debug("web server not ready yet", "err", err)
		case err != nil && ctx.Err() == nil:
			slog.Warn("web server not in sync", "err", err)
			healthy = false
		case err == nil && !healthy:
			slog.Info("web server back in sync")
			healthy = true
		}
		wait := interval
		switch {
		case starting:
			wait = s.startupRetry
		case !healthy:
			wait = s.unhealthyRetry
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
