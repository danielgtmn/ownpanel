// Package dav serves calendars (CalDAV, RFC 4791) and contacts (CardDAV,
// RFC 6352) of mailboxes, with sync (RFC 6578), at https://<mail host>/dav/
// (wiki/Groupware-Architecture.md, G4a). Caddy passes /dav/… and
// /.well-known/caldav|carddav to the mail service's web socket (package
// web), which hands them to this handler.
//
// The tree:
//
//	/dav/                                        root (discovery starts here)
//	/dav/principals/<address>/                   the mailbox as a principal
//	/dav/calendars/<address>/                    calendar home
//	/dav/calendars/<address>/<calendar>/<object> calendars and their objects
//	/dav/addressbooks/<address>/                 address book home
//	/dav/addressbooks/<address>/<book>/<object>  address books and contacts
//	/dav/addressbooks/<address>/directory/       the organisation's directory (read only)
//	/dav/calendars/<address>/shared~<share id>/  a calendar shared with the mailbox (G4b)
//	/dav/calendars/<address>/shared~<storage id>~<name>/
//	                                             a calendar of a shared mailbox it holds rights on
//
// (address books alike). Homes are only ever the signed-in mailbox's own:
// collections of others appear inside them under a view name, while
// their data, quota, ETags and sync tokens stay the owner's.
//
// Security rules:
//
//   - Every request but OPTIONS signs in with HTTP Basic over the TLS hop
//     Caddy terminates: the mailbox's address and its main password
//     (unless the mailbox allows mail programs app passwords only) or an
//     app password, through the same signin.Checker as IMAP and SMTP, so
//     its throttle (per address and network) and cache apply.
//   - Requests are counted per mailbox (RateLimit per RateWindow).
//   - Which homes and collections a mailbox sees is decided by an
//     Authorizer on every request; resources it may not see answer 404.
//   - Request bodies are untrusted: sizes, XML depth and element counts
//     are bounded, objects are parsed and checked before they are stored.
//
// The XML of the protocols is read and written here (encoding/xml);
// iCalendar and vCard data is parsed by package davobj.
package dav

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/deliver"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/sched"
	"github.com/danielgtmn/ownpanel/internal/mail/signin"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
	"github.com/danielgtmn/ownpanel/internal/mail/submission"
	"github.com/danielgtmn/ownpanel/internal/mail/web"
)

// Limits.
const (
	// RateLimit requests per mailbox per RateWindow.
	RateLimit  = 3000
	RateWindow = 5 * time.Minute
	// PostLimit free/busy questions (POST to the outbox) per mailbox per
	// RateWindow: each one may read the calendars of 100 people.
	PostLimit = 60
	// maxRateEntries bounds the table of request counts.
	maxRateEntries = 100_000
	pruneEvery     = time.Hour
)

// Prefix is where the tree starts.
const Prefix = "/dav/"

// Backend is what the handler needs of the mail service (*server.Server).
type Backend interface {
	Directory() *directory.Directory
	Store() *storage.Store
	SignIn() *signin.Checker
	// Sender sends scheduling messages (G5a); nil sends none.
	Sender() *submission.Pipeline
}

// Options configure a Handler.
type Options struct {
	Backend Backend
	// Authorizer decides who sees what; nil means Shares.
	Authorizer Authorizer
	Logger     *slog.Logger
	// QueryBudget is the time one calendar query may spend expanding
	// recurrences; 0 means davobj.DefaultQueryBudget.
	QueryBudget time.Duration
	// Now is the clock (tests); nil means time.Now.
	Now func() time.Time
}

// Handler serves /dav/… and /.well-known/caldav|carddav.
type Handler struct {
	opts Options
	log  *slog.Logger

	rmu   sync.Mutex
	rates map[string]*rateWindow
	// posts count free/busy questions per mailbox (PostLimit).
	posts map[string]*rateWindow

	// lastExpansions is how many recurrences the last calendar query
	// expanded (tests).
	lastExpansions atomic.Int64

	dirMu    sync.Mutex
	dirFor   *directory.Directory
	dirCache map[string]*dirBook

	// changes are the recent changes that sent mail, per owner (storage
	// id) and event UID (G5a).
	cmu     sync.Mutex
	changes map[string]map[string][]time.Time

	// jobs runs scheduling jobs between mailboxes (G5b); wake wakes the
	// worker after a commit that added jobs.
	jobs *sched.Runner
	wake chan struct{}
}

