package panel

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// The status and logs of running apps (#145). A site runs as an app when
// the app service knows an app of its name (apps.ValidApp is the rule of
// site names); its versions are the releases of the site the service was
// asked to run (#143 asks it). A site the actor may not see, and a site
// that does not run as an app, answer NotFound alike, as does every site
// on a server without an app service: nothing tells a static site from a
// missing one.
//
// Everything the service says is untrusted (it runs other people's code):
// states are checked against the known ones, messages are cleaned, and the
// log is cleaned line by line again (apps.CleanLogText) after the service
// cleaned it and blanked out the app's secrets.

// AppControl is what the panel uses of the app service beyond its status.
// *apps.Client satisfies it; an AppService without it has no apps.
type AppControl interface {
	List(ctx context.Context) ([]apps.Instance, error)
	Stop(ctx context.Context, app, version string) (apps.Instance, error)
	Start(ctx context.Context, app, version string) (apps.Instance, error)
	Log(ctx context.Context, app, version string, bytes int) (string, error)
	FollowLog(ctx context.Context, app, version string, bytes int, line func(at, text string) error) error
}

// Limits of reading logs through the panel.
const (
	// DefaultAppLogBytes and MaxAppLogBytes bound one read of a log.
	DefaultAppLogBytes = 64 << 10
	MaxAppLogBytes     = 256 << 10
	// MaxAppLogStreams live logs may be open at once on the server,
	// MaxAppLogStreamsPerUser of them by one person; a live log ends after
	// AppLogStreamTime (the web app opens it again).
	MaxAppLogStreams        = 64
	MaxAppLogStreamsPerUser = 6
	AppLogStreamTime        = 30 * time.Minute
)

// AppVersion is the state of one version of a site's app.
type AppVersion struct {
	// Version is the name the service runs it under: the version's id, or
	// "<id>-s<n>" for the live version started again with new settings
	// (#144); Release is the version's id.
	Version string `json:"version"`
	Release string `json:"release"`
	// Live: the version visitors get (the site's live release).
	Live bool `json:"live"`
	// State is one of running, starting, restarting (it ended without being
	// asked to and starts again at RetryAt), crash_loop (it keeps ending),
	// failed (it could not be started), stopped, paused (the server stopped
	// every app while its protection is missing) or unknown; Since is when
	// it began.
	State string `json:"state"`
	Since string `json:"since,omitempty"`
	// Stopped: someone stopped it; it stays stopped until it is started.
	Stopped   bool   `json:"stopped"`
	StartedAt string `json:"started_at,omitempty"`
	RetryAt   string `json:"retry_at,omitempty"`
	// Restarts counts the times it was started again after it ended by
	// itself; ExitCode and OutOfMemory say how it ended last, Message what
	// went wrong last.
	Restarts    int    `json:"restarts"`
	ExitCode    int    `json:"exit_code,omitempty"`
	OutOfMemory bool   `json:"out_of_memory,omitempty"`
	Message     string `json:"message,omitempty"`
	// Health is "", starting, healthy or unhealthy (its health check),
	// since HealthSince; HealthMessage says why the last check failed.
	// LongUnhealthy: unhealthy for five minutes or more.
	Health        string `json:"health,omitempty"`
	HealthSince   string `json:"health_since,omitempty"`
	HealthMessage string `json:"health_message,omitempty"`
	LongUnhealthy bool   `json:"long_unhealthy,omitempty"`
	// Limits are what it may use; Usage what it uses now (nil while it does
	// not run or was not measured yet).
	Limits AppLimits `json:"limits"`
	Usage  *AppUsage `json:"usage,omitempty"`
}

// AppLimits are the limits of a version.
type AppLimits struct {
	MemoryBytes int64 `json:"memory_bytes"`
	CPUMillis   int   `json:"cpu_millis"`
	Processes   int   `json:"processes"`
	LogBytes    int64 `json:"log_bytes"`
}

