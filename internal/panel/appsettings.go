package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// Settings of a running app (#144): the port it listens on and its
// environment variables, next to the health check of #143. They are not
// the build's variables (buildsettings.go): these reach the running app
// only.
//
// Variables are stored sealed as a whole (appVariablesPurpose). The values
// of secret ones are never shown again, to anyone; they are passed to the
// app service as Spec.Secrets, which blanks them out of the app's log, and
// they never appear in the panel's log, activity entries, errors or
// answers.
//
// Changing what the app runs with (port or variables) never stops the
// live version without a healthy replacement: the live version's image is
// started a second time under a new name in the app service (an instance,
// appInstanceName) with the new settings, next to the old one, and goes
// through the same steps as a version going live (makeAppLive): health
// check, then the web server is switched, then the old one drains and is
// let go. The new settings are stored only once the new instance serves,
// in one transaction with its name and address; if it does not become
// healthy the old settings stay, the old instance keeps serving, and the
// answer says why. Changing only the health check or the kind of app
// restarts nothing.

// appVariablesPurpose is the purpose of the sealed variables. It is part
// of the stored format: never change it.
const appVariablesPurpose = "ownpanel app variables"

// Limits of an app's variables (within those of apps.Spec).
const (
	MaxAppVariables      = apps.MaxPanelVariables
	MaxAppVariableBytes  = apps.MaxEnvValueBytes
	MaxAppVariablesBytes = 128 << 10
)

// AppVariable is an environment variable of a running app as shown. Value
// is empty for secret ones: it is never shown again.
type AppVariable struct {
	Name   string `json:"name"`
	Value  string `json:"value,omitempty"`
	Secret bool   `json:"secret"`
	// Database names the linked database that sets it (#241); such a
	// variable is changed by its link only.
	Database string `json:"database,omitempty"`
}

// AppVariableInput is a variable to save. Value nil keeps the value the
// variable of the same name has now (so secret values need not be entered
// again); a new variable needs a value.
type AppVariableInput struct {
	Name   string  `json:"name"`
	Value  *string `json:"value"`
	Secret bool    `json:"secret"`
}

// String keeps values out of logs.
func (v AppVariableInput) String() string { return v.Name }

// GoString is String.
func (v AppVariableInput) GoString() string { return "AppVariableInput{" + v.Name + "}" }

// appVar is a variable as sealed.
type appVar struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
}

// String keeps values out of logs.
func (v appVar) String() string { return v.Name }

// GoString is String.
func (v appVar) GoString() string { return "appVar{" + v.Name + "}" }

// appEnv is what the panel gives a running app on top of its image: the
// port (0: the image's) and the variables.
type appEnv struct {
	Port int
	Vars []appVar
	// Links are the databases linked to the site (#241), with the
	// variables they set.
	Links []appLink
}

// String keeps values out of logs.
func (e appEnv) String() string {
	return fmt.Sprintf("app env (port %d, %d variables, %d databases)", e.Port, len(e.Vars), len(e.Links))
}

// GoString is String.
func (e appEnv) GoString() string { return e.String() }

// maps are the variables as apps.Spec takes them. With a port of its own
// the app is also told it in PORT (the presets listen on it).
func (e appEnv) maps() (env, secrets map[string]string) {
	put := func(m *map[string]string, k, v string) {
		if *m == nil {
			*m = map[string]string{}
		}
		(*m)[k] = v
	}
	for _, v := range e.Vars {
		if v.Secret {
			put(&secrets, v.Name, v.Value)
		} else {
			put(&env, v.Name, v.Value)
		}
	}
	for _, l := range e.Links {
		for name, value := range l.Vars {
			if l.Secret[name] {
				put(&secrets, name, value)
			} else {
				put(&env, name, value)
			}
		}
	}
	if e.Port > 0 {
		put(&env, "PORT", strconv.Itoa(e.Port))
	}
	return env, secrets
}

// secretValues are the values to blank out of anything shown.
func (e appEnv) secretValues() []string {
	var out []string
	for _, v := range e.Vars {
		if v.Secret {
			out = append(out, v.Value)
		}
	}
	for _, l := range e.Links {
		for name, value := range l.Vars {
			if l.Secret[name] {
				out = append(out, value)
			}
		}
	}
	return out
}

