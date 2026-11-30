package panel

import (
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
	// database's certificate: what clients check it against.
	CA string `json:"ca,omitempty"`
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
// exposed), with pw in the URL when it is shown once. caPEM "" reads the
// authority's certificate.
func (s *Service) databaseOutside(ctx context.Context, d store.Database, pw, caPEM string) *DatabaseOutside {
	if d.PublicPort == 0 {
		return nil
	}
	if caPEM == "" {
		caPEM, _, _ = s.store.DatabaseCA(ctx)
	}
	host := s.databaseOutsideHost()
	return &DatabaseOutside{Host: host, Port: d.PublicPort, URL: outsideURL(d.Engine, host, d.PublicPort, pw),
		Allow: append([]string{}, d.PublicAllow...), CA: caPEM}
}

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
// connect with TLS on the socket as well). Apps that could not be started
// again are named in Problems.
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
	if in.Enabled {
		t, _, err := s.databaseCertFor(ctx, d, time.Now())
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
	return s.finishExpose(ctx, a, r, d, pw, before, unlock)
}

// finishExpose runs the database with its new exposure (stored already),
// takes the change back when it does not start, and starts the linked
// apps again when their URL changed. It releases the database's lock.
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
	if now {
		detail := fmt.Sprintf("port %d, everyone", d.PublicPort)
		if n := len(d.PublicAllow); n > 0 {
			detail = fmt.Sprintf("port %d, %s", d.PublicPort, strings.Join(d.PublicAllow, " "))
		}
		s.record(ctx, a, "database.expose", d.Name, plainText(detail, 300))
	} else {
		s.record(ctx, a, "database.unexpose", d.Name, "")
	}
	var problems []string
	if was != now {
		problems = s.restartLinkedApps(ctx, d)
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
// returns what did not work.
func (s *Service) restartLinkedApps(ctx context.Context, d store.Database) []string {
	if e, _ := dbengine.Get(d.Engine); !e.SocketTLS {
		return nil
	}
	dl, err := s.store.DatabaseLinksOf(ctx, d.Name)
	if err != nil {
		return []string{"the linked apps could not be read; restart them"}
	}
	var problems []string
	for _, l := range dl[d.Name] {
		set, err := s.store.SiteApp(ctx, l.Site)
		if err != nil {
			problems = append(problems, l.Site+": "+errorMessage(storeError(err)))
			continue
		}
		if err := s.applyAppSettings(ctx, System, l.Site, set, appChange{force: true, action: "site.database-exposure", detail: d.Name},
			func(have appEnv) (appEnv, error) { return have, nil }); err != nil {
			problems = append(problems, l.Site+" did not start again with the new connection: "+errorMessage(err))
		}
	}
	return problems
}

// renewDatabaseCert gives a running exposed database a new certificate
// when its own ends soon or no longer names the server (the reconcile
// loop calls it), and runs it again with that.
func (s *Service) renewDatabaseCert(ctx context.Context, r AppRunner, d store.Database) {
	if d.PublicPort == 0 {
		return
	}
	unlock := s.appLock(d.Name)
	defer unlock()
	cur, err := s.sameDatabase(ctx, d)
	if err != nil || cur.PublicPort == 0 || s.siteJobs.running(databaseRestoreJob(d.Name)) {
		return
	}
	t, fresh, err := s.databaseCertFor(ctx, cur, time.Now())
	if err != nil {
		s.warnOnce(d.Name+"#tls", "certificate", "the certificate of an exposed database cannot be renewed", "database", d.Name, "err", err)
		return
	}
	if !fresh {
		return
	}
	sealed, err := s.sealDatabaseTLS(t)
	if err != nil {
		return
	}
	pub := store.DatabasePublic{Port: cur.PublicPort, Allow: cur.PublicAllow, TLS: sealed}
	nd, err := s.store.UpdateDatabase(ctx, cur.Name, store.DatabaseChange{ID: cur.ID, Public: &pub})
	if err != nil {
		slog.Warn("storing the new certificate of a database", "database", d.Name, "err", err)
		return
	}
	pw, err := s.openDatabasePassword(nd.Password)
	if err != nil {
		return
	}
	spec, err := s.databasePublic(nd)
	if err != nil {
		return
	}
	if _, err := r.Run(ctx, nd.Name, nd.Version, databaseSpec(nd, pw, spec)); err != nil {
		slog.Warn("running a database with its new certificate", "database", d.Name, "err", err)
		return
	}
	s.warnOnce(d.Name+"#tls", "", "")
	slog.Info("a database got a new certificate", "database", d.Name)
}

// DatabaseCA returns the certificate (PEM) of the authority clients check
// exposed databases against. It is public, but only shown with a database
// the actor sees.
func (s *Service) DatabaseCA(ctx context.Context, a Actor, name string) (string, error) {
	if _, err := s.visibleDatabase(ctx, a, name); err != nil {
		return "", err
	}
	cert, _, err := s.store.DatabaseCA(ctx)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", errorf(NotFound, "no database has been reachable from outside yet")
		}
		return "", storeError(err)
	}
	return cert, nil
}