// AppUsage is what a running version uses, measured at At.
type AppUsage struct {
	MemoryBytes int64  `json:"memory_bytes"`
	CPUMillis   int    `json:"cpu_millis"`
	Processes   int    `json:"processes"`
	At          string `json:"at"`
}

// SiteApp is the app of a site: its versions, the live one first, then
// the newest.
type SiteApp struct {
	Site     string       `json:"site"`
	Versions []AppVersion `json:"versions"`
}

// AppOverview is one site's app in the administrators' overview.
type AppOverview struct {
	Site  string `json:"site"`
	Owner string `json:"owner"`
	// Known: a site of this name exists (an app may outlive its site for a
	// moment while it is removed).
	Known    bool         `json:"known"`
	Versions []AppVersion `json:"versions"`
}

var appStates = map[string]bool{
	apps.StateStarting: true, apps.StateRunning: true, apps.StateRestarting: true, apps.StateCrashLoop: true,
	apps.StateFailed: true, apps.StateStopped: true, apps.StatePaused: true,
}

var appHealth = map[string]bool{"": true, apps.HealthStarting: true, apps.HealthHealthy: true, apps.HealthUnhealthy: true}

// appControl is the app service's control, or nil without one.
func (s *Service) appControl() AppControl {
	if s.apps == nil {
		return nil
	}
	c, _ := s.apps.(AppControl)
	return c
}

// appError turns an error of the app service into one for people. Its
// own messages are meant for people; failures to reach it are not shown.
func appError(err error) error {
	var ae *apps.Error
	switch {
	case err == nil:
		return nil
	case apps.IsNotFound(err):
		return errorf(NotFound, "app not found: this site does not run as an app")
	case errors.As(err, &ae) && ae.Status == 409:
		return errorf(Conflict, "%s", cleanDetail(ae.Message))
	case errors.As(err, &ae) && ae.Status < 500:
		return errorf(Invalid, "%s", cleanDetail(ae.Message))
	case errors.As(err, &ae):
		return errorf(Unavailable, "%s", cleanDetail(ae.Message))
	}
	slog.Warn("the app service failed", "err", err)
	return errorf(Unavailable, "the service that runs apps does not answer; try again in a moment")
}

// appVersions lists the versions the service runs for a site, the live
// one first. ok is false when the site does not run as an app (or there is
// no app service, or it does not answer).
func (s *Service) appVersions(ctx context.Context, site string) ([]AppVersion, bool) {
	c := s.appControl()
	if c == nil {
		return nil, false
	}
	qctx, cancel := context.WithTimeout(ctx, buildStatusTimeout)
	defer cancel()
	list, err := c.List(qctx)
	if err != nil {
		slog.Warn("listing the apps", "err", err)
		return nil, false
	}
	out := s.appViews(ctx, list)[site]
	return out, len(out) > 0
}

// appViews groups instances by app, each app's live version first, then
// the newest.
func (s *Service) appViews(ctx context.Context, list []apps.Instance) map[string][]AppVersion {
	out := map[string][]AppVersion{}
	var names []string
	for _, in := range list {
		if apps.ValidApp(in.App) && !slices.Contains(names, in.App) {
			names = append(names, in.App)
		}
	}
	live := s.appLiveInstances(ctx, names)
	for _, in := range list {
		if !apps.ValidApp(in.App) || !apps.ValidVersion(in.Version) {
			continue
		}
		out[in.App] = append(out[in.App], s.appView(in, live[in.App]))
	}
	for app, vs := range out {
		slices.SortFunc(vs, func(a, b AppVersion) int {
			if a.Live != b.Live {
				if a.Live {
					return -1
				}
				return 1
			}
			return strings.Compare(b.Version, a.Version)
		})
		out[app] = vs
	}
	return out
}

