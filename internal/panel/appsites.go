package panel

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// Sites that run as an app (#143). A site is static (files) or an app
// (store.Site.Kind; ChangeSiteKind changes it, sitekind.go). An app's versions are
// releases of internal/deploy like a static site's, so "live", "not live
// yet", pull request previews, retention and going back work the same;
// the release holds only a marker, and store.AppVersion what the app
// service needs to run it. The version's id is its name in the app
// service too.
//
// Going live (makeAppLive) never leaves a site without the version that
// serves it: the new version is started and must answer its health check
// before Caddy is switched to it, and only then is the old one let go
// (stopped, its image kept for going back). A version that never becomes
// healthy is let go and marked failed; the old one never noticed.
//
// Everything that starts, stops or switches versions of a site holds the
// site's lock (appSites.lock), and every stop checks under it that the
// version is not live, not being made live and not draining.
//
// The panel's database is the source of truth: reconcileApps makes the app
// service match it after restarts of either side (see runApps).

// Defaults and limits of an app's settings.
const (
	DefaultAppHealthPath    = "/"
	DefaultAppHealthTimeout = 60
	MinAppHealthTimeout     = 5
	MaxAppHealthTimeout     = 600
	// appDefaultPort is the port an app listens on when its image
	// declares none (the presets use it).
	appDefaultPort = 8080
	// appMaxPreviews is how many previews of one app run at once.
	appMaxPreviews = 2
)

// Code of the error when a version did not become healthy.
const (
	CodeAppUnhealthy = "app_unhealthy"
	CodeAppRebuild   = "app_rebuild"
)

// afterAppRollback runs in a switch right after "current" points at the
// new version (tests interleave other work there).
var afterAppRollback = func() {}

// Times of the switch and the previews; variables so tests can lower them.
var (
	// appDrain is how long an old version keeps running after Caddy was
	// switched away from it, for requests that are still under way.
	appDrain = 10 * time.Second
	// appPreviewIdle is how long a preview runs without a request.
	appPreviewIdle = 15 * time.Minute
	// appReconcileEvery is how often the app service is checked.
	appReconcileEvery = 15 * time.Second
	// appPoll is how often a starting version is asked for its state.
	appPoll = 500 * time.Millisecond
	// appPreviewRetry is how long a preview that failed to start is not
	// started again.
	appPreviewRetry = time.Minute
)

// AppSettings are the settings of an app site.
type AppSettings struct {
	// HealthPath is asked for (GET) to see whether a version answers; any
	// answer from 200 to 399 counts.
	HealthPath string `json:"health_path"`
	// HealthTimeoutSeconds is how long a new version may take to answer
	// before going live is given up.
	HealthTimeoutSeconds int `json:"health_timeout_seconds"`
	// Preset is how a source without a Dockerfile is built: "" to
	// recognise it, "astro" or "nextjs".
	Preset string `json:"preset"`
	// Dockerfile is the path in the repository of the Dockerfile the app
	// is built from, as a proposal lists them (BuildSettingsProposal
	// Dockerfiles); "" looks in the site's folder, then at the root.
	Dockerfile string `json:"dockerfile"`
	// Port is the port the app listens on (it is also told it in PORT); 0
	// takes the one its image declares, else 8080 (#144).
	Port int `json:"port"`
	// Image is the ready-made image the app runs ("name[:tag][@sha256:…]",
	// #238), "" when it is built from its source. Creating a site takes
	// it; SetSiteImage changes it.
	Image string `json:"image,omitempty"`
	// User ("UID:GID") and MemoryBytes are what an app template chose
	// (#243): the app starts as that user of its own range, with that
	// memory limit. Shown in answers; only installing a template sets
	// them (CreateAppSite ignores them).
	User        string `json:"user,omitempty"`
	MemoryBytes int64  `json:"memory_bytes,omitempty"`
	// Variables are the environment variables of the running app, in
	// answers only (SetSiteAppVariables changes them); secret values are
	// never shown (#144).
	Variables []AppVariable `json:"variables,omitempty"`
	// VariablesUnreadable: the stored variables cannot be read (the
	// server's secret key changed); new versions, previews and other
	// changes wait until they are entered again (#144).
	VariablesUnreadable bool `json:"variables_unreadable,omitempty"`
}

// AppSettingsInput changes the settings of an app site
// (SetSiteAppSettings). Empty fields get their defaults; Port nil keeps
// the port the app has, 0 takes the one its image declares.
type AppSettingsInput struct {
	HealthPath           string `json:"health_path"`
	HealthTimeoutSeconds int    `json:"health_timeout_seconds"`
	Preset               string `json:"preset"`
	// Dockerfile nil keeps the chosen Dockerfile; "" looks for one.
	Dockerfile *string `json:"dockerfile"`
	Port       *int    `json:"port"`
}

// AppVersionState is what a version of an app site is, next to Version.
type AppVersionState struct {
	// State is ready, switching (being made live) or failed (making it
	// live failed; Message says why).
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	// ImageGone: it was removed to make room and needs a new build to go
	// live.
	ImageGone bool `json:"image_gone,omitempty"`
	// Recipe is how it was built: "dockerfile", "image" (a ready-made
	// image) or a preset.
	Recipe string `json:"recipe,omitempty"`
	// From and FromDigest: the ready-made image the version was fetched
	// from and the digest the registry gave for it (#238).
	From       string `json:"from,omitempty"`
	FromDigest string `json:"from_digest,omitempty"`
}

// AppRunner is what the panel uses of the app service to run app sites.
// *apps.Client satisfies it.
type AppRunner interface {
	Status(ctx context.Context) (apps.Status, error)
	List(ctx context.Context) ([]apps.Instance, error)
	Images(ctx context.Context) ([]apps.Image, error)
	Run(ctx context.Context, app, version string, spec apps.Spec) (apps.Instance, error)
	Get(ctx context.Context, app, version string) (apps.Instance, error)
	Forget(ctx context.Context, app, version string) error
	Remove(ctx context.Context, app, version string) error
}

func (s *Service) appRunner() AppRunner {
	if s.apps == nil {
		return nil
	}
	r, _ := s.apps.(AppRunner)
	return r
}

// appSites is the in-memory part of running app sites.
type appSites struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
	// switching: site → the version being made live.
	switching map[string]string
	// draining: "site/version" → until when an old version keeps running.
	draining map[string]time.Time
	previews map[string]*appPreview // "site/version"
	// inFlight: "site/version" of builds whose image is being handed over
	// and recorded; the app service may keep the image before the
	// version's release and row exist.
	inFlight map[string]bool
	// labels maps the preview labels of app versions to "site/version",
	// built at labelsAt (findAppPreview).
	labels   map[string]string
	labelsAt time.Time
	// started is when this panel started: previews it finds running are
	// let go after appPreviewIdle from then.
	started time.Time
	// warned: site → the last state warned about (warnOnce).
	warned map[string]string
}

