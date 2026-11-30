package panel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// Reaching a database from outside (#240). The app service publishes the
// database's port on a port of its public range on every address of the
// server, with TLS required, and root's packet filter lets only the
// allowed networks through. The panel chooses the port, makes the
// certificate (databasetls.go) and stores both with the database; every
// run of the database carries them (databaseSpec, apps.Spec.Public).
//
// Changing only the allowed networks keeps the database's container (the
// app service rewrites its filter). Turning it on or off starts the
// database again. MongoDB then wants TLS on its socket too
// (dbengine.Engine.SocketTLS), so its linked apps start again with a new
// URL as well.

// DatabaseCAFile is the name clients are told to keep the authority's
// certificate in (the connection strings name it).
const DatabaseCAFile = "ownpanel-ca.pem"

// DatabaseOutside is how clients elsewhere reach an exposed database.
type DatabaseOutside struct {
	// Host is the panel's domain, else an address of the server ("" when
	// the panel knows neither); Port the port on the server.
	Host string `json:"host"`
	Port int    `json:"port"`
	// URL is the connection string, with the password only when it is
	// shown once; it names the authority's certificate as DatabaseCAFile.
	URL string `json:"url"`
	// Allow are the networks that may connect; empty means everyone.
	Allow []string `json:"allow"`
	// CA is the certificate (PEM) of the authority that signed the
	// database's certificate (and, while it is renewed, of the next one):
	// what clients check it against.
	CA string `json:"ca,omitempty"`
	// CANotice asks people to download CA again (it is being renewed or
	// was replaced); empty otherwise.
	CANotice string `json:"ca_notice,omitempty"`
	// Problem says why it cannot be reached from outside right now (the
	// server no longer offers its port); empty otherwise. The exposure
	// is kept and comes back with the port.
	Problem string `json:"problem,omitempty"`
}

// ExposeRequest turns reaching a database from outside on or off.
type ExposeRequest struct {
	Enabled bool `json:"enabled"`
	// Allow are the networks that may connect (like 203.0.113.0/24 or a
	// single address); empty means everyone.
	Allow []string `json:"allow"`
}