// appView is the view of an instance; live is the name the live version
// runs under.
func (s *Service) appView(in apps.Instance, live string) AppVersion {
	v := AppVersion{
		Version: in.Version,
		Release: appReleaseOf(in.Version),
		Live:    live != "" && in.Version == live,
		State:   in.State,
		Since:   cleanStamp(in.Since), StartedAt: cleanStamp(in.StartedAt), RetryAt: cleanStamp(in.RetryAt),
		Stopped:  in.Desired == apps.DesiredStopped,
		Restarts: max(in.Restarts, 0), ExitCode: in.ExitCode, OutOfMemory: in.OutOfMemory,
		Message: cleanDetail(in.Message),
		Health:  in.Health, HealthSince: cleanStamp(in.HealthSince), HealthMessage: cleanDetail(in.HealthMessage),
		LongUnhealthy: in.LongUnhealthy,
		Limits: AppLimits{
			MemoryBytes: max(in.Limits.MemoryBytes, 0), CPUMillis: max(in.Limits.CPUMillis, 0),
			Processes: max(in.Limits.Processes, 0), LogBytes: max(in.Limits.LogBytes, 0),
		},
	}
	if !appStates[v.State] {
		v.State = "unknown"
	}
	if !appHealth[v.Health] {
		v.Health = ""
	}
	if in.Usage != nil && v.State == apps.StateRunning {
		v.Usage = &AppUsage{
			MemoryBytes: max(in.Usage.MemoryBytes, 0), CPUMillis: max(in.Usage.CPUMillis, 0),
			Processes: max(in.Usage.Processes, 0), At: cleanStamp(in.Usage.At),
		}
	}
	return v
}

// cleanStamp keeps a time of the service only when it is one.
func cleanStamp(s string) string {
	if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
		return ""
	}
	return s
}

// visibleApp returns the site's app, NotFound when the actor may not see
// the site or it does not run as an app.
func (s *Service) visibleApp(ctx context.Context, a Actor, name string) (SiteApp, error) {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return SiteApp{}, err
	}
	vs, ok := s.appVersions(ctx, site.Name)
	if !ok {
		return SiteApp{}, errorf(NotFound, "app not found: this site does not run as an app")
	}
	return SiteApp{Site: site.Name, Versions: vs}, nil
}

// appVersion returns the version of the site's app the actor names ("" for
// the live one, or the newest when none is live).
func (s *Service) appVersion(ctx context.Context, a Actor, name, version string) (SiteApp, AppVersion, error) {
	app, err := s.visibleApp(ctx, a, name)
	if err != nil {
		return SiteApp{}, AppVersion{}, err
	}
	if version == "" {
		return app, app.Versions[0], nil
	}
	for _, v := range app.Versions {
		if v.Version == version {
			return app, v, nil
		}
	}
	// The live version by its id, when it runs under another name.
	for _, v := range app.Versions {
		if v.Live && v.Release == version {
			return app, v, nil
		}
	}
	return SiteApp{}, AppVersion{}, errorf(NotFound, "version not found: the app of this site has no version %s", version)
}

// SiteApp returns the state of a site's app: every version the server
// runs (or keeps stopped), with what it uses.
func (s *Service) SiteApp(ctx context.Context, a Actor, name string) (SiteApp, error) {
	return s.visibleApp(ctx, a, name)
}