type appPreview struct {
	lastSeen time.Time
	starting bool
	// upstream is where it runs, once it answered its health check.
	upstream string
	failed   string
	failedAt time.Time
}

func appKey(site, version string) string { return site + "/" + version }

func (a *appSites) init() {
	if a.locks == nil {
		a.locks = map[string]*sync.Mutex{}
		a.switching = map[string]string{}
		a.draining = map[string]time.Time{}
		a.previews = map[string]*appPreview{}
		a.inFlight = map[string]bool{}
		a.started = time.Now()
	}
}

// lock takes the site's lock; the returned function gives it back.
func (s *Service) appLock(site string) func() {
	s.appSites.mu.Lock()
	s.appSites.init()
	l := s.appSites.locks[site]
	if l == nil {
		l = &sync.Mutex{}
		s.appSites.locks[site] = l
	}
	s.appSites.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// appBusy tells whether a version of a site must keep running besides the
// live one: it is being made live, it drains, or it is a preview someone
// used lately.
func (s *Service) appBusy(site, version string, now time.Time) bool {
	s.appSites.mu.Lock()
	defer s.appSites.mu.Unlock()
	s.appSites.init()
	if s.appSites.switching[site] == version || s.appSites.inFlight[appKey(site, version)] {
		return true
	}
	if until, ok := s.appSites.draining[appKey(site, version)]; ok {
		if now.Before(until) {
			return true
		}
		delete(s.appSites.draining, appKey(site, version))
	}
	if p := s.appSites.previews[appKey(site, version)]; p != nil {
		return p.starting || now.Sub(p.lastSeen) < appPreviewIdle
	}
	return false
}

func cleanAppSettings(in AppSettings) (AppSettings, error) {
	out := in
	if out.HealthPath == "" {
		out.HealthPath = DefaultAppHealthPath
	}
	if out.HealthTimeoutSeconds == 0 {
		out.HealthTimeoutSeconds = DefaultAppHealthTimeout
	}
	if err := (apps.HealthCheck{Path: out.HealthPath}).Validate(); err != nil {
		return AppSettings{}, errorf(Invalid, "%v", err)
	}
	if out.HealthTimeoutSeconds < MinAppHealthTimeout || out.HealthTimeoutSeconds > MaxAppHealthTimeout {
		return AppSettings{}, errorf(Invalid, "the time to wait for a new version must be between %d and %d seconds", MinAppHealthTimeout, MaxAppHealthTimeout)
	}
	if out.Port < 0 || out.Port > 65535 {
		return AppSettings{}, errorf(Invalid, "the port must be between 1 and 65535, or empty to take the one the app declares")
	}
	out.Variables, out.VariablesUnreadable = nil, false
	if !build.ValidPreset(out.Preset) {
		return AppSettings{}, errorf(Invalid, "the kind of app must be one of %s, or empty to recognise it", strings.Join(build.Presets, ", "))
	}
	d, err := build.CleanDockerfile(out.Dockerfile)
	if err != nil {
		return AppSettings{}, errorf(Invalid, "%v", err)
	}
	out.Dockerfile = d
	if out.Image, err = cleanAppImage(out.Image); err != nil {
		return AppSettings{}, err
	}
	if out.User != "" && !apps.ValidUser(out.User) {
		return AppSettings{}, errorf(Invalid, "the user must be UID:GID, numbers from 1 to 65535")
	}
	if out.MemoryBytes < 0 || (out.MemoryBytes != 0 && (out.MemoryBytes < 64<<20 || out.MemoryBytes > apps.MaxLimits.MemoryBytes)) {
		return AppSettings{}, errorf(Invalid, "the memory of an app must be between 64 MB and %d MB", apps.MaxLimits.MemoryBytes>>20)
	}
	return out, nil
}

func appSettingsOf(a store.SiteApp) AppSettings {
	return AppSettings{HealthPath: a.HealthPath, HealthTimeoutSeconds: a.HealthTimeoutSeconds, Preset: a.Preset, Dockerfile: a.Dockerfile, Image: a.Image,
		User: a.User, MemoryBytes: a.MemoryBytes}
}

// AppsOffered tells whether sites that run as an app can be created on
// this server: the app service runs and the build service can build
// their images. Anyone signed in may ask (it decides what the web
// interface offers).
func (s *Service) AppsOffered(ctx context.Context, a Actor) (bool, error) {
	if err := needAuth(a); err != nil {
		return false, err
	}
	return s.appsOffered(ctx), nil
}

func (s *Service) appsOffered(ctx context.Context) bool {
	r := s.appRunner()
	if r == nil {
		return false
	}
	if _, _, err := s.appImageServices(); err != nil {
		return false
	}
	qctx, cancel := context.WithTimeout(ctx, buildStatusTimeout)
	defer cancel()
	st, err := r.Status(qctx)
	if err != nil || !st.Available {
		return false
	}
	bst, err := s.builds.Status(qctx)
	return err == nil && bst.Available
}

// CreateAppSite creates a site that runs as an app, owned by the actor.
// Everything else is as for SaveSite creating a site.
func (s *Service) CreateAppSite(ctx context.Context, a Actor, name string, domains []string, settings AppSettings) (view Site, _ error) {
	defer s.offerSiteExclusion(ctx, a, &view)
	// Only app templates choose the user and the memory (#243).
	settings.User, settings.MemoryBytes = "", 0
	if err := needAuth(a); err != nil {
		return Site{}, err
	}
	clean, err := cleanAppSettings(settings)
	if err != nil {
		return Site{}, err
	}
	if _, err := s.store.Site(ctx, name); err == nil {
		return Site{}, errorf(Conflict, "the site name %q is already taken", name)
	}
	if !s.appsOffered(ctx) {
		return Site{}, errorf(Unavailable, "this server cannot run apps right now")
	}
	view, err = s.saveSite(ctx, a, name, domains, &clean)
	if err != nil {
		return Site{}, err
	}
	// A ready-made image is fetched at once (#238).
	s.startAppImageBuild(ctx, a, view.Name, clean.Image)
	return view, nil
}

// SetSiteAppSettings changes the settings of an app site. A new health
// check reaches the running version at once (it restarts nothing); a new
// port restarts the live version without downtime (applyAppSettings).
func (s *Service) SetSiteAppSettings(ctx context.Context, a Actor, name string, in AppSettingsInput) (Site, error) {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return Site{}, err
	}
	if err := needWrite(a); err != nil {
		return Site{}, err
	}
	if site.Kind != store.SiteKindApp {
		return Site{}, errorf(NotFound, "app not found: this site does not run as an app")
	}
	// The image is changed by SetSiteImage only.
	settings := AppSettings{HealthPath: in.HealthPath, HealthTimeoutSeconds: in.HealthTimeoutSeconds, Preset: in.Preset}
	if in.Dockerfile != nil {
		settings.Dockerfile = *in.Dockerfile
	} else {
		// Left out: the chosen Dockerfile stays, as it decides what the
		// next build makes.
		have, err := s.store.SiteApp(ctx, site.Name)
		if err != nil {
			return Site{}, storeError(err)
		}
		settings.Dockerfile = have.Dockerfile
	}
	if in.Port != nil {
		settings.Port = *in.Port
	}
	clean, err := cleanAppSettings(settings)
	if err != nil {
		return Site{}, err
	}
	set := store.SiteApp{Site: site.Name, HealthPath: clean.HealthPath, HealthTimeoutSeconds: clean.HealthTimeoutSeconds, Preset: clean.Preset, Dockerfile: clean.Dockerfile}
	if err := s.applyAppSettings(ctx, a, site.Name, set, appChange{}, func(have appEnv) (appEnv, error) {
		port := have.Port // left out: the port stays
		if in.Port != nil {
			port = clean.Port
		}
		return appEnv{Port: port, Vars: have.Vars, Links: have.Links}, nil
	}); err != nil {
		return Site{}, err
	}
	return s.Site(ctx, a, site.Name)
}