// cleanAllow checks the allowed networks: each a network with its prefix
// length or a single address, at most apps.MaxPublicAllow, no network
// twice. They come back in canonical form.
func cleanAllow(in []string) ([]string, error) {
	var out []string
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		var p netip.Prefix
		if strings.Contains(v, "/") {
			var err error
			if p, err = netip.ParsePrefix(v); err != nil {
				return nil, errorf(Invalid, "%q is not a network (like 203.0.113.0/24 or 2001:db8::/48)", plainText(v, 64))
			}
		} else {
			a, err := netip.ParseAddr(v)
			if err != nil {
				return nil, errorf(Invalid, "%q is not an address or a network (like 203.0.113.7 or 203.0.113.0/24)", plainText(v, 64))
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		if p.Addr().Zone() != "" || p.Addr().Is4In6() {
			return nil, errorf(Invalid, "%q: write IPv4 networks as IPv4, without a zone", plainText(v, 64))
		}
		if p != p.Masked() {
			return nil, errorf(Invalid, "%s is not where its network starts; did you mean %s?", p, p.Masked())
		}
		if s := p.String(); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	// Every IPv4 and every IPv6 address is everyone.
	if slices.Contains(out, "0.0.0.0/0") && slices.Contains(out, "::/0") {
		return nil, nil
	}
	if len(out) > apps.MaxPublicAllow {
		return nil, errorf(Invalid, "at most %d allowed networks", apps.MaxPublicAllow)
	}
	return out, nil
}

// databasePublic is the exposure a database runs with: nil when it is not
// exposed.
func (s *Service) databasePublic(d store.Database) (*apps.Public, error) {
	if d.PublicPort == 0 {
		return nil, nil
	}
	t, err := s.openDatabaseTLS(d.TLS)
	if err != nil {
		return nil, err
	}
	return databasePublicWith(d, t)
}

// databasePublicWith is the exposure of d with the certificate t.
func databasePublicWith(d store.Database, t databaseTLS) (*apps.Public, error) {
	p := &apps.Public{Port: d.PublicPort, Cert: t.Cert, Key: t.Key}
	for _, a := range d.PublicAllow {
		pfx, err := netip.ParsePrefix(a)
		if err != nil {
			return nil, errorf(Internal, "a stored allowed network is damaged")
		}
		p.Allow = append(p.Allow, pfx)
	}
	return p, nil
}

// databaseOutsideHost is the name shown for reaching the server: the
// panel's domain, else its first address.
func (s *Service) databaseOutsideHost() string {
	if names := s.databaseCertNames(); len(names) > 0 {
		return names[0]
	}
	return ""
}

// outsideURL is the connection string for clients elsewhere, with the
// authority's certificate in DatabaseCAFile.
func outsideURL(engine, host string, port int, pw string) string {
	e, _ := dbengine.Get(engine)
	user, db := e.Superuser, e.Database
	h := host
	if h == "" {
		h = "SERVER"
	}
	hp := net.JoinHostPort(h, strconv.Itoa(port))
	var u string
	switch engine {
	case "mongodb":
		u = "mongodb://" + url.UserPassword(user, pw).String() + "@" + hp + "/" + url.PathEscape(db) +
			"?authSource=admin&tls=true&tlsCAFile=" + DatabaseCAFile
	default:
		u = "postgresql://" + url.UserPassword(user, pw).String() + "@" + hp + "/" + url.PathEscape(db) +
			"?sslmode=verify-full&sslrootcert=" + DatabaseCAFile
	}
	if pw == "" {
		u = withoutEmptyPassword(u, user)
	}
	return u
}

// databaseOutside is how clients elsewhere reach d (nil when it is not
// exposed), with pw in the URL when it is shown once. ca nil reads the
// authority.
func (s *Service) databaseOutside(ctx context.Context, d store.Database, pw string, ca *store.DatabaseCA) *DatabaseOutside {
	if d.PublicPort == 0 {
		return nil
	}
	if ca == nil {
		row, _ := s.store.DatabaseCA(ctx)
		ca = &row
	}
	host := s.databaseOutsideHost()
	return &DatabaseOutside{Host: host, Port: d.PublicPort, URL: outsideURL(d.Engine, host, d.PublicPort, pw),
		Allow: append([]string{}, d.PublicAllow...), CA: databaseCABundle(*ca), CANotice: databaseCANoticeFor(*ca, time.Now())}
}

// publicRange is the range of ports the app service exposes databases on,
// as far as it is known.
type publicRange struct {
	first, last int
	// known: the app service said it (otherwise every port counts as
	// offered, so nothing changes while it does not answer).
	known bool
}

// offers tells whether a database can be exposed on port.
func (p publicRange) offers(port int) bool {
	return !p.known || port >= p.first && port <= p.last
}

// publicRangeOf asks the app service for its range when one of dbs is
// exposed.
func publicRangeOf(ctx context.Context, r AppRunner, dbs []store.Database) publicRange {
	if !slices.ContainsFunc(dbs, func(d store.Database) bool { return d.PublicPort != 0 }) {
		return publicRange{}
	}
	qctx, cancel := context.WithTimeout(ctx, buildStatusTimeout)
	defer cancel()
	st, err := r.Status(qctx)
	if err != nil {
		return publicRange{}
	}
	return publicRange{first: st.PublicFirst, last: st.PublicLast, known: true}
}

// errPublicGone: a database is exposed, but the server no longer offers
// its port (it was set up again without public ports).
const errPublicGone = "This server no longer makes databases reachable from outside, so for now only its apps reach this database. " +
	"It is reachable from outside again as before once the server's administrator allows that again when setting up the server."

// choosePublicPort picks the port of a database being exposed: the one it
// has while it is in the range, else the lowest no other database has.
// The caller holds s.dbPorts.
func (s *Service) choosePublicPort(ctx context.Context, d store.Database, first, last int) (int, error) {
	if d.PublicPort >= first && d.PublicPort <= last {
		return d.PublicPort, nil
	}
	all, err := s.store.Databases(ctx)
	if err != nil {
		return 0, storeError(err)
	}
	taken := map[int]bool{}
	for _, o := range all {
		if o.ID != d.ID && o.PublicPort != 0 {
			taken[o.PublicPort] = true
		}
	}
	for p := first; p <= last; p++ {
		if !taken[p] {
			return p, nil
		}
	}
	return 0, errorf(Conflict, "every port for databases reachable from outside (%d-%d) is taken", first, last)
}

// errPublicOff: the server's administrator did not turn exposing on.
const errPublicOff = "this server does not make databases reachable from outside; its administrator turns that on when installing (install.sh --db-public-ports)"

// ExposeDatabase makes a database reachable from outside on a public port
// of the server, with TLS, from the allowed networks (empty: everyone), or
// turns that off. Who may change the database may do it. Changing only the
// networks keeps the database running; turning it on or off starts it
// again (a few seconds), and for MongoDB its linked apps too (they then
// connect with TLS on the socket as well). When one of them does not start
// with the new connection, the change is taken back (the database and the
// apps run as before) and the error names the app.
func (s *Service) ExposeDatabase(ctx context.Context, a Actor, name string, in ExposeRequest) (Database, error) {
	d, err := s.changeableDatabase(ctx, a, name)
	if err != nil {
		return Database{}, err
	}
	allow, err := cleanAllow(in.Allow)
	if err != nil {
		return Database{}, err
	}
	if !in.Enabled && len(allow) > 0 {
		return Database{}, errorf(Invalid, "allowed networks are only for a database reachable from outside")
	}
	if d.State != store.DatabaseReady || d.Image == "" {
		return Database{}, errorf(Conflict, "the database is not ready yet")
	}
	if !in.Enabled && d.PublicPort == 0 {
		return s.Database(ctx, a, d.Name)
	}
	r := s.appRunner()
	if r == nil {
		return Database{}, errorf(Unavailable, "databases are not available on this server")
	}
	ctx = context.WithoutCancel(ctx)
	var first, last int
	if in.Enabled {
		qctx, cancel := context.WithTimeout(ctx, buildStatusTimeout)
		st, err := r.Status(qctx)
		cancel()
		if err != nil {
			return Database{}, appError(err)
		}
		if st.PublicFirst == 0 {
			return Database{}, errorf(Conflict, "%s", errPublicOff)
		}
		first, last = st.PublicFirst, st.PublicLast
	}

	unlock := s.appLock(d.Name)
	if s.siteJobs.running(databaseRestoreJob(d.Name)) {
		unlock()
		return Database{}, errorf(Conflict, "the database is being restored from a backup; change this when that is done")
	}
	if d, err = s.sameDatabase(ctx, d); err != nil {
		unlock()
		return Database{}, err
	}
	pw, err := s.openDatabasePassword(d.Password)
	if err != nil {
		unlock()
		return Database{}, err
	}
	before := store.DatabasePublic{Port: d.PublicPort, Allow: d.PublicAllow, TLS: d.TLS}
	next := store.DatabasePublic{}
	// Whether the authority is replaced below, to say so.
	caBefore, _ := s.store.DatabaseCA(ctx)
	caUnreadable := false
	if caBefore.Cert != "" && s.secrets != nil {
		_, oerr := s.secrets.Open(caBefore.Key, databaseCAPurpose)
		caUnreadable = oerr != nil
	}
	if in.Enabled {
		// Turning it on makes a new authority in place of one that cannot
		// be read: there is no other way out, and no client can be
		// served with the old one anyway.
		t, _, err := s.databaseCertFor(ctx, d, time.Now(), caReplace)
		if err != nil {
			unlock()
			return Database{}, err
		}
		sealed, err := s.sealDatabaseTLS(t)
		if err != nil {
			unlock()
			return Database{}, err
		}
		s.dbPorts.Lock()
		port, err := s.choosePublicPort(ctx, d, first, last)
		if err == nil {
			next = store.DatabasePublic{Port: port, Allow: allow, TLS: sealed}
			if d, err = s.store.UpdateDatabase(ctx, d.Name, store.DatabaseChange{ID: d.ID, Public: &next}); err != nil {
				err = storeError(err)
			}
		}
		s.dbPorts.Unlock()
		if err != nil {
			unlock()
			return Database{}, err
		}
	} else if d, err = s.store.UpdateDatabase(ctx, d.Name, store.DatabaseChange{ID: d.ID, Public: &next}); err != nil {
		unlock()
		return Database{}, storeError(err)
	}
	view, err := s.finishExpose(ctx, a, r, d, pw, before, unlock)
	if err != nil {
		return view, err
	}
	if caAfter, _ := s.store.DatabaseCA(ctx); caUnreadable && caAfter.Cert != caBefore.Cert {
		s.record(ctx, a, "database.ca", d.Name, "a new certificate authority")
		view.Problems = append(view.Problems, "The certificate authority could not be read and was replaced. "+
			"Download it again for every database reachable from outside; connections checked against the old one are refused.")
	}
	return view, nil
}

// finishExpose runs the database with its new exposure (stored already),
// takes the change back when it does not start, and starts the linked
// apps again when their URL changed, taking everything back when one of
// them does not start with it. It releases the database's lock.
func (s *Service) finishExpose(ctx context.Context, a Actor, r AppRunner, d store.Database, pw string, before store.DatabasePublic, unlock func()) (Database, error) {
	was, now := before.Port != 0, d.PublicPort != 0
	if _, err := s.runDatabase(ctx, r, d, pw); err != nil {
		// Back to how it was, and the database runs as before.
		if _, uerr := s.store.UpdateDatabase(ctx, d.Name, store.DatabaseChange{ID: d.ID, Public: &before}); uerr != nil {
			slog.Error("taking back the exposure of a database", "database", d.Name, "err", uerr)
		}
		d.PublicPort, d.PublicAllow, d.TLS = before.Port, before.Allow, before.TLS
		if _, rerr := s.runDatabase(ctx, r, d, pw); rerr != nil {
			slog.Warn("running a database again as before", "database", d.Name, "err", rerr)
		}
		unlock()
		what := "made reachable from outside"
		if !now {
			what = "closed to the outside"
		}
		return Database{}, errorf(KindOf(err), "the database could not be %s, so nothing was changed: %s", what, errorMessage(err))
	}
	unlock()
	var problems []string
	if was != now {
		// Only sites the person sees are named, and only their apps' output
		// is shown.
		seen := s.visibleSiteNames(ctx, a)
		switched, p, failed, ferr := s.restartLinkedApps(ctx, d, seen)
		problems = p
		if ferr != nil {
			// An app that cannot follow would fail on every call to the
			// database (the socket wants what it does not speak): the
			// database runs as before, and so do the apps that switched.
			app, why := "another app", ""
			if seen[failed] {
				app, why = "the app "+failed, " ("+startFailure(errorMessage(ferr))+")"
			}
			restart, uerr := s.undoExpose(ctx, r, d, before, switched)
			if uerr != nil {
				slog.Error("taking back the exposure of a database an app could not follow", "database", d.Name, "err", uerr)
				return Database{}, errorf(KindOf(ferr), "%s could not start with the new connection%s, and the change could not be taken back: %s", app, why, errorMessage(uerr))
			}
			s.record(ctx, a, "database.expose-failed", d.Name, strings.TrimPrefix(app, "the app "))
			what := "closed to the outside"
			if was {
				what = "reachable from outside"
			}
			if len(restart) > 0 {
				names, others := visibleOnly(restart, seen)
				return Database{}, errorf(KindOf(ferr), "%s could not start with the new connection%s, so the database stays %s as before; restart %s: %s not start again with the connection %s had",
					app, why, what, appsList(names, others), pick(len(restart) == 1, "it did", "they did"), pick(len(restart) == 1, "it", "they"))
			}
			return Database{}, errorf(KindOf(ferr), "%s could not start with the new connection%s, so the database stays %s as before and the app keeps running", app, why, what)
		}
	}
	if now {
		detail := fmt.Sprintf("port %d, everyone", d.PublicPort)
		if n := len(d.PublicAllow); n > 0 {
			detail = fmt.Sprintf("port %d, %s", d.PublicPort, strings.Join(d.PublicAllow, " "))
		}
		s.record(ctx, a, "database.expose", d.Name, plainText(detail, 300))
	} else {
		s.record(ctx, a, "database.unexpose", d.Name, "")
	}
	view, err := s.Database(ctx, a, d.Name)
	if err != nil {
		return Database{}, err
	}
	view.Problems = problems
	return view, nil
}

// restartLinkedApps starts the apps linked to d again with the variables
// it gives them now, for engines whose URL changes with the exposure. It
// stops at the first app that does not start with them (it keeps running
// as before): failed names it, err says why, and switched are the apps
// that did start with them. problems are what did not work otherwise.
func (s *Service) restartLinkedApps(ctx context.Context, d store.Database, seen map[string]bool) (switched, problems []string, failed string, err error) {
	if e, _ := dbengine.Get(d.Engine); !e.SocketTLS {
		return nil, nil, "", nil
	}
	dl, err := s.store.DatabaseLinksOf(ctx, d.Name)
	if err != nil {
		return nil, []string{"the linked apps could not be read; restart them"}, "", nil
	}
	for _, l := range dl[d.Name] {
		set, err := s.store.SiteApp(ctx, l.Site)
		if err != nil {
			if seen[l.Site] {
				problems = append(problems, l.Site+": "+errorMessage(storeError(err)))
			} else {
				problems = append(problems, "another app linked to it could not be read; its owner restarts it")
			}
			continue
		}
		if err := s.restartLinkedApp(ctx, d, l.Site, set); err != nil {
			return switched, problems, l.Site, err
		}
		switched = append(switched, l.Site)
	}
	return switched, problems, "", nil
}

// restartLinkedApp starts an app linked to d again with what is stored.
func (s *Service) restartLinkedApp(ctx context.Context, d store.Database, site string, set store.SiteApp) error {
	return s.applyAppSettings(ctx, System, site, set, appChange{force: true, action: "site.database-exposure", detail: d.Name},
		func(have appEnv) (appEnv, error) { return have, nil })
}

// undoExpose puts the exposure of d (as this call stored it) back to
// before, runs it like that, and starts the apps that had switched to its
// new connection again with the old one. err says why the database's
// exposure was not taken back: a restore from a backup runs, or it was
// changed again meanwhile (then the apps are left as they are); restart
// are the apps that did not start again with the old connection.
func (s *Service) undoExpose(ctx context.Context, r AppRunner, d store.Database, before store.DatabasePublic, switched []string) (restart []string, err error) {
	unlock := s.appLock(d.Name)
	cur, err := s.sameDatabase(ctx, d)
	if err != nil {
		unlock()
		return nil, err
	}
	if s.siteJobs.running(databaseRestoreJob(d.Name)) {
		unlock()
		return nil, errorf(Conflict, "the database is being restored from a backup; once that is done, change its exposure again")
	}
	if cur.PublicPort != d.PublicPort || !slices.Equal(cur.PublicAllow, d.PublicAllow) || !bytes.Equal(cur.TLS, d.TLS) {
		unlock()
		return nil, errorf(Conflict, "its exposure was changed again meanwhile and is kept as that change left it")
	}
	if cur, err = s.store.UpdateDatabase(ctx, cur.Name, store.DatabaseChange{ID: cur.ID, Public: &before}); err != nil {
		unlock()
		return nil, storeError(err)
	}
	pw, err := s.openDatabasePassword(cur.Password)
	if err == nil {
		_, err = s.runDatabase(ctx, r, cur, pw)
	}
	unlock()
	if err != nil {
		return nil, err
	}
	for _, site := range switched {
		set, err := s.store.SiteApp(ctx, site)
		if err == nil {
			err = s.restartLinkedApp(ctx, cur, site, set)
		}
		if err != nil {
			slog.Warn("starting an app again with the connection it had", "site", site, "database", d.Name, "err", err)
			restart = append(restart, site)
		}
	}
	return restart, nil
}

// pick is a when yes, else b.
func pick(yes bool, a, b string) string {
	if yes {
		return a
	}
	return b
}

// renewDatabaseCert gives a running exposed database a new certificate
// when its own ends soon, no longer names the server or is not of the
// authority that signs (the reconcile loop calls it), and runs it again
// with that. The new certificate is stored only once the database runs
// with it: until then the next pass tries again.
func (s *Service) renewDatabaseCert(ctx context.Context, r AppRunner, d store.Database) {
	if d.PublicPort == 0 {
		return
	}
	unlock := s.appLock(d.Name)
	defer unlock()
	cur, err := s.sameDatabase(ctx, d)
	if err != nil || cur.PublicPort == 0 || cur.State != store.DatabaseReady || s.siteJobs.running(databaseRestoreJob(d.Name)) {
		return
	}
	t, fresh, err := s.databaseCertFor(ctx, cur, time.Now(), caCreate)
	if err != nil {
		s.warnOnce(d.Name+"#tls", "certificate", "the certificate of an exposed database cannot be renewed", "database", d.Name, "err", err)
		return
	}
	if !fresh {
		s.warnOnce(d.Name+"#tls", "", "")
		return
	}
	if err := s.runExposedWith(ctx, r, cur, t); err != nil {
		s.warnOnce(d.Name+"#tls", "run", "running a database with its new certificate", "database", d.Name, "err", err)
		return
	}
	s.warnOnce(d.Name+"#tls", "", "")
	slog.Info("a database got a new certificate", "database", d.Name)
}

// runExposedWith runs d exposed with the certificate t and then stores t.
// The caller holds the database's lock.
func (s *Service) runExposedWith(ctx context.Context, r AppRunner, d store.Database, t databaseTLS) error {
	pw, err := s.openDatabasePassword(d.Password)
	if err != nil {
		return err
	}
	pub, err := databasePublicWith(d, t)
	if err != nil {
		return err
	}
	sealed, err := s.sealDatabaseTLS(t)
	if err != nil {
		return err
	}
	if _, err := r.Run(ctx, d.Name, d.Version, databaseSpec(d, pw, pub)); err != nil {
		return err
	}
	p := store.DatabasePublic{Port: d.PublicPort, Allow: d.PublicAllow, TLS: sealed}
	if _, err := s.store.UpdateDatabase(ctx, d.Name, store.DatabaseChange{ID: d.ID, Public: &p}); err != nil {
		// It runs with t; the stored one is renewed again next time.
		return storeError(err)
	}
	return nil
}

// DatabaseCA returns the certificate (PEM) of the authority clients check
// exposed databases against. It is public, but only shown with a database
// the actor sees.
func (s *Service) DatabaseCA(ctx context.Context, a Actor, name string) (string, error) {
	if _, err := s.visibleDatabase(ctx, a, name); err != nil {
		return "", err
	}
	ca, err := s.store.DatabaseCA(ctx)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", errorf(NotFound, "no database has been reachable from outside yet")
		}
		return "", storeError(err)
	}
	return databaseCABundle(ca), nil
}