// RestartApp starts a version of a site's app again ("" for the live
// one): it is stopped (if it runs) and started. A stopped version starts.
// The activity log records the stop and the start apart.
func (s *Service) RestartApp(ctx context.Context, a Actor, name, version string) (AppVersion, error) {
	app, v, err := s.appVersion(ctx, a, name, version)
	if err != nil {
		return AppVersion{}, err
	}
	if err := needWrite(a); err != nil {
		return AppVersion{}, err
	}
	c := s.appControl()
	// Not left half done when the caller goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	// Stopping is always possible, starting only while apps are available:
	// a restart that could not start again must not stop the app.
	if st, err := s.apps.Status(ctx); err != nil || !st.Available {
		return AppVersion{}, errorf(Unavailable, "apps cannot be started on this server right now; the app was left as it is")
	}
	var in apps.Instance
	stopped := false
	if live, ok, lerr := s.liveAppSpec(ctx, app.Site); v.Live && ok {
		// The live version of an app site starts with the settings stored
		// now (#144): they may have changed while it was stopped. They are
		// read before anything is stopped.
		if lerr != nil {
			return AppVersion{}, lerr
		}
		in, stopped, err = s.restartLive(ctx, a, app.Site, v, live)
	} else {
		if !v.Stopped {
			if _, err := c.Stop(ctx, app.Site, v.Version); err != nil {
				return AppVersion{}, appError(err)
			}
			s.record(ctx, a, "app.stop", app.Site, v.Version)
			stopped = true
		}
		if in, err = c.Start(ctx, app.Site, v.Version); err != nil {
			err = appError(err)
		}
	}
	if err != nil {
		if !stopped {
			return AppVersion{}, err
		}
		return AppVersion{}, errorf(KindOf(err), "the app was stopped but could not be started again: %s", errorMessage(err))
	}
	s.record(ctx, a, "app.start", app.Site, v.Version)
	s.appStartedByHand(app.Site, v.Version, in.Upstream)
	s.appRouteChanged(ctx)
	return s.appView(in, s.liveInstanceOrEmpty(ctx, app.Site)), nil
}

// StopApp stops a version of a site's app ("" for the live one); it stays
// stopped, also when the server restarts, until it is started again.
func (s *Service) StopApp(ctx context.Context, a Actor, name, version string) (AppVersion, error) {
	app, v, err := s.appVersion(ctx, a, name, version)
	if err != nil {
		return AppVersion{}, err
	}
	if err := needWrite(a); err != nil {
		return AppVersion{}, err
	}
	// The service keeps it stopped once asked, also when the caller goes
	// away meanwhile: the activity log must say so.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	in, err := s.appControl().Stop(ctx, app.Site, v.Version)
	if err != nil {
		return AppVersion{}, appError(err)
	}
	s.record(ctx, a, "app.stop", app.Site, v.Version)
	s.appRouteChanged(ctx)
	return s.appView(in, s.liveInstanceOrEmpty(ctx, app.Site)), nil
}

// AppLogLine is one line of what an app printed.
type AppLogLine struct {
	Time string `json:"time"`
	Text string `json:"text"`
}

// AppLog is the end of a version's log.
type AppLog struct {
	Site    string       `json:"site"`
	Version string       `json:"version"`
	Lines   []AppLogLine `json:"lines"`
}

// appLogBytes keeps a requested amount of log within the limits.
func appLogBytes(n int) int {
	if n <= 0 {
		return DefaultAppLogBytes
	}
	return min(n, MaxAppLogBytes)
}

// SiteAppLog returns the last bytes of a version's log ("" for the live
// version): what the app printed, cleaned, with its secrets blanked out.
// A version that could not be made live is no longer run; the app
// service keeps the end of its log for a while (failedAppLog).
func (s *Service) SiteAppLog(ctx context.Context, a Actor, name, version string, bytes int) (AppLog, error) {
	var site, ver string
	failed := false
	app, v, err := s.appVersion(ctx, a, name, version)
	switch {
	case err == nil:
		site, ver = app.Site, v.Version
	case version != "" && KindOf(err) == NotFound:
		if site, err = s.failedAppVersion(ctx, a, name, version, err); err != nil {
			return AppLog{}, err
		}
		ver, failed = version, true
	default:
		return AppLog{}, err
	}
	text, err := s.appControl().Log(ctx, site, ver, appLogBytes(bytes))
	if failed && apps.IsNotFound(err) {
		return AppLog{}, errorf(NotFound, "the output of version %s is no longer kept", ver)
	}
	if err != nil {
		return AppLog{}, appError(err)
	}
	out := AppLog{Site: site, Version: ver, Lines: []AppLogLine{}}
	_ = apps.ReadLogLines(strings.NewReader(text), func(at, text string) error {
		out.Lines = append(out.Lines, AppLogLine{Time: at, Text: text})
		return nil
	})
	return out, nil
}