func orAuto(p string) string {
	if p == "" {
		return "recognised"
	}
	return p
}

// appSpec is the one place that says how a version of an app site runs:
// with its port and variables from env (#144) and the key of its data
// (#147).
func appSpec(set store.SiteApp, v store.AppVersion, env appEnv) apps.Spec {
	timeout := min(max(set.HealthTimeoutSeconds, MinAppHealthTimeout), MaxAppHealthTimeout)
	port := v.Port
	if env.Port > 0 {
		port = env.Port
	}
	vars, secrets := env.maps()
	return apps.Spec{
		Image:   v.Image,
		Port:    port,
		Env:     vars,
		Secrets: secrets,
		Health: &apps.HealthCheck{
			Path: set.HealthPath, IntervalSeconds: 5, TimeoutSeconds: 3,
			// Failures while it starts do not count; going live waits
			// for the first good answer anyway.
			StartSeconds: timeout,
		},
		// The databases linked to it (#241): their socket folders.
		Uses: env.uses(),
		// The app's data belongs to this app site (#147, appdata.go).
		DataKey: set.ID,
		// Data without a key older than this site is an earlier site's.
		DataSince: unixOrZero(set.CreatedAt),
		// What an app template chose (#243); "" and 0 are the image's
		// user and the service's default.
		User:   set.User,
		Limits: apps.Limits{MemoryBytes: set.MemoryBytes},
	}
}

// withApp fills in the app parts of site views (one query for all).
func (s *Service) withApp(ctx context.Context, views ...*Site) {
	var names []string
	for _, v := range views {
		if v.Kind == store.SiteKindApp {
			names = append(names, v.Name)
		}
	}
	if len(names) == 0 {
		return
	}
	sets, err := s.store.SiteApps(ctx, names)
	if err != nil {
		slog.Error("reading the settings of apps", "err", err)
		return
	}
	versions, err := s.store.AppVersions(ctx, names...)
	if err != nil {
		slog.Error("reading the versions of apps", "err", err)
		return
	}
	envs, err := s.store.AppEnvs(ctx, names)
	if err != nil {
		slog.Error("reading how apps run", "err", err)
		return
	}
	for _, v := range views {
		set, ok := sets[v.Name]
		if !ok {
			continue
		}
		as := appSettingsOf(set)
		as.Port = envs[v.Name].Port
		if env, err := s.appEnvOf(envs[v.Name]); err == nil {
			as.Variables = append(appVariablesView(env.Vars), linkedVariablesView(envs[v.Name].Links)...)
		} else {
			// Shown in the answer; nothing to log on every view.
			as.VariablesUnreadable = true
		}
		if as.Variables == nil {
			as.Variables = []AppVariable{}
		}
		v.App = &as
		for i := range v.Versions {
			av, ok := versions[v.Name][v.Versions[i].ID]
			if v.Versions[i].Kind != "app" {
				continue // files from before the site became an app (#216)
			}
			if !ok {
				v.Versions[i].App = &AppVersionState{State: store.AppVersionFailed, Message: "this version is not complete; build it again", ImageGone: true}
				continue
			}
			v.Versions[i].App = &AppVersionState{State: av.State, Message: av.Message, ImageGone: av.ImageGone, Recipe: av.Recipe,
				From: av.From, FromDigest: av.FromDigest}
		}
	}
}

// appInFlight marks a version whose image is being handed over as busy
// (appBusy), so nothing removes its image before it is recorded; the
// returned function ends that.
func (s *Service) appInFlight(site, version string) func() {
	s.appSites.mu.Lock()
	s.appSites.init()
	s.appSites.inFlight[appKey(site, version)] = true
	s.appSites.mu.Unlock()
	return func() {
		s.appSites.mu.Lock()
		delete(s.appSites.inFlight, appKey(site, version))
		s.appSites.mu.Unlock()
	}
}

// appVersionAdded records the version an app build handed over: the
// release and the row, under the site's lock. Without a port of its own
// the app listens on 8080.
func (s *Service) appVersionAdded(ctx context.Context, site, version, tag string, img AppImage) error {
	unlock := s.appLock(site)
	defer unlock()
	// A build that started before the site became a site of files never
	// adds a version of an app to it (#216).
	if st, err := s.store.Site(ctx, site); err != nil {
		return storeError(err)
	} else if st.Kind != store.SiteKindApp {
		return errServesFiles
	}
	port := appDefaultPort
	if len(img.Ports) > 0 && img.Ports[0] > 0 && img.Ports[0] < 65536 {
		port = img.Ports[0]
	}
	if err := s.store.AddAppVersion(ctx, store.AppVersion{Site: site, Version: version, Image: img.ID, Port: port,
		Recipe: img.Recipe, State: store.AppVersionReady, From: img.From, FromDigest: img.FromDigest}); err != nil {
		return storeError(err)
	}
	if err := s.deploys.AddApp(site, version, tag); err != nil {
		_ = s.store.DeleteAppVersion(ctx, site, version)
		return newError(Internal, err)
	}
	// Its preview link works at once.
	s.appSites.mu.Lock()
	s.appSites.labelsAt = time.Time{}
	s.appSites.mu.Unlock()
	return nil
}