// uses are the databases the app is linked to (apps.Spec.Uses), sorted.
func (e appEnv) uses() []string {
	var out []string
	for _, l := range e.Links {
		out = append(out, l.Database)
	}
	slices.Sort(out)
	return out
}

// linkedNames maps the variables the links set to their database.
func (e appEnv) linkedNames() map[string]string {
	out := map[string]string{}
	for _, l := range e.Links {
		for name := range l.Vars {
			out[name] = l.Database
		}
	}
	return out
}

// sameRun tells whether two envs make the same container.
func (e appEnv) sameRun(o appEnv) bool {
	if e.Port != o.Port || len(e.Vars) != len(o.Vars) || !slices.Equal(e.uses(), o.uses()) {
		return false
	}
	ea, es := e.maps()
	oa, osec := o.maps()
	if !maps.Equal(ea, oa) || !maps.Equal(es, osec) {
		return false
	}
	a := map[string]appVar{}
	for _, v := range e.Vars {
		a[v.Name] = v
	}
	for _, v := range o.Vars {
		if a[v.Name] != v {
			return false
		}
	}
	return true
}

// appVariableName checks a variable's name: upper-case letters, digits
// and _, not starting with a digit, not one kept for others
// (apps.ValidEnvName, apps.ReservedEnv).
func appVariableName(name string) error {
	if name == "" {
		return errorf(Invalid, "every variable needs a name")
	}
	if len(name) > apps.MaxEnvNameBytes {
		return errorf(Invalid, "the name of a variable is longer than %d characters", apps.MaxEnvNameBytes)
	}
	if !apps.ValidEnvName(name) {
		return errorf(Invalid, "%s: a variable's name uses upper-case letters, digits and _ only, not starting with a digit", plainText(name, 64))
	}
	if name == "PORT" {
		return errorf(Invalid, "PORT is set by the panel: set the port the app listens on in its settings instead")
	}
	if apps.ReservedEnv(name) {
		for _, p := range []string{"LD_", "OWNPANEL_"} {
			if strings.HasPrefix(name, p) {
				return errorf(Invalid, "%s: names starting with %s are kept for the server", name, p)
			}
		}
		return errorf(Invalid, "%s is set by the server for every app and cannot be changed", name)
	}
	return nil
}

// cleanAppVariables checks the variables to save; a variable without a
// value keeps the value of the stored one of the same name. Messages name
// variables, never values.
func cleanAppVariables(in []AppVariableInput, old []appVar) ([]appVar, error) {
	if len(in) > MaxAppVariables {
		return nil, errorf(Invalid, "an app can have at most %d variables", MaxAppVariables)
	}
	had := map[string]appVar{}
	for _, v := range old {
		had[v.Name] = v
	}
	seen := map[string]bool{}
	total := 0
	out := make([]appVar, 0, len(in))
	for _, v := range in {
		if err := appVariableName(v.Name); err != nil {
			return nil, err
		}
		if seen[v.Name] {
			return nil, errorf(Invalid, "%s is there twice", v.Name)
		}
		seen[v.Name] = true
		av := appVar{Name: v.Name, Secret: v.Secret}
		switch {
		case v.Value != nil:
			av.Value = *v.Value
		case had[v.Name].Secret && !v.Secret:
			// Keeping a secret's value while making it plain would show
			// it: a plain variable needs its value sent.
			return nil, errorf(Invalid, "enter a value for %s to make it a variable that is not secret", v.Name)
		case had[v.Name].Name != "":
			av.Value = had[v.Name].Value
		default:
			return nil, errorf(Invalid, "enter a value for %s", v.Name)
		}
		switch {
		case len(av.Value) > MaxAppVariableBytes:
			return nil, errorf(Invalid, "the value of %s is longer than %d KB", v.Name, MaxAppVariableBytes>>10)
		case !utf8.ValidString(av.Value) || strings.ContainsAny(av.Value, "\x00\r\n"):
			return nil, errorf(Invalid, "the value of %s must be one line of text", v.Name)
		case av.Secret && utf8.RuneCountInString(av.Value) < apps.MinSecretMask:
			// At least as many bytes, so the app service blanks it out.
			return nil, errorf(Invalid, "%s: a secret value needs at least %d characters", v.Name, apps.MinSecretMask)
		}
		total += len(av.Name) + len(av.Value)
		out = append(out, av)
	}
	if total > MaxAppVariablesBytes {
		return nil, errorf(Invalid, "the variables are larger than %d KB together", MaxAppVariablesBytes>>10)
	}
	return out, nil
}