type rateWindow struct {
	start time.Time
	n     int
}

// New returns the handler.
func New(opts Options) *Handler {
	if opts.Authorizer == nil {
		opts.Authorizer = Shares{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	h := &Handler{opts: opts, log: opts.Logger, rates: map[string]*rateWindow{}, dirCache: map[string]*dirBook{},
		changes: map[string]map[string][]time.Time{}, posts: map[string]*rateWindow{}, wake: make(chan struct{}, 1)}
	h.jobs = &sched.Runner{Store: opts.Backend.Store(), Directory: opts.Backend.Directory, Now: opts.Now, Log: opts.Logger}
	if b, ok := opts.Backend.(interface{ Deliverer() *deliver.Deliverer }); ok && b.Deliverer() != nil {
		h.jobs.Notify = notifier(b.Deliverer(), opts.Backend.Directory)
	}
	return h
}

// notifier delivers the server's notification mails locally: through the
// person's filters, from the null sender (no bounce, no out-of-office
// reply), counted against no sending limit.
func notifier(d *deliver.Deliverer, dir func() *directory.Directory) func(context.Context, *config.Mailbox, []byte) error {
	return func(ctx context.Context, to *config.Mailbox, msg []byte) error {
		m := &deliver.Message{Dir: dir(), Open: func() (io.Reader, error) { return bytes.NewReader(msg), nil }, Size: int64(len(msg))}
		return d.Deliver(ctx, m, deliver.Recipient{Mailbox: to, Rcpt: to.Address})
	}
}

// jobPoll is how often the worker looks for scheduling jobs that became
// due without a wake-up (backoff, refresh delays).
const jobPoll = 10 * time.Second

// Run runs the scheduling worker and prunes old deletions, jobs and
// request counts now and then until ctx ends.
func (h *Handler) Run(ctx context.Context) {
	h.opts.Backend.Store().SetSchedJobHook(h.wakeJobs)
	go h.runJobs(ctx)
	t := time.NewTicker(pruneEvery)
	defer t.Stop()
	for {
		h.Prune(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Prune forgets deletions older than storage.DAVDeletionRetention and
// expired request counts.
func (h *Handler) Prune(ctx context.Context) {
	if err := h.opts.Backend.Store().PruneDAVDeletions(ctx); err != nil && ctx.Err() == nil {
		h.log.Error("mail: prune calendar and contact deletions", "err", err)
	}
	now := h.opts.Now()
	h.rmu.Lock()
	for k, w := range h.rates {
		if now.Sub(w.start) >= RateWindow {
			delete(h.rates, k)
		}
	}
	for k, w := range h.posts {
		if now.Sub(w.start) >= RateWindow {
			delete(h.posts, k)
		}
	}
	h.rmu.Unlock()
	h.pruneChanges()
	if err := h.opts.Backend.Store().PruneSchedJobs(ctx); err != nil && ctx.Err() == nil {
		h.log.Error("mail: prune calendar scheduling jobs", "err", err)
	}
	if err := h.opts.Backend.Store().PruneDAVInboxes(ctx); err != nil && ctx.Err() == nil {
		h.log.Error("mail: prune calendar notices", "err", err)
	}
}

func (h *Handler) wakeJobs() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// runJobs is the scheduling worker: it runs every job that may run, then
// waits for a wake-up after a commit or the next poll.
func (h *Handler) runJobs(ctx context.Context) {
	t := time.NewTicker(jobPoll)
	defer t.Stop()
	for {
		h.drainJobs(ctx)
		select {
		case <-ctx.Done():
			return
		case <-h.wake:
		case <-t.C:
		}
	}
}

// drainJobs runs jobs until none may run now.
func (h *Handler) drainJobs(ctx context.Context) {
	for ctx.Err() == nil {
		ok, err := h.jobs.RunOnce(ctx)
		if err != nil {
			if ctx.Err() == nil {
				h.log.Error("mail: calendar scheduling jobs", "err", err)
			}
			return
		}
		if !ok {
			return
		}
	}
}

// allow counts a request of a mailbox; false when over RateLimit.
func (h *Handler) allow(storageID string) bool {
	return h.count(h.rates, storageID, RateLimit)
}

// allowPost counts a free/busy question of a mailbox; false when over
// PostLimit.
func (h *Handler) allowPost(storageID string) bool {
	return h.count(h.posts, storageID, PostLimit)
}

func (h *Handler) count(rates map[string]*rateWindow, storageID string, limit int) bool {
	now := h.opts.Now()
	h.rmu.Lock()
	defer h.rmu.Unlock()
	w := rates[storageID]
	if w == nil || now.Sub(w.start) >= RateWindow {
		if w == nil && len(rates) >= maxRateEntries {
			return false
		}
		w = &rateWindow{start: now}
		rates[storageID] = w
	}
	if w.n >= limit {
		return false
	}
	w.n++
	return true
}

// davHeader lists what the server supports. Class 2 (locking) is not
// offered. calendar-auto-schedule (RFC 6638): the server sends
// invitations and replies itself (G5a).
const davHeader = "1, 3, access-control, calendar-access, calendar-auto-schedule, addressbook, extended-mkcol"

const allowHeader = "OPTIONS, GET, HEAD, POST, PUT, DELETE, PROPFIND, PROPPATCH, REPORT, MKCOL, MKCALENDAR"

// request is one authenticated request.
type request struct {
	ctx  context.Context
	dir  *directory.Directory
	st   *storage.Store
	user *config.Mailbox
	ip   string // the client's address, for the Received field of mail sent
	// release frees what the request holds until its change is stored (the
	// booking lock of a resource, G5b-2).
	release []func()
}

// releaseAll frees what the request holds.
func (rq *request) releaseAll() {
	for _, f := range rq.release {
		f()
	}
	rq.release = nil
}

// ServeHTTP authenticates and dispatches.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("DAV", davHeader)
	dir := h.opts.Backend.Directory()
	host := dir.Hostname()
	if host == "" || !strings.EqualFold(hostOnly(r.Host), host) {
		http.NotFound(w, r)
		return
	}
	if r.URL.Path == "/.well-known/caldav" || r.URL.Path == "/.well-known/carddav" {
		switch r.Method {
		case http.MethodGet, http.MethodHead, "PROPFIND", http.MethodOptions:
			hd.Set("Location", Prefix)
			w.WriteHeader(http.StatusMovedPermanently)
		default:
			hd.Set("Allow", "OPTIONS, GET, HEAD, PROPFIND")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return
	}
	if r.Method == http.MethodOptions {
		hd.Set("Allow", allowHeader)
		w.WriteHeader(http.StatusOK)
		return
	}
	user, ok := h.authenticate(w, r, dir)
	if !ok {
		return
	}
	if !h.allow(user.StorageID) {
		hd.Set("Retry-After", strconv.Itoa(int(RateWindow/time.Second)))
		http.Error(w, "Too many requests. Wait a few minutes.", http.StatusTooManyRequests)
		return
	}
	rq := &request{ctx: r.Context(), dir: dir, st: h.opts.Backend.Store(), user: user}
	if ip, ok := web.ClientIP(r); ok {
		rq.ip = ip.String()
	}
	if err := rq.st.EnsureDefaultDAVCollections(rq.ctx, user.StorageID); err != nil {
		h.fail(w, err)
		return
	}
	res, err := h.resolve(rq, r.URL.Path)
	if err != nil {
		h.fail(w, err)
		return
	}
	switch r.Method {
	case "PROPFIND":
		h.propfind(w, r, rq, res)
	case "PROPPATCH":
		h.proppatch(w, r, rq, res)
	case "REPORT":
		h.report(w, r, rq, res)
	case http.MethodGet, http.MethodHead:
		h.get(w, r, rq, res)
	case http.MethodPut:
		h.put(w, r, rq, res)
	case http.MethodPost:
		h.post(w, r, rq, res)
	case http.MethodDelete:
		h.delete(w, r, rq, res)
	case "MKCALENDAR", "MKCOL":
		h.mkcol(w, r, rq, res)
	default:
		hd.Set("Allow", allowHeader)
		http.Error(w, "This method is not supported here.", http.StatusMethodNotAllowed)
	}
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		hostport = h
	}
	return strings.TrimSuffix(hostport, ".")
}

// authenticate checks HTTP Basic credentials; on failure it has answered.
func (h *Handler) authenticate(w http.ResponseWriter, r *http.Request, dir *directory.Directory) (*config.Mailbox, bool) {
	challenge := func() {
		w.Header().Set("WWW-Authenticate", `Basic realm="Calendars and contacts", charset="UTF-8"`)
		http.Error(w, "Sign in with your e-mail address and password.", http.StatusUnauthorized)
	}
	user, pass, ok := basicAuth(r)
	if !ok {
		challenge()
		return nil, false
	}
	ip, _ := web.ClientIP(r) // unknown clients share one bucket
	g, err := h.opts.Backend.SignIn().Check(dir, ip, user, pass)
	switch {
	case errors.Is(err, signin.ErrThrottled):
		w.Header().Set("Retry-After", strconv.Itoa(int(signin.Window/time.Second)))
		http.Error(w, "Too many failed sign-ins. Try again in 15 minutes.", http.StatusTooManyRequests)
		return nil, false
	case err != nil:
		challenge()
		return nil, false
	}
	m, ok := dir.MailboxByStorageID(g.StorageID)
	if !ok {
		challenge()
		return nil, false
	}
	return m, true
}

// basicAuth reads HTTP Basic credentials, bounded in size.
func basicAuth(r *http.Request) (user, pass string, ok bool) {
	v := r.Header.Get("Authorization")
	const prefix = "Basic "
	if len(v) < len(prefix) || !strings.EqualFold(v[:len(prefix)], prefix) || len(v) > 4096 {
		return "", "", false
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v[len(prefix):]))
	if err != nil {
		return "", "", false
	}
	user, pass, ok = strings.Cut(string(b), ":")
	return user, pass, ok && user != ""
}

// ---- resources ----

type resType int

const (
	resNone resType = iota
	resRoot
	resPrincipal
	resHome
	resCollection
	resObject
)

// resource is what a path names. For a collection or object that does not
// exist (yet), typ is set and exists is false. path and cpath are the
// signed-in mailbox's URLs (its view); owner is whose storage holds the
// data.
type resource struct {
	typ   resType
	path  string
	cpath string // the collection's URL, for collections and objects
	owner *config.Mailbox
	kind  string // davobj.Calendar or davobj.AddressBook (homes and below)
	privs Privileges
	coll  *storage.DAVCollection
	view  *View    // the collection as the signed-in mailbox sees it
	dir   *dirBook // the directory address book
	name  string   // collection view name for resCollection, object name for resObject
	obj   *storage.DAVObject
	card  *dirCard // an object of the directory
	// box is set for the scheduling inbox or outbox (boxInbox, boxOutbox),
	// collections without a storage collection.
	box    string
	exists bool
}

// own tells whether the collection (of a collection or object resource)
// is the signed-in mailbox's own, or the directory.
func (res *resource) own() bool { return res.view == nil || res.view.Own() }

// setView makes res the existing collection v.
func (res *resource) setView(v *View) {
	res.view, res.owner, res.coll, res.privs, res.exists = v, v.Owner, &v.Coll, v.Privs, true
}

// directoryName is the reserved name of the directory address book.
const directoryName = "directory"

func homeSegment(kind string) string {
	if kind == davobj.Calendar {
		return "calendars"
	}
	return "addressbooks"
}

func principalPath(m *config.Mailbox) string {
	return Prefix + "principals/" + url.PathEscape(m.Address) + "/"
}

func homePath(m *config.Mailbox, kind string) string {
	return Prefix + homeSegment(kind) + "/" + url.PathEscape(m.Address) + "/"
}

func collectionPath(m *config.Mailbox, kind, name string) string {
	return homePath(m, kind) + url.PathEscape(name) + "/"
}

// resolve finds what a path names. Unknown paths and resources the user
// may not see give resNone.
func (h *Handler) resolve(rq *request, p string) (*resource, error) {
	none := &resource{typ: resNone, path: p}
	if p != "/dav" && !strings.HasPrefix(p, Prefix) {
		return none, nil
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(p, "/dav"), "/")
	trailing := strings.HasSuffix(trimmed, "/")
	trimmed = strings.TrimSuffix(trimmed, "/")
	var segs []string
	if trimmed != "" {
		segs = strings.Split(trimmed, "/")
	}
	for _, s := range segs {
		if s == "" || s == "." || s == ".." {
			return none, nil
		}
	}
	if len(segs) == 0 {
		return &resource{typ: resRoot, path: Prefix, privs: PrivRead, exists: true}, nil
	}
	if len(segs) == 1 && segs[0] == "principals" {
		// The principal collection, where principal-property-search goes.
		return &resource{typ: resRoot, path: Prefix + "principals/", privs: PrivRead, exists: true}, nil
	}
	if len(segs) < 2 {
		return none, nil
	}
	if directory.Normalize(segs[1]) != rq.user.Address {
		// Homes are only ever one's own; collections of others appear
		// inside them.
		return none, nil
	}
	user := rq.user
	switch segs[0] {
	case "principals":
		if len(segs) != 2 {
			return none, nil
		}
		return &resource{typ: resPrincipal, path: principalPath(user), owner: user, privs: PrivRead, exists: true}, nil
	case "calendars", "addressbooks":
	default:
		return none, nil
	}
	kind := davobj.Calendar
	if segs[0] == "addressbooks" {
		kind = davobj.AddressBook
	}
	if len(segs) == 2 {
		return &resource{typ: resHome, path: homePath(user, kind), owner: user, kind: kind, privs: PrivAll, exists: true}, nil
	}
	if len(segs) > 4 {
		return none, nil
	}
	collName := segs[2]
	cpath := collectionPath(user, kind, collName)
	res := &resource{typ: resCollection, owner: user, kind: kind, name: collName, path: cpath, cpath: cpath}
	switch {
	case kind == davobj.Calendar && collName == boxOutbox:
		if len(segs) != 3 {
			return none, nil
		}
		res.box, res.privs, res.exists = collName, PrivRead, true
		return res, nil
	case kind == davobj.Calendar && collName == boxInbox:
		// The scheduling inbox holds notices (G5b-1b): read and delete.
		c, err := rq.st.EnsureDAVInbox(rq.ctx, user.StorageID)
		if err != nil {
			return nil, err
		}
		res.box, res.privs, res.exists, res.coll = collName, PrivRead|PrivUnbind, true, &c
	case kind == davobj.AddressBook && collName == directoryName:
		res.dir = h.directoryBook(rq.dir, rq.user)
		res.privs, res.exists = PrivRead, true
	default:
		v, ok, err := h.opts.Authorizer.Collection(rq.ctx, rq.st, rq.dir, user, kind, collName)
		if err != nil {
			return nil, err
		}
		if !ok {
			if len(segs) == 4 {
				return none, nil
			}
			// A new collection may be created here.
			res.privs = PrivAll
			return res, nil
		}
		res.setView(&v)
	}
	if len(segs) == 3 {
		return res, nil
	}
	if trailing {
		return none, nil
	}
	res.typ, res.name, res.exists = resObject, segs[3], false
	res.path = cpath + url.PathEscape(segs[3])
	if res.dir != nil {
		if card := res.dir.byName[res.name]; card != nil {
			res.card, res.exists = card, true
		}
		return res, nil
	}
	if !storage.ValidDAVName(res.name) {
		return none, nil
	}
	o, err := rq.st.DAVObject(rq.ctx, *res.coll, res.name)
	switch {
	case errors.Is(err, storage.ErrNoObject):
	case err != nil:
		return nil, err
	default:
		res.obj, res.exists = &o, true
	}
	return res, nil
}

// resolveHref resolves an href of a REPORT (a path or a URL of this host).
func (h *Handler) resolveHref(rq *request, raw string) (*resource, string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil {
		return &resource{typ: resNone}, raw, nil
	}
	res, err := h.resolve(rq, u.Path)
	return res, raw, err
}

// fail answers 500; the error goes to the log.
func (h *Handler) fail(w http.ResponseWriter, err error) {
	h.log.Error("mail: calendar or contacts request failed", "err", err)
	http.Error(w, "Something went wrong on the server. Try again in a moment.", http.StatusInternalServerError)
}