// makeAppLive makes a version of an app site live with no downtime (see
// the top of this file). An empty version is the one before the live one.
// It returns once the switch is done or given up; the caller's leaving
// does not stop it halfway.
func (s *Service) makeAppLive(ctx context.Context, a Actor, site store.Site, version string) error {
	r := s.appRunner()
	if r == nil {
		return errorf(Unavailable, "apps are not set up on this server")
	}
	ctx = context.WithoutCancel(ctx)
	unlock := s.appLock(site.Name)
	defer unlock()
	// The kind may have changed while this waited for the lock (#216).
	if st, err := s.store.Site(ctx, site.Name); err != nil {
		return storeError(err)
	} else if st.Kind != store.SiteKindApp {
		return errorf(Conflict, "this site serves files now; its versions of an app cannot be made live")
	}
	old := s.deploys.Current(site.Name)
	envRow, env, err := s.loadAppEnv(ctx, site.Name)
	if err != nil {
		return err
	}
	// oldInst is the name the live version runs under (#144); none while
	// a version of files is live (a site that just became an app, #216).
	oldInst := liveInstanceOf(old, envRow.Instance)
	if old != "" && !s.deploys.IsApp(site.Name, old) {
		oldInst = ""
	}
	if version == "" {
		version = s.deploys.Previous(site.Name)
		if version == "" {
			return errorf(Conflict, "there is no earlier version to go back to")
		}
	}
	if !s.deploys.HasRelease(site.Name, version) {
		return errorf(Conflict, "there is no version %q", version)
	}
	if !s.deploys.IsApp(site.Name, version) {
		return errOtherKind(version, true)
	}
	v, err := s.store.AppVersion(ctx, site.Name, version)
	if err != nil {
		return errorf(Conflict, "version %s is not complete; build it again", version)
	}
	if v.ImageGone {
		return &Error{Kind: Conflict, Code: CodeAppRebuild, Msg: "version " + version + " was removed to make room for newer ones; build it again to make it live"}
	}
	set, err := s.store.SiteApp(ctx, site.Name)
	if err != nil {
		return storeError(err)
	}
	if version == old {
		// Live already: make sure it runs.
		if in, err := r.Get(ctx, site.Name, oldInst); err == nil && in.Desired == apps.DesiredRunning {
			return nil
		}
	}

	s.appSites.mu.Lock()
	s.appSites.init()
	s.appSites.switching[site.Name] = version
	s.appSites.mu.Unlock()
	endSwitch := func() {
		s.appSites.mu.Lock()
		if s.appSites.switching[site.Name] == version {
			delete(s.appSites.switching, site.Name)
		}
		s.appSites.mu.Unlock()
	}
	defer endSwitch()
	// A version the app service does not know yet needs room for its
	// copy (after quick changes of settings, copies may still drain). It
	// is marked as being made live above, so making room never lets it
	// go; the live copy stays too (letGo).
	if _, err := r.Get(ctx, site.Name, version); apps.IsNotFound(err) {
		if err := s.roomForCopy(ctx, r, site.Name, oldInst); err != nil {
			return err
		}
	}
	if _, err := s.store.UpdateAppVersion(ctx, site.Name, version, func(v *store.AppVersion) {
		v.State, v.Message = store.AppVersionSwitching, ""
	}); err != nil {
		return storeError(err)
	}
	slog.Info("making an app version live", "site", site.Name, "version", version, "from", old)

	in, err := s.startHealthy(ctx, r, site.Name, v, set, env)
	if err != nil {
		endSwitch()
		if version != oldInst {
			s.letGo(ctx, r, site.Name, version)
		}
		msg := apps.MaskSecrets(errorMessage(err), env.secretValues())
		s.markApp(ctx, site.Name, version, store.AppVersionFailed, msg, "")
		s.record(ctx, a, "site.make-live-failed", site.Name, version)
		return &Error{Kind: Conflict, Code: CodeAppUnhealthy, Msg: msg + "; the version that was live keeps serving", Err: err}
	}
	s.markApp(ctx, site.Name, version, store.AppVersionReady, "", in.Upstream)
	// From pointing "current" at the new version until the web server took
	// it, no other load of the web server may come in between: then, if
	// this load fails, the web server still has the config from before
	// (loads are all or nothing) and the new version can go safely.
	s.syncMu.Lock()
	if _, err := s.deploys.Rollback(site.Name, version); err != nil {
		s.syncMu.Unlock()
		endSwitch()
		s.letGo(ctx, r, site.Name, version)
		s.markApp(ctx, site.Name, version, store.AppVersionFailed, "it could not be made live", "")
		return newError(Internal, err)
	}
	// The version runs under its own name now (#144). "current" is a file
	// of internal/deploy, so this cannot share a transaction with it; it
	// comes after it on purpose: a name left from another release is
	// ignored (liveInstanceOf), while one cleared before "current" moved
	// would make the reconcile loop run the old release again under its
	// own id and let its serving copy go.
	if envRow.Instance != "" {
		if err := s.store.SetAppInstance(ctx, site.Name, ""); err != nil {
			slog.Error("recording the name of a live app version", "site", site.Name, "err", err)
		}
	}
	afterAppRollback()
	err = s.syncLocked(ctx)
	if err != nil {
		if envRow.Instance != "" {
			if err := s.store.SetAppInstance(ctx, site.Name, envRow.Instance); err != nil {
				slog.Error("recording the name of a live app version", "site", site.Name, "err", err)
			}
		}
		// The web server still sends visitors to the old version: put it
		// back here too.
		if old != "" {
			_, _ = s.deploys.Rollback(site.Name, old)
		} else if cerr := s.deploys.ClearCurrent(site.Name, version); cerr != nil {
			// The first version of the site: nothing was live before.
			slog.Error("taking back a version that could not go live", "site", site.Name, "version", version, "err", cerr)
		}
		if _, uerr := s.store.UpdateAppVersion(ctx, site.Name, version, func(v *store.AppVersion) { v.Upstream = "" }); uerr != nil {
			slog.Error("forgetting the address of a version that could not go live", "site", site.Name, "version", version, "err", uerr)
		}
	}
	s.syncMu.Unlock()
	if err != nil {
		slog.Error("switching the web server to a new app version failed", "site", site.Name, "version", version, "err", err)
		endSwitch()
		s.letGo(ctx, r, site.Name, version)
		s.markApp(ctx, site.Name, version, store.AppVersionFailed, "the web server could not be switched to it", "")
		s.record(ctx, a, "site.make-live-failed", site.Name, version)
		return &Error{Kind: Unavailable, Code: CodeAppUnhealthy, Msg: "the web server could not be switched to the new version; the version that was live keeps serving", Err: err}
	}
	s.record(ctx, a, "site.make-live", site.Name, version)
	if oldInst != "" && oldInst != version {
		s.drain(site.Name, oldInst)
	}
	return nil
}