// failedAppVersion returns the site of a version of its app that could not
// be made live (its release is there, marked failed), when the actor may
// see the site; else notFound.
func (s *Service) failedAppVersion(ctx context.Context, a Actor, name, version string, notFound error) (string, error) {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return "", err
	}
	if site.Kind != store.SiteKindApp || s.appControl() == nil || !apps.ValidVersion(version) {
		return "", notFound
	}
	rows, err := s.store.AppVersions(ctx, site.Name)
	if err != nil {
		return "", storeError(err)
	}
	if row, ok := rows[site.Name][version]; !ok || row.State != store.AppVersionFailed {
		return "", notFound
	}
	return site.Name, nil
}

// FollowSiteAppLog calls line with the end of a version's log and then
// with every new line, until ctx ends, AppLogStreamTime passed, the
// version is removed or line fails. It returns the version it follows
// before the first line through started. Live logs are limited per server
// and per person (Throttled).
func (s *Service) FollowSiteAppLog(ctx context.Context, a Actor, name, version string, bytes int, started func(version string), line func(AppLogLine) error) error {
	app, v, err := s.appVersion(ctx, a, name, version)
	if err != nil {
		return err
	}
	release, err := logStreams.take(a.UserID)
	if err != nil {
		return err
	}
	defer release()
	ctx, stop := context.WithTimeout(ctx, AppLogStreamTime)
	defer stop()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// Whoever lost access meanwhile (signed out, token deleted, site given
	// away, version removed) stops getting lines within appLogRecheck.
	go func() {
		tick := time.NewTicker(appLogRecheck)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			fresh, err := s.refreshActor(ctx, a)
			if err == nil {
				_, _, err = s.appVersion(ctx, fresh, name, v.Version)
			}
			if err != nil && ctx.Err() == nil {
				cancel(errAccessEnded)
				return
			}
		}
	}()
	started(v.Version)
	err = s.appControl().FollowLog(ctx, app.Site, v.Version, appLogBytes(bytes), func(at, text string) error {
		return line(AppLogLine{Time: at, Text: text})
	})
	if errors.Is(context.Cause(ctx), errAccessEnded) {
		return errorf(NotFound, "this log is no longer available to you")
	}
	if err != nil && ctx.Err() == nil {
		return appError(err)
	}
	return nil
}

// appLogRecheck is how often a live log checks that its reader may still
// read it.
var appLogRecheck = 2 * time.Minute

var errAccessEnded = errors.New("access ended")

// streamLimiter counts the open live logs.
type streamLimiter struct {
	mu     sync.Mutex
	total  int
	byUser map[string]int
}

var logStreams = &streamLimiter{byUser: map[string]int{}}

func (l *streamLimiter) take(user string) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= MaxAppLogStreams || l.byUser[user] >= MaxAppLogStreamsPerUser {
		return nil, errorf(Throttled, "too many live logs are open; close one and try again")
	}
	l.total++
	l.byUser[user]++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.total--
			if l.byUser[user]--; l.byUser[user] <= 0 {
				delete(l.byUser, user)
			}
		})
	}, nil
}

// AppsOverview lists every app the server runs with its versions and what
// they use, for administrators.
func (s *Service) AppsOverview(ctx context.Context, a Actor) ([]AppOverview, error) {
	if err := needAdmin(a); err != nil {
		return nil, err
	}
	out := []AppOverview{}
	c := s.appControl()
	if c == nil {
		return out, nil
	}
	qctx, cancel := context.WithTimeout(ctx, buildStatusTimeout)
	defer cancel()
	list, err := c.List(qctx)
	if err != nil {
		return nil, appError(err)
	}
	sites, err := s.sitesByName(ctx)
	if err != nil {
		return nil, err
	}
	for app, vs := range s.appViews(ctx, list) {
		site, known := sites[app]
		out = append(out, AppOverview{Site: app, Owner: site.Owner, Known: known, Versions: vs})
	}
	slices.SortFunc(out, func(x, y AppOverview) int { return strings.Compare(x.Site, y.Site) })
	return out, nil
}