// appEnvOf unseals what is stored for a site. When the variables cannot
// be read, it returns the port with no variables and an error (Conflict):
// nothing may run or be stored as if the app had no variables until they
// are entered again.
func (s *Service) appEnvOf(row store.AppEnv) (appEnv, error) {
	out := appEnv{Port: row.Port}
	links, err := s.appLinksOf(row.Links)
	if err != nil {
		return out, err
	}
	out.Links = links
	if len(row.Variables) == 0 {
		return out, nil
	}
	if s.secrets == nil {
		return out, errorf(Conflict, "%s", errAppVarsUnreadable)
	}
	raw, err := s.secrets.Open(row.Variables, appVariablesPurpose)
	if err != nil {
		return out, errorf(Conflict, "%s", errAppVarsUnreadable)
	}
	var vars []appVar
	if err := json.Unmarshal(raw, &vars); err != nil {
		return out, errorf(Conflict, "%s", errAppVarsUnreadable)
	}
	out.Vars = vars
	return out, nil
}

// errAppVarsUnreadable says why an app whose variables cannot be read is
// not started or changed.
const errAppVarsUnreadable = "the app's variables cannot be read (the server's secret key has changed or they are damaged); enter them again under the variables of the running app"

// loadAppEnv reads and unseals what a site's versions run with.
func (s *Service) loadAppEnv(ctx context.Context, site string) (store.AppEnv, appEnv, error) {
	row, err := s.store.AppEnv(ctx, site)
	if err != nil {
		return store.AppEnv{}, appEnv{}, storeError(err)
	}
	env, err := s.appEnvOf(row)
	return row, env, err
}

// sealAppVars seals variables for the store (nil for none).
func (s *Service) sealAppVars(vars []appVar) ([]byte, error) {
	if len(vars) == 0 {
		return nil, nil
	}
	if s.secrets == nil {
		return nil, errorf(Internal, "no secret key configured; variables cannot be stored")
	}
	raw, err := json.Marshal(vars)
	if err != nil {
		return nil, newError(Internal, err)
	}
	return s.secrets.Seal(raw, appVariablesPurpose), nil
}

// appVariablesView shows variables: secret values never.
func appVariablesView(vars []appVar) []AppVariable {
	out := make([]AppVariable, 0, len(vars))
	for _, v := range vars {
		av := AppVariable{Name: v.Name, Secret: v.Secret}
		if !v.Secret {
			av.Value = v.Value
		}
		out = append(out, av)
	}
	return out
}

