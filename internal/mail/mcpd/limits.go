package mcpd

import (
	"sync"
	"time"
)

// Limits of the endpoint (wiki/Groupware-Architecture.md, G7 "Limits").
const (
	// CredentialLimit requests per app password and MailboxLimit per
	// mailbox in Window.
	CredentialLimit = 600
	MailboxLimit    = 1200
	Window          = 5 * time.Minute
	// Concurrent requests per mailbox.
	Concurrent = 4
	// maxEntries bounds each table; a new key beyond it is refused until
	// old windows expire (fail closed, as signin does).
	maxEntries = 100_000
)

type window struct {
	start time.Time
	n     int
}

// limiter counts requests in fixed windows and requests in flight.
type limiter struct {
	now func() time.Time
	max int

	mu       sync.Mutex
	counts   map[string]*window // "c:" credential, "m:" mailbox
	inFlight map[string]int     // by mailbox
	swept    time.Time
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, max: maxEntries, counts: map[string]*window{}, inFlight: map[string]int{}}
}

// acquire counts a request of credential for mailbox and takes one of the
// mailbox's slots. ok false: over a limit; retry is when to try again.
// release must be called once the request is done (only when ok).
func (l *limiter) acquire(credential, mailbox string) (release func(), retry time.Duration, ok bool) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweepLocked(now)
	ck, mk := "c:"+credential, "m:"+mailbox
	for _, k := range []struct {
		key   string
		limit int
	}{{ck, CredentialLimit}, {mk, MailboxLimit}} {
		w := l.counts[k.key]
		if w != nil && now.Sub(w.start) < Window && w.n >= k.limit {
			return nil, w.start.Add(Window).Sub(now), false
		}
		if w == nil && len(l.counts) >= l.max {
			return nil, Window, false
		}
	}
	if l.inFlight[mailbox] >= Concurrent {
		return nil, time.Second, false
	}
	for _, k := range []string{ck, mk} {
		w := l.counts[k]
		if w == nil || now.Sub(w.start) >= Window {
			w = &window{start: now}
			l.counts[k] = w
		}
		w.n++
	}
	l.inFlight[mailbox]++
	done := false
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if done {
			return
		}
		done = true
		if l.inFlight[mailbox]--; l.inFlight[mailbox] <= 0 {
			delete(l.inFlight, mailbox)
		}
	}, 0, true
}

// sweepLocked drops expired windows, at most once a minute.
func (l *limiter) sweepLocked(now time.Time) {
	if now.Sub(l.swept) < time.Minute {
		return
	}
	l.swept = now
	for k, w := range l.counts {
		if now.Sub(w.start) >= Window {
			delete(l.counts, k)
		}
	}
}