// startHealthy runs a version and waits until it answers its health
// check, it gives up (crash loop, cannot start, stopped) or the site's
// time to wait has passed.
func (s *Service) startHealthy(ctx context.Context, r AppRunner, site string, v store.AppVersion, set store.SiteApp, env appEnv) (apps.Instance, error) {
	wait := time.Duration(min(max(set.HealthTimeoutSeconds, MinAppHealthTimeout), MaxAppHealthTimeout)) * time.Second
	deadline := time.Now().Add(wait)
	rctx, cancel := context.WithTimeout(ctx, wait+2*time.Minute)
	defer cancel()
	in, err := r.Run(rctx, site, v.Version, appSpec(set, v, env))
	if err != nil {
		return apps.Instance{}, appError(err)
	}
	for {
		switch {
		case in.State == apps.StateRunning && in.Health == apps.HealthHealthy && caddy.ValidAppUpstream(in.Upstream):
			return in, nil
		case in.State == apps.StateCrashLoop || in.State == apps.StateFailed:
			return in, errorf(Conflict, "the new version could not start: %s", orDefault(cleanDetail(in.Message), "it ended"))
		case in.Desired == apps.DesiredStopped:
			return in, errorf(Conflict, "the new version was stopped while it started")
		case !time.Now().Before(deadline):
			why := cleanDetail(in.HealthMessage)
			if in.State != apps.StateRunning {
				why = "it was not running (" + in.State + ")"
			}
			return in, errorf(Conflict, "the new version did not answer at %s within %d seconds: %s", set.HealthPath, int(wait/time.Second), orDefault(why, "no answer"))
		}
		select {
		case <-rctx.Done():
			return in, errorf(Unavailable, "the app service did not answer in time")
		case <-time.After(appPoll):
		}
		next, err := r.Get(rctx, site, v.Version)
		if err != nil {
			return in, appError(err)
		}
		in = next
	}
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (s *Service) markApp(ctx context.Context, site, version, state, msg, upstream string) {
	_, err := s.store.UpdateAppVersion(ctx, site, version, func(v *store.AppVersion) {
		v.State, v.Message = state, plainText(msg, 500)
		if upstream != "" {
			v.Upstream = upstream
		}
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		slog.Error("recording the state of an app version", "site", site, "version", version, "err", err)
	}
}

// letGo stops a version and forgets it in the app service, keeping its
// image. The caller holds the site's lock and made sure it is not live.
func (s *Service) letGo(ctx context.Context, r AppRunner, site, version string) bool {
	// The one place of the rule: what serves the site, what is being
	// made live and what drains is never stopped, whoever asks. What
	// serves is the name the live version runs under (#144); when that
	// cannot be read, nothing is stopped.
	if live, err := s.appLiveInstance(ctx, site); err != nil || live == version {
		return false
	}
	s.appSites.mu.Lock()
	s.appSites.init()
	switching := s.appSites.switching[site] == version
	until, draining := s.appSites.draining[appKey(site, version)]
	s.appSites.mu.Unlock()
	if switching || (draining && time.Now().Before(until)) {
		return false
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	if err := r.Forget(cctx, site, version); err != nil {
		slog.Warn("letting an app version go", "site", site, "version", version, "err", err)
	}
	s.appSites.mu.Lock()
	if p := s.appSites.previews[appKey(site, version)]; p != nil {
		p.upstream = ""
	}
	s.appSites.mu.Unlock()
	return true
}

// drain lets the old version go after appDrain, unless it became live (or
// busy) again meanwhile.
func (s *Service) drain(site, old string) {
	s.appSites.mu.Lock()
	s.appSites.init()
	wait := appDrain
	until := time.Now().Add(wait)
	s.appSites.draining[appKey(site, old)] = until
	s.appSites.mu.Unlock()
	go func() {
		time.Sleep(wait)
		r := s.appRunner()
		unlock := s.appLock(site)
		defer unlock()
		s.appSites.mu.Lock()
		if !s.appSites.draining[appKey(site, old)].Equal(until) {
			// It drains again since (a later switch away from it): that
			// drain decides.
			s.appSites.mu.Unlock()
			return
		}
		delete(s.appSites.draining, appKey(site, old))
		s.appSites.mu.Unlock()
		if r == nil || s.appBusy(site, old, time.Now()) {
			return
		}
		if live, err := s.appLiveInstance(context.Background(), site); err != nil || live == old {
			return
		}
		s.letGo(context.Background(), r, site, old)
	}()
}

// makeRoomForImage drops the images of the oldest versions of an app that
// are not live, not the one going back returns to and not running, until
// an image of size bytes fits into the app's share of the images area.
// The versions stay listed; they need a new build to go live.
func (s *Service) makeRoomForImage(ctx context.Context, site string, size int64) {
	r := s.appRunner()
	if r == nil || size <= 0 {
		return
	}
	st, err := r.Status(ctx)
	if err != nil || st.AppImagesBytes <= 0 {
		return
	}
	imgs, err := r.Images(ctx)
	if err != nil {
		return
	}
	list, err := r.List(ctx)
	if err != nil {
		return
	}
	unlock := s.appLock(site)
	defer unlock()
	bytesOf := map[string]int64{}
	users := map[string]int{} // image → versions of this app using it
	keptBy := map[string]string{}
	for _, img := range imgs {
		bytesOf[img.ID] = img.Bytes
		for _, k := range img.Kept {
			if app, ver, ok := strings.Cut(k, "/"); ok && app == site {
				users[img.ID]++
				keptBy[ver] = img.ID
			}
		}
	}
	running := map[string]bool{}
	for _, in := range list {
		if in.App == site {
			running[appReleaseOf(in.Version)] = true
			if _, kept := keptBy[in.Version]; !kept {
				users[in.Image]++
			}
		}
	}
	var used int64
	for id := range users {
		used += bytesOf[id]
	}
	if used+size <= st.AppImagesBytes {
		return
	}
	versions, err := s.store.AppVersions(ctx, site)
	if err != nil {
		return
	}
	cur, prev := s.deploys.Current(site), s.deploys.Previous(site)
	var candidates []string
	for ver, v := range versions[site] {
		if ver == cur || ver == prev || running[ver] || v.ImageGone || s.appBusy(site, ver, time.Now()) {
			continue
		}
		candidates = append(candidates, ver)
	}
	slices.Sort(candidates) // oldest first: ids sort by time
	for _, ver := range candidates {
		if used+size <= st.AppImagesBytes {
			break
		}
		if err := r.Remove(ctx, site, ver); err != nil {
			slog.Warn("removing the image of an old app version", "site", site, "version", ver, "err", err)
			continue
		}
		if _, err := s.store.UpdateAppVersion(ctx, site, ver, func(v *store.AppVersion) { v.ImageGone = true }); err != nil {
			slog.Error("recording a removed image", "site", site, "version", ver, "err", err)
		}
		slog.Info("removed the image of an old app version to make room", "site", site, "version", ver)
		if id := keptBy[ver]; id != "" {
			users[id]--
			if users[id] <= 0 {
				used -= bytesOf[id]
			}
		}
	}
}

// caddyApp is the app part of a site's web server config. A site that
// became an app keeps serving its live version of files until the first
// version of the app goes live (#216): it has no app part until then.
func (s *Service) caddyApp(site store.Site, rows map[string]store.AppVersion) *caddy.App {
	if site.Kind != store.SiteKindApp {
		return nil
	}
	cur := s.deploys.Current(site.Name)
	if cur != "" && !s.deploys.IsApp(site.Name, cur) {
		return nil
	}
	up := rows[cur].Upstream
	if !caddy.ValidAppUpstream(up) {
		up = ""
	}
	return &caddy.App{Upstream: up}
}

// caddyAppPreview is the app part of a version's preview.
func (s *Service) caddyAppPreview(site, version, live string, rows map[string]store.AppVersion) *caddy.PreviewApp {
	if version == live {
		if up := rows[version].Upstream; caddy.ValidAppUpstream(up) {
			return &caddy.PreviewApp{Upstream: up}
		}
		return &caddy.PreviewApp{}
	}
	s.appSites.mu.Lock()
	defer s.appSites.mu.Unlock()
	s.appSites.init()
	if p := s.appSites.previews[appKey(site, version)]; p != nil && caddy.ValidAppUpstream(p.upstream) {
		return &caddy.PreviewApp{Upstream: p.upstream}
	}
	return &caddy.PreviewApp{}
}

// AppPreviewAnswer is what the web server is told about a request to the
// preview of an app version.
type AppPreviewAnswer struct {
	// Pass: the request may go on to the version.
	Pass bool
	// Status and Page are the answer otherwise.
	Status int
	Page   string
}

// AppPreview answers the web server before a request reaches the preview
// of an app version (caddy.AppPreviewPath): the label names the preview,
// key is the one Caddy sends (the preview link's), upstream the address its
// config would pass the request to (caddy.AppPreviewUpstreamHeader). The
// request passes only when that is where the version runs now: a config
// that is not loaded yet, or an old one, never sends a visitor to a port
// another version may have by now. A version that does not run is
// started; the page says so and reloads itself. Unknown labels and wrong
// keys answer NotFound.
func (s *Service) AppPreview(ctx context.Context, label, key, upstream string) (AppPreviewAnswer, error) {
	site, version, ok := s.findAppPreview(ctx, label)
	if !ok || subtle.ConstantTimeCompare([]byte(key), []byte(s.previewKey(site, version))) != 1 {
		return AppPreviewAnswer{}, errorf(NotFound, "unknown preview")
	}
	now := time.Now()
	if version == s.deploys.Current(site) {
		rows, _ := s.store.AppVersions(ctx, site)
		if up := rows[site][version].Upstream; caddy.ValidAppUpstream(up) && up == upstream {
			return AppPreviewAnswer{Pass: true}, nil
		}
		return AppPreviewAnswer{Status: 502, Page: appPage("This version is not running right now.", false)}, nil
	}
	if v, err := s.store.AppVersion(ctx, site, version); err == nil && v.ImageGone {
		return AppPreviewAnswer{Status: 502, Page: appPage("This version was removed to make room for newer ones. Build it again to open it.", false)}, nil
	}
	s.appSites.mu.Lock()
	s.appSites.init()
	p := s.appSites.previews[appKey(site, version)]
	if p == nil {
		p = &appPreview{}
		s.appSites.previews[appKey(site, version)] = p
	}
	p.lastSeen = now
	switch {
	case p.upstream != "" && p.upstream == upstream:
		s.appSites.mu.Unlock()
		return AppPreviewAnswer{Pass: true}, nil
	case p.upstream != "":
		// It runs, but the web server's config does not say so yet.
		s.appSites.mu.Unlock()
		return AppPreviewAnswer{Status: 503, Page: appPage("This version is starting. The page reloads by itself.", true)}, nil
	case p.failed != "" && now.Sub(p.failedAt) < appPreviewRetry:
		msg := p.failed
		s.appSites.mu.Unlock()
		return AppPreviewAnswer{Status: 502, Page: appPage("This version could not be started: "+msg, false)}, nil
	case !p.starting && p.upstream == "":
		p.starting, p.failed = true, ""
		go s.startPreview(site, version)
	}
	s.appSites.mu.Unlock()
	return AppPreviewAnswer{Status: 503, Page: appPage("This version is starting. The page reloads by itself.", true)}, nil
}

// appLabelsFresh is how long the map of preview labels is used before a
// label it does not know makes it be built again: the preview check is
// reached without signing in, so unknown labels must not cost a scan of
// every app site each.
var appLabelsFresh = 5 * time.Second

func (s *Service) findAppPreview(ctx context.Context, label string) (string, string, bool) {
	if len(label) != previewLabelLen || !s.previewsServed() {
		return "", "", false
	}
	s.appSites.mu.Lock()
	s.appSites.init()
	key, ok := s.appSites.labels[label]
	stale := time.Since(s.appSites.labelsAt) >= appLabelsFresh
	s.appSites.mu.Unlock()
	if !ok && stale {
		labels, err := s.appPreviewLabels(ctx)
		if err != nil {
			return "", "", false
		}
		s.appSites.mu.Lock()
		s.appSites.labels, s.appSites.labelsAt = labels, time.Now()
		key, ok = labels[label]
		s.appSites.mu.Unlock()
	}
	if !ok {
		return "", "", false
	}
	site, version, _ := strings.Cut(key, "/")
	// The map may be a few seconds old: the version must still be kept.
	if !s.deploys.IsApp(site, version) {
		return "", "", false
	}
	if st, err := s.store.Site(ctx, site); err != nil || st.Kind != store.SiteKindApp {
		return "", "", false
	}
	return site, version, true
}

// appPreviewLabels maps the preview label of every version of every app
// site to "site/version".
func (s *Service) appPreviewLabels(ctx context.Context) (map[string]string, error) {
	sites, err := s.store.Sites(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, site := range sites {
		if site.Kind != store.SiteKindApp {
			continue
		}
		for _, r := range s.deploys.Releases(site.Name) {
			if s.deploys.IsApp(site.Name, r) { // files are served by the web server (#216)
				out[s.previewLabel(site.Name, r)] = appKey(site.Name, r)
			}
		}
	}
	return out, nil
}

// appPage is a small page for people opening a preview.
func appPage(text string, reload bool) string {
	refresh := ""
	if reload {
		refresh = `<meta http-equiv="refresh" content="3">`
	}
	return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width">` + refresh +
		`<title>Preview</title><style>body{font:16px/1.5 system-ui,sans-serif;margin:20vh auto;max-width:32rem;padding:0 1rem;color:#222;background:#fff}@media(prefers-color-scheme:dark){body{color:#eee;background:#111}}</style></head><body><p>` +
		htmlEscape(text) + `</p></body></html>`
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;").Replace(s)
}

// startPreview runs a preview version until it is healthy, then gives
// Caddy its address. At most appMaxPreviews of an app run: the one used
// longest ago is let go first.
func (s *Service) startPreview(site, version string) {
	ctx := context.Background()
	fail := func(msg string) {
		s.appSites.mu.Lock()
		if p := s.appSites.previews[appKey(site, version)]; p != nil {
			p.starting, p.failed, p.failedAt = false, msg, time.Now()
		}
		s.appSites.mu.Unlock()
	}
	r := s.appRunner()
	if r == nil {
		fail("apps are not set up on this server")
		return
	}
	unlock := s.appLock(site)
	s.appSites.mu.Lock()
	switching := s.appSites.switching[site] == version
	s.appSites.mu.Unlock()
	if switching || s.deploys.Current(site) == version {
		// It went live (or is going live) since the preview was opened:
		// the live version serves its preview; nothing to start here.
		unlock()
		s.appSites.mu.Lock()
		delete(s.appSites.previews, appKey(site, version))
		s.appSites.mu.Unlock()
		return
	}
	v, err := s.store.AppVersion(ctx, site, version)
	if err != nil || v.ImageGone {
		unlock()
		fail("it was removed to make room for newer ones; build it again")
		return
	}
	set, err := s.store.SiteApp(ctx, site)
	if err != nil {
		unlock()
		fail("the site does not run as an app")
		return
	}
	_, env, err := s.loadAppEnv(ctx, site)
	if err != nil {
		unlock()
		fail(errorMessage(err))
		return
	}
	limited := s.limitPreviews(ctx, r, site, version)
	in, err := s.startHealthy(ctx, r, site, v, set, env)
	if err != nil {
		s.letGo(ctx, r, site, version)
		unlock()
		fail(apps.MaskSecrets(errorMessage(err), env.secretValues()))
		if limited {
			if err := s.syncSaved(ctx); err != nil {
				slog.Warn("taking a stopped preview out of the web server's config", "site", site, "err", err)
			}
		}
		return
	}
	s.appSites.mu.Lock()
	if p := s.appSites.previews[appKey(site, version)]; p != nil {
		p.starting, p.upstream = false, in.Upstream
	}
	s.appSites.mu.Unlock()
	unlock()
	if err := s.syncSaved(ctx); err != nil {
		slog.Warn("giving the web server a preview", "site", site, "err", err)
	}
}

// limitPreviews lets go of the previews of a site used longest ago so one
// more fits, and tells whether it let one go (the web server's config then
// has to follow). The caller holds the site's lock.
func (s *Service) limitPreviews(ctx context.Context, r AppRunner, site, starting string) bool {
	limited := false
	cur := s.deploys.Current(site)
	type seen struct {
		version string
		at      time.Time
	}
	var running []seen
	s.appSites.mu.Lock()
	for k, p := range s.appSites.previews {
		if app, ver, _ := strings.Cut(k, "/"); app == site && ver != starting && ver != cur && (p.upstream != "" || p.starting) && s.appSites.switching[site] != ver {
			running = append(running, seen{ver, p.lastSeen})
		}
	}
	s.appSites.mu.Unlock()
	slices.SortFunc(running, func(a, b seen) int { return a.at.Compare(b.at) })
	for len(running) >= appMaxPreviews {
		if s.letGo(ctx, r, site, running[0].version) {
			limited = true
		}
		s.appSites.mu.Lock()
		delete(s.appSites.previews, appKey(site, running[0].version))
		s.appSites.mu.Unlock()
		running = running[1:]
	}
	return limited
}

// appStartedByHand counts a version someone started by hand as used, like
// an opened preview, so it is not let go before appPreviewIdle.
func (s *Service) appStartedByHand(site, version, upstream string) {
	s.appSites.mu.Lock()
	defer s.appSites.mu.Unlock()
	s.appSites.init()
	p := s.appSites.previews[appKey(site, version)]
	if p == nil {
		p = &appPreview{}
		s.appSites.previews[appKey(site, version)] = p
	}
	p.lastSeen = time.Now()
	if caddy.ValidAppUpstream(upstream) {
		p.upstream = upstream
	}
}

// appRouteChanged brings the web server in line at once after a version
// was stopped or started by hand (its address comes or goes), instead of
// at the next round of runApps.
func (s *Service) appRouteChanged(ctx context.Context) {
	if err := s.reconcileApps(context.WithoutCancel(ctx)); err != nil {
		slog.Debug("app sites not in line with the app service yet", "err", err)
	}
}

// runApps keeps the app service in line with the panel: at start and then
// every appReconcileEvery.
func (s *Service) runApps(ctx context.Context) {
	if s.appRunner() == nil {
		return
	}
	for {
		if err := s.reconcileApps(ctx); err != nil && ctx.Err() == nil {
			slog.Debug("app sites not in line with the app service yet", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(appReconcileEvery):
		}
	}
}

// reconcileApps makes the app service match the panel:
//   - a version still marked as being made live while no switch runs (the
//     panel restarted halfway) is marked failed; the live one is untouched;
//   - the live version of every app site runs (unless someone stopped it
//     on purpose), and its address is kept for the web server;
//   - versions that are not live, not being made live, not draining and
//     not a preview someone used lately are let go (their image is kept);
//   - versions whose release was removed (retention), and apps of sites
//     that no longer exist, are removed with their images.
//
// When the app service does not answer, nothing changes: the web server
// keeps the stored addresses, and the apps keep running without the panel.
func (s *Service) reconcileApps(ctx context.Context) error {
	r := s.appRunner()
	if r == nil {
		return nil
	}
	all, err := s.store.Sites(ctx)
	if err != nil {
		return err
	}
	appSites := map[string]store.Site{}
	var names []string
	for _, site := range all {
		if site.Kind == store.SiteKindApp {
			appSites[site.Name] = site
			names = append(names, site.Name)
		}
	}
	sets, err := s.store.SiteApps(ctx, names)
	if err != nil {
		return err
	}
	qctx, cancel := context.WithTimeout(ctx, buildStatusTimeout)
	list, err := r.List(qctx)
	cancel()
	if err != nil {
		return err
	}
	byApp := map[string]map[string]apps.Instance{}
	for _, in := range list {
		if byApp[in.App] == nil {
			byApp[in.App] = map[string]apps.Instance{}
		}
		byApp[in.App][in.Version] = in
	}
	// Databases first (#241): the app service refuses to run an app that
	// uses a database it does not run.
	dbs, err := s.store.Databases(ctx)
	if err != nil {
		return err
	}
	dbKeys := map[string]string{}
	for _, d := range dbs {
		dbKeys[d.Name] = d.ID
	}
	s.reconcileDatabases(ctx, r, dbs, byApp)
	changed := false
	now := time.Now()
	for _, name := range names {
		c, err := s.reconcileApp(ctx, r, name, sets[name], byApp[name], now)
		if err != nil {
			return err
		}
		changed = changed || c
	}
	// Apps of sites that are gone (databases are no sites).
	for app, versions := range byApp {
		if _, ok := appSites[app]; ok {
			continue
		}
		if _, ok := dbKeys[app]; ok {
			continue
		}
		for ver := range versions {
			if err := r.Remove(ctx, app, ver); err != nil {
				slog.Warn("removing a version of an app whose site is gone", "app", app, "version", ver, "err", err)
			}
		}
	}
	if imgs, err := r.Images(ctx); err == nil {
		for _, img := range imgs {
			for _, k := range img.Kept {
				app, ver, ok := strings.Cut(k, "/")
				if !ok {
					continue
				}
				s.removeStrayImage(ctx, r, app, ver, now)
			}
		}
	}
	s.reconcileAppData(ctx, appSites, sets, dbKeys)
	if changed {
		return s.syncSaved(ctx)
	}
	return nil
}

// removeStrayImage removes the kept image of a version whose site or
// release is gone. It decides under the site's lock: a build may be
// handing the version over and recording it right now.
func (s *Service) removeStrayImage(ctx context.Context, r AppRunner, app, ver string, now time.Time) {
	unlock := s.appLock(app)
	defer unlock()
	if s.appBusy(app, ver, now) {
		return
	}
	if site, err := s.store.Site(ctx, app); err == nil && site.Kind == store.SiteKindApp && s.deploys.HasRelease(app, ver) {
		return
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return
	}
	// The image of a database's version is kept while the database is
	// there (#241); one being created may be getting it right now.
	if d, err := s.store.Database(ctx, app); err == nil && (d.Version == ver || s.dbWork.busy(app)) {
		return
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return
	}
	if err := r.Remove(ctx, app, ver); err != nil {
		slog.Warn("removing the image of a version that is no longer kept", "app", app, "version", ver, "err", err)
	}
}

func (s *Service) reconcileApp(ctx context.Context, r AppRunner, site string, set store.SiteApp,
	running map[string]apps.Instance, now time.Time) (changed bool, _ error) {
	unlock := s.appLock(site)
	defer unlock()
	// The versions are read under the site's lock: read before it, a
	// switch that ended meanwhile would still look unfinished.
	all, err := s.store.AppVersions(ctx, site)
	if err != nil {
		return false, err
	}
	rows := all[site]
	s.appSites.mu.Lock()
	s.appSites.init()
	switching := s.appSites.switching[site]
	s.appSites.mu.Unlock()
	cur := s.deploys.Current(site)
	envRow, err := s.store.AppEnv(ctx, site)
	if err != nil {
		return false, err
	}
	// inst is the name the live version runs under (#144).
	inst := liveInstanceOf(cur, envRow.Instance)
	for ver, row := range rows {
		switch {
		case !s.deploys.HasRelease(site, ver) && !s.appBusy(site, ver, now):
			if err := r.Remove(ctx, site, ver); err != nil {
				slog.Warn("removing an app version that is no longer kept", "site", site, "version", ver, "err", err)
				continue
			}
			_ = s.store.DeleteAppVersion(ctx, site, ver)
			delete(running, ver)
		case row.State == store.AppVersionSwitching && ver != switching:
			s.markApp(ctx, site, ver, store.AppVersionFailed, "making it live was interrupted by a restart; make it live again", "")
		}
	}
	if cur != "" {
		row, ok := rows[cur]
		// The list was read before the site's lock: a switch or a change
		// of settings since may have run the live version again elsewhere,
		// so its address is asked for now.
		if fresh, err := r.Get(ctx, site, inst); err == nil {
			running[inst] = fresh
		} else if apps.IsNotFound(err) {
			delete(running, inst)
		}
		in, known := running[inst]
		switch {
		case !ok:
		case !known && !row.ImageGone:
			// The app service lost it (or never had it): run it again.
			env, err := s.appEnvOf(envRow)
			if err != nil {
				s.warnOnce(site, "unreadable variables", "the live version of an app cannot run again until its variables are entered again", "site", site, "version", cur)
				break
			}
			s.warnOnce(site, "", "")
			started, err := r.Run(ctx, site, inst, appSpec(set, row, env))
			if err != nil {
				slog.Warn("running the live version of an app again", "site", site, "version", cur, "err", err)
				break
			}
			in, known = started, true
		}
		if ok && !known && row.Upstream != "" {
			// The address it had may belong to another app by now: the
			// web server says the site does not run until it runs again.
			if _, err := s.store.UpdateAppVersion(ctx, site, cur, func(v *store.AppVersion) { v.Upstream = "" }); err == nil {
				changed = true
			}
		}
		if ok && known {
			up := in.Upstream
			if !caddy.ValidAppUpstream(up) {
				up = ""
			}
			if up != row.Upstream && (up != "" || in.State == apps.StateStopped || in.Desired == apps.DesiredStopped) {
				if _, err := s.store.UpdateAppVersion(ctx, site, cur, func(v *store.AppVersion) { v.Upstream = up }); err == nil {
					changed = true
				}
			}
		}
	}
	for ver := range running {
		if ver == inst || s.appBusy(site, ver, now) {
			continue
		}
		s.appSites.mu.Lock()
		p := s.appSites.previews[appKey(site, ver)]
		// A version started again with new settings (#144) that is not
		// live is never a preview: it goes at once.
		unknown := p == nil && now.Sub(s.appSites.started) < appPreviewIdle && appReleaseOf(ver) == ver
		if unknown {
			// Running from before this panel started: give it the idle
			// time from now.
			up := running[ver].Upstream
			if !caddy.ValidAppUpstream(up) || running[ver].State != apps.StateRunning {
				up = ""
			}
			s.appSites.previews[appKey(site, ver)] = &appPreview{lastSeen: now, upstream: up}
		}
		hadConfig := p != nil && p.upstream != ""
		s.appSites.mu.Unlock()
		if unknown {
			continue
		}
		s.letGo(ctx, r, site, ver)
		s.appSites.mu.Lock()
		delete(s.appSites.previews, appKey(site, ver))
		s.appSites.mu.Unlock()
		if hadConfig {
			changed = true
		}
	}
	return changed, nil
}