// linkedVariablesView shows the variables links set (#241), sorted by
// name; values that hold the password never.
func linkedVariablesView(links []store.AppLink) []AppVariable {
	var out []AppVariable
	for _, l := range links {
		for name, f := range l.Vars {
			av := AppVariable{Name: name, Secret: secretDatabaseField(f), Database: l.Database}
			if !av.Secret {
				av.Value = databaseConnection(l.Database, l.Engine, "", l.Exposed).field(f)
			}
			out = append(out, av)
		}
	}
	slices.SortFunc(out, func(a, b AppVariable) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// appInstanceSep marks the name of a version started again with new
// settings: "<version>-s<n>". Release ids of apps end in hex digits
// (deploy.NewReleaseID), so no version is named like that.
const appInstanceSep = "-s"

// appInstanceName is the n-th name for running version again.
func appInstanceName(version string, n int) string {
	return version + appInstanceSep + strconv.Itoa(n)
}

// appReleaseOf is the version an instance name runs.
func appReleaseOf(instance string) string {
	i := strings.LastIndex(instance, appInstanceSep)
	if i <= 0 || i+len(appInstanceSep) == len(instance) {
		return instance
	}
	for _, c := range instance[i+len(appInstanceSep):] {
		if c < '0' || c > '9' {
			return instance
		}
	}
	return instance[:i]
}

// liveInstanceOf is the name the live version cur runs under, given the
// stored instance name.
func liveInstanceOf(cur, stored string) string {
	if cur != "" && stored != "" && appReleaseOf(stored) == cur {
		return stored
	}
	return cur
}

// appLiveInstance is the name the live version of a site runs under in
// the app service ("" without a live version).
func (s *Service) appLiveInstance(ctx context.Context, site string) (string, error) {
	cur := s.deploys.Current(site)
	if cur == "" {
		return "", nil
	}
	row, err := s.store.AppEnv(ctx, site)
	if err != nil {
		return "", err
	}
	return liveInstanceOf(cur, row.Instance), nil
}

// appLiveInstances is appLiveInstance for several sites (one query).
func (s *Service) appLiveInstances(ctx context.Context, sites []string) map[string]string {
	out := map[string]string{}
	rows, err := s.store.AppEnvs(ctx, sites)
	if err != nil {
		slog.Warn("reading how apps run", "err", err)
	}
	for _, site := range sites {
		out[site] = liveInstanceOf(s.deploys.Current(site), rows[site].Instance)
	}
	return out
}

// SetSiteAppVariables replaces the variables of an app site's running
// versions and restarts the live one with them, without downtime (see the
// top of this file).
func (s *Service) SetSiteAppVariables(ctx context.Context, a Actor, name string, in []AppVariableInput) (Site, error) {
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
	set, err := s.store.SiteApp(ctx, site.Name)
	if err != nil {
		return Site{}, storeError(err)
	}
	if err := s.applyAppSettings(ctx, a, site.Name, set, appChange{newVars: true}, func(have appEnv) (appEnv, error) {
		linked := have.linkedNames()
		for _, v := range in {
			if db, ok := linked[v.Name]; ok {
				return appEnv{}, errorf(Invalid, "%s is set by the link to the database %s; unlink it to set the variable yourself", v.Name, db)
			}
		}
		vars, err := cleanAppVariables(in, have.Vars)
		if err != nil {
			return appEnv{}, err
		}
		return appEnv{Port: have.Port, Vars: vars, Links: have.Links}, nil
	}); err != nil {
		return Site{}, err
	}
	return s.Site(ctx, a, site.Name)
}

// applyAppSettings stores new settings of an app site; next gives the new
// port and variables from the stored ones. When they change what the live
// version runs with, it is started again with them first (see the top of
// this file); nothing is stored when that fails.
//
// c.newVars says that next replaces the variables with a list the caller
// sent in full. Stored variables that cannot be read are never replaced
// by anything else (other changes are refused until they are entered
// again), and the live version is then never changed in place: what it
// runs with is not known.
func (s *Service) applyAppSettings(ctx context.Context, a Actor, site string, set store.SiteApp, c appChange, next func(appEnv) (appEnv, error)) error {
	newVars := c.newVars
	// Not left half done when the caller goes away.
	ctx = context.WithoutCancel(ctx)
	unlock := s.appLock(site)
	defer unlock()
	oldSet, err := s.store.SiteApp(ctx, site)
	if err != nil {
		return storeError(err)
	}
	// What no change here touches comes from what is stored: the key of
	// the app's data, its image, and what a template chose (#243).
	set.ID, set.CreatedAt, set.Image, set.User, set.MemoryBytes = oldSet.ID, oldSet.CreatedAt, oldSet.Image, oldSet.User, oldSet.MemoryBytes
	row, have, err := s.loadAppEnv(ctx, site)
	unreadable := err != nil
	if unreadable && (KindOf(err) != Conflict || !newVars) {
		return err
	}
	env, err := next(have)
	if err != nil {
		return err
	}
	sealed, err := s.sealAppVars(env.Vars)
	if err != nil {
		return err
	}
	change := store.AppSettingsChange{App: &set, Port: env.Port, Variables: sealed, By: a.UserID, Links: c.links}
	detail, action := appSettingsDetail(set, env), "site.app-settings"
	if c.action != "" {
		detail, action = c.detail, c.action
	}
	// same: the new settings make the same container as the stored ones;
	// with force the live version runs with something else, so it is
	// started again anyway.
	same := !unreadable && !c.force && have.sameRun(env)
	commit := func() error {
		if c.probe {
			return nil
		}
		if err := s.store.CommitAppSettings(ctx, site, change); err != nil {
			return storeError(err)
		}
		s.record(ctx, a, action, site, detail)
		return nil
	}

	r := s.appRunner()
	cur := s.deploys.Current(site)
	if r == nil || cur == "" {
		return commit()
	}
	inst := liveInstanceOf(cur, row.Instance)
	v, err := s.store.AppVersion(ctx, site, cur)
	if err != nil {
		return commit()
	}
	in, err := r.Get(ctx, site, inst)
	switch {
	case apps.IsNotFound(err):
		// The app service does not run it now: the reconcile loop runs it
		// again with what is stored.
		return commit()
	case err != nil && same:
		return commit()
	case err != nil:
		return errorf(KindOf(appError(err)), "the app could not be started with the new settings, so nothing was changed: %s", errorMessage(appError(err)))
	case in.Desired == apps.DesiredStopped:
		// Stopped on purpose: it starts with these settings (RestartApp).
		return commit()
	case same && c.probe:
		return nil
	case same:
		// Only the health check (or how it is built) changed: no restart.
		if err := commit(); err != nil {
			return err
		}
		if _, err := r.Run(ctx, site, inst, appSpec(set, v, env)); err != nil {
			slog.Warn("giving the live version its new health check", "site", site, "err", err)
		}
		return nil
	}

	// Start the live version again with the new settings next to the old
	// one, then switch, as when a version goes live.
	if err := s.roomForCopy(ctx, r, site, inst); err != nil {
		return err
	}
	n, err := s.store.NextAppRun(ctx, site)
	if err != nil {
		return storeError(err)
	}
	newInst := appInstanceName(cur, n)
	s.appSites.mu.Lock()
	s.appSites.init()
	s.appSites.switching[site] = newInst
	s.appSites.mu.Unlock()
	endSwitch := func() {
		s.appSites.mu.Lock()
		if s.appSites.switching[site] == newInst {
			delete(s.appSites.switching, site)
		}
		s.appSites.mu.Unlock()
	}
	defer endSwitch()
	slog.Info("starting the live app version again with new settings", "site", site, "version", cur, "as", newInst)
	nv := v
	nv.Version = newInst // the name in the app service
	started, err := s.startHealthy(ctx, r, site, nv, set, env)
	if err != nil {
		// The reason speaks of a new version (startHealthy); here it is
		// the live one with new settings.
		msg := strings.Replace(errorMessage(err), "the new version", "the app with the new settings", 1)
		msg = apps.MaskSecrets(msg, append(env.secretValues(), have.secretValues()...))
		if c.stopped != nil {
			return s.stopForChange(ctx, a, r, site, cur, inst, newInst, msg, change, c, endSwitch)
		}
		endSwitch()
		s.letGo(ctx, r, site, newInst)
		if !c.probe {
			s.record(ctx, a, action+"-failed", site, detail)
		}
		if in.State != apps.StateRunning || in.Health == apps.HealthUnhealthy {
			// Nothing ran well before: say so instead of promising that
			// the app keeps running.
			return &Error{Kind: Conflict, Code: CodeAppUnhealthy, Msg: msg + "; nothing was changed, and the app is still not running as it did not before either: look at its log and settings"}
		}
		return &Error{Kind: Conflict, Code: CodeAppUnhealthy, Msg: msg + "; the app keeps running with its previous settings, which were kept"}
	}
	if c.probe {
		endSwitch()
		s.letGo(ctx, r, site, newInst)
		return nil
	}
	change.Live, change.Instance, change.Upstream = cur, newInst, started.Upstream
	s.syncMu.Lock()
	if err := s.store.CommitAppSettings(ctx, site, change); err != nil {
		s.syncMu.Unlock()
		endSwitch()
		s.letGo(ctx, r, site, newInst)
		return storeError(err)
	}
	err = s.syncLocked(ctx)
	if err != nil {
		// The web server still sends visitors to the old instance: put
		// back what was stored.
		back := store.AppSettingsChange{App: &oldSet, Port: row.Port, Variables: row.Variables, Live: cur, Instance: row.Instance, Upstream: v.Upstream, Links: c.undoLinks}
		if berr := s.store.CommitAppSettings(ctx, site, back); berr != nil {
			slog.Error("putting back the settings of an app that could not be switched", "site", site, "err", berr)
		}
	}
	s.syncMu.Unlock()
	if err != nil {
		slog.Error("switching the web server to an app started with new settings failed", "site", site, "err", err)
		endSwitch()
		s.letGo(ctx, r, site, newInst)
		s.record(ctx, a, action+"-failed", site, detail)
		return &Error{Kind: Unavailable, Code: CodeAppUnhealthy, Msg: "the web server could not be switched to the app with the new settings; it keeps running with its previous settings", Err: err}
	}
	s.record(ctx, a, action, site, detail)
	if inst != newInst {
		s.drain(site, inst)
	}
	return nil
}

// stopForChange handles a change the app must take even though it did
// not start with it (appChange.stopped): the copy started with the new
// settings (newInst) is stopped and becomes what the live version cur runs
// as, the change is stored with it, and the old copy (inst), which still
// runs with what was taken away, goes. Nothing keeps running with a
// database's password that is no longer the app's; once started again, the
// app runs with the stored settings. The caller holds the site's lock.
func (s *Service) stopForChange(ctx context.Context, a Actor, r AppRunner, site, cur, inst, newInst, why string, change store.AppSettingsChange, c appChange, endSwitch func()) error {
	defer endSwitch()
	ctl := s.appControl()
	if ctl == nil {
		s.letGo(ctx, r, site, newInst)
		return errorf(Unavailable, "%s; the app cannot be stopped here, so nothing was changed", why)
	}
	if _, err := ctl.Stop(ctx, site, newInst); err != nil {
		endSwitch()
		s.letGo(ctx, r, site, newInst)
		return errorf(KindOf(appError(err)), "%s, and it could not be stopped, so nothing was changed: %s", why, errorMessage(appError(err)))
	}
	change.Live, change.Instance, change.Upstream = cur, newInst, ""
	s.syncMu.Lock()
	err := s.store.CommitAppSettings(ctx, site, change)
	if err == nil {
		if serr := s.syncLocked(ctx); serr != nil {
			// Visitors get no answer from the app either way; the next
			// sync catches up.
			slog.Warn("updating the web server for an app stopped after a change", "site", site, "err", serr)
		}
	}
	s.syncMu.Unlock()
	if err != nil {
		endSwitch()
		s.letGo(ctx, r, site, newInst)
		return storeError(err)
	}
	action, detail := c.action, c.detail
	s.record(ctx, a, action, site, detail)
	s.record(ctx, a, "app.stop", site, newInst)
	endSwitch()
	if inst != newInst {
		s.letGo(ctx, r, site, inst)
	}
	*c.stopped = why
	return nil
}

// appChange says what kind of change applyAppSettings makes.
type appChange struct {
	newVars bool
	// force starts the live version again even when the stored settings
	// make the same container: what it runs with changed elsewhere (a
	// database's new password).
	force bool
	// links are stored with the settings; undoLinks put them back when
	// the web server cannot be switched.
	links, undoLinks []store.DatabaseLinkChange
	// stopped, when not nil, lets the change go through even when the app
	// does not start with it (a database it needs is taken away on
	// purpose): the live version is stopped instead of keeping what it ran
	// with, the change is stored, and *stopped says why it did not start.
	stopped *string
	// probe only finds out whether the app starts with the change: the
	// copy started with it goes again, and nothing is stored or switched
	// (nil when it would start or there is nothing to start).
	probe bool
	// action and detail name the change in the activity log ("" for the
	// app's settings).
	action, detail string
}

// appSettingsDetail is the activity entry of new settings: names, never
// values.
func appSettingsDetail(set store.SiteApp, env appEnv) string {
	port := "from the image"
	if env.Port > 0 {
		port = strconv.Itoa(env.Port)
	}
	d := fmt.Sprintf("health check %s, wait %d s, kind %s, port %s", set.HealthPath, set.HealthTimeoutSeconds, orAuto(set.Preset), port)
	if set.Dockerfile != "" {
		d += ", Dockerfile " + set.Dockerfile
	}
	var plain, secret []string
	for _, v := range env.Vars {
		if v.Secret {
			secret = append(secret, v.Name)
		} else {
			plain = append(plain, v.Name)
		}
	}
	if len(plain) > 0 {
		d += ", variables " + strings.Join(plain, " ")
	}
	if len(secret) > 0 {
		d += ", secret variables " + strings.Join(secret, " ")
	}
	return d
}

// liveInstanceOrEmpty is appLiveInstance, "" when it cannot be read.
func (s *Service) liveInstanceOrEmpty(ctx context.Context, site string) string {
	inst, err := s.appLiveInstance(ctx, site)
	if err != nil {
		return ""
	}
	return inst
}

// liveAppSpec reads how the live version of an app site runs, before
// anything is stopped. ok is false for sites that are not app sites of
// this panel (they are started as they were).
func (s *Service) liveAppSpec(ctx context.Context, site string) (apps.Spec, bool, error) {
	st, err := s.store.Site(ctx, site)
	if s.appRunner() == nil || err != nil || st.Kind != store.SiteKindApp {
		return apps.Spec{}, false, nil
	}
	cur := s.deploys.Current(site)
	set, err := s.store.SiteApp(ctx, site)
	if err != nil {
		return apps.Spec{}, true, storeError(err)
	}
	v, err := s.store.AppVersion(ctx, site, cur)
	if err != nil {
		return apps.Spec{}, true, storeError(err)
	}
	_, env, err := s.loadAppEnv(ctx, site)
	if err != nil {
		return apps.Spec{}, true, errorf(KindOf(err), "%s; the app was left as it is", errorMessage(err))
	}
	spec := appSpec(set, v, env)
	if err := spec.Validate(); err != nil {
		return apps.Spec{}, true, errorf(Invalid, "the app cannot be started with its settings (%v); the app was left as it is", err)
	}
	return spec, true, nil
}

// restartLive stops the live version (unless it is stopped) and runs it
// with spec, under the site's lock, as long as it is still what serves the
// site. stopped says whether it stopped anything; errors are panel errors.
func (s *Service) restartLive(ctx context.Context, a Actor, site string, v AppVersion, spec apps.Spec) (in apps.Instance, stopped bool, err error) {
	unlock := s.appLock(site)
	defer unlock()
	if live, err := s.appLiveInstance(ctx, site); err != nil || live != v.Version {
		return apps.Instance{}, false, errorf(Conflict, "the live version changed meanwhile; the app was left as it is")
	}
	// Settings saved while waiting for the lock; the app is not stopped
	// when they cannot be read now.
	fresh, ok, err := s.liveAppSpec(ctx, site)
	if ok && err != nil {
		return apps.Instance{}, false, err
	}
	if ok {
		spec = fresh
	}
	if !v.Stopped {
		if _, err := s.appControl().Stop(ctx, site, v.Version); err != nil {
			return apps.Instance{}, false, appError(err)
		}
		s.record(ctx, a, "app.stop", site, v.Version)
		stopped = true
	}
	in, err = s.appRunner().Run(ctx, site, v.Version, spec)
	if err != nil {
		return apps.Instance{}, stopped, appError(err)
	}
	return in, stopped, nil
}

// roomForCopy makes sure the app service can take one more copy of a
// site's app (it knows at most apps.MaxVersionsPerApp): previews are let
// go first (the one used longest ago), then copies that still drain after
// an earlier change, oldest first. The live copy live and what is being
// made live are never touched (letGo). Versions stopped by hand and
// previews in use stay; when they fill the limit, the error names them.
// The caller holds the site's lock.
func (s *Service) roomForCopy(ctx context.Context, r AppRunner, site, live string) error {
	known := func() ([]apps.Instance, error) {
		qctx, cancel := context.WithTimeout(ctx, buildStatusTimeout)
		defer cancel()
		list, err := r.List(qctx)
		if err != nil {
			return nil, appError(err)
		}
		var out []apps.Instance
		for _, in := range list {
			if in.App == site {
				out = append(out, in)
			}
		}
		return out, nil
	}
	list, err := known()
	if err != nil {
		return err
	}
	if len(list) < apps.MaxVersionsPerApp {
		return nil
	}
	synced := s.limitPreviews(ctx, r, site, "")
	if list, err = known(); err != nil {
		return err
	}
	// Copies that still drain, oldest first: their requests had a few
	// seconds already.
	type draining struct {
		version string
		until   time.Time
	}
	var old []draining
	s.appSites.mu.Lock()
	for _, in := range list {
		if until, ok := s.appSites.draining[appKey(site, in.Version)]; ok && in.Version != live {
			old = append(old, draining{in.Version, until})
		}
	}
	s.appSites.mu.Unlock()
	slices.SortFunc(old, func(a, b draining) int { return a.until.Compare(b.until) })
	for i := 0; len(list)-i >= apps.MaxVersionsPerApp && i < len(old); i++ {
		k := appKey(site, old[i].version)
		s.appSites.mu.Lock()
		delete(s.appSites.draining, k) // letGo spares what drains
		s.appSites.mu.Unlock()
		if s.letGo(ctx, r, site, old[i].version) {
			synced = true
		} else {
			s.appSites.mu.Lock()
			s.appSites.draining[k] = old[i].until // still let go when it ends
			s.appSites.mu.Unlock()
		}
	}
	if synced {
		if err := s.syncSaved(ctx); err != nil {
			slog.Warn("taking stopped copies out of the web server's config", "site", site, "err", err)
		}
	}
	if list, err = known(); err != nil {
		return err
	}
	if len(list) >= apps.MaxVersionsPerApp {
		return s.copyLimitError(site, live, list)
	}
	return nil
}

// copyLimitError says why an app has no room for one more copy: what the
// copies besides the live one are and what helps. Waiting a few seconds
// is only suggested while copies are still being replaced or prepared.
func (s *Service) copyLimitError(site, live string, list []apps.Instance) error {
	var stopped, previews []string
	waiting := 0
	now := time.Now()
	s.appSites.mu.Lock()
	s.appSites.init()
	for _, in := range list {
		if in.Version == live {
			continue
		}
		k := appKey(site, in.Version)
		until, draining := s.appSites.draining[k]
		switch {
		case s.appSites.switching[site] == in.Version || s.appSites.inFlight[k] || (draining && now.Before(until)):
			waiting++
		case in.Desired == apps.DesiredStopped:
			stopped = append(stopped, appReleaseOf(in.Version))
		case s.appSites.previews[k] != nil:
			previews = append(previews, appReleaseOf(in.Version))
		default:
			// Not live and not used: the reconcile loop lets it go
			// within moments.
			waiting++
		}
	}
	s.appSites.mu.Unlock()
	msg := fmt.Sprintf("the app already has %d copies, the most it may, so nothing was changed", len(list))
	if len(stopped) > 0 {
		msg += "; " + versionsAre(stopped, "was", "were") + " stopped by hand"
	}
	if len(previews) > 0 {
		msg += "; " + versionsAre(previews, "is", "are") + " open as a preview"
	}
	switch {
	case waiting == 1:
		msg += "; one copy is still being replaced, try again in a few seconds"
	case waiting > 1:
		msg += fmt.Sprintf("; %d copies are still being replaced, try again in a few seconds", waiting)
	case len(stopped) > 0 || len(previews) > 0:
		msg += fmt.Sprintf("; a stopped version or preview makes room by itself once it has not been used for %d minutes", max(1, int(appPreviewIdle/time.Minute)))
	}
	return errorf(Conflict, "%s", msg)
}

// versionsAre names versions for people: "version a was", "versions a,
// b and c were".
func versionsAre(names []string, one, many string) string {
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) == 1 {
		return "version " + names[0] + " " + one
	}
	return "versions " + strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + " " + many
}

// warnOnce logs msg for a site once per state (a short key); the reconcile
// loop runs every few seconds and would repeat it. An empty state ends
// the last one, so the next problem is logged again.
func (s *Service) warnOnce(site, state, msg string, args ...any) {
	s.appSites.mu.Lock()
	s.appSites.init()
	if s.appSites.warned == nil {
		s.appSites.warned = map[string]string{}
	}
	same := s.appSites.warned[site] == state
	if state == "" {
		delete(s.appSites.warned, site)
	} else {
		s.appSites.warned[site] = state
	}
	s.appSites.mu.Unlock()
	if !same && state != "" {
		slog.Warn(msg, args...)
	}
}
