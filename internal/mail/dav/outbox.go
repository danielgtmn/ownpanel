package dav

import (
	"encoding/xml"
	"errors"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/sched"
)

// The scheduling inbox and outbox of a calendar home (RFC 6638 section
// 2.1, 2.2). The outbox answers free/busy questions (POST); the inbox stays
// empty in G5a: invitations from outside stay mails, and scheduling
// between mailboxes by the inbox comes with G5b. Their names cannot be
// those of calendars (MKCALENDAR refuses a leading "~").
const (
	boxInbox  = "~inbox"
	boxOutbox = "~outbox"
	// boxToken is the sync token of the (empty) inbox.
	boxToken = "urn:ownpanel:sync:inbox"
)

// boxResource is the inbox or outbox of the signed-in mailbox.
func boxResource(rq *request, name string) *resource {
	p := collectionPath(rq.user, davobj.Calendar, name)
	return &resource{typ: resCollection, path: p, cpath: p, owner: rq.user, kind: davobj.Calendar, name: name, box: name, privs: PrivRead, exists: true}
}

// boxProp returns a property of the inbox or outbox.
func (pc *propCtx) boxProp(res *resource, name xml.Name) (string, int, error) {
	rq := pc.rq
	switch {
	case name == pResourceType && res.box == boxInbox:
		return elem(dn("collection"), "") + elem(cn("schedule-inbox"), ""), http.StatusOK, nil
	case name == pResourceType:
		return elem(dn("collection"), "") + elem(cn("schedule-outbox"), ""), http.StatusOK, nil
	case name == pDisplayName && res.box == boxInbox:
		return "Inbox", http.StatusOK, nil
	case name == pDisplayName:
		return "Outbox", http.StatusOK, nil
	case name == pOwner:
		return href(principalPath(rq.user)), http.StatusOK, nil
	case name == pSyncToken && res.box == boxInbox, name == pGetCTag && res.box == boxInbox:
		return escText(boxToken), http.StatusOK, nil
	case name == pSupportedReportSet && res.box == boxInbox:
		return reportSet(dn("sync-collection")), http.StatusOK, nil
	case name == pSupportedReportSet:
		return "", http.StatusOK, nil
	case name == pScheduleDefault && res.box == boxInbox:
		return href(collectionPath(rq.user, davobj.Calendar, defaultCalendarName(pc))), http.StatusOK, nil
	}
	return "", http.StatusNotFound, nil
}

// defaultCalendarName is the mailbox's calendar new events go to: the
// default one, else its first.
func defaultCalendarName(pc *propCtx) string {
	colls, err := pc.rq.st.DAVCollections(pc.rq.ctx, pc.rq.user.StorageID, davobj.Calendar)
	if err != nil || len(colls) == 0 {
		return "calendar"
	}
	for _, c := range colls {
		if c.Name == "calendar" {
			return c.Name
		}
	}
	return colls[0].Name
}

// boxPrivileges are the privileges of the inbox and outbox (RFC 6638
// section 6).
func boxPrivileges(res *resource) string {
	priv := func(name string) string { return elem(dn("privilege"), elem(cn(name), "")) }
	b := elem(dn("privilege"), elem(dn("read"), "")) + elem(dn("privilege"), elem(dn("read-current-user-privilege-set"), ""))
	if res.box == boxInbox {
		return b + priv("schedule-deliver")
	}
	return b + priv("schedule-send") + priv("schedule-send-invite") + priv("schedule-send-reply") + priv("schedule-send-freebusy")
}

// post answers POST to the outbox: a free/busy question (RFC 6638 section
// 5), a VFREEBUSY with METHOD:REQUEST. The organiser must be one of the
// mailbox's own addresses (originator-allowed); at most
// MaxFreeBusyRecipients recipients; each one inside the organisation that
// shows when they are busy gets an answer with busy times, others 3.7 or
// 3.8.
func (h *Handler) post(w http.ResponseWriter, r *http.Request, rq *request, res *resource) {
	if res.typ == resNone || !res.exists {
		http.NotFound(w, r)
		return
	}
	if res.box != boxOutbox {
		w.Header().Set("Allow", allowHeader)
		http.Error(w, "Only the scheduling outbox takes POST.", http.StatusMethodNotAllowed)
		return
	}
	if !h.allowPost(rq.user.StorageID) {
		w.Header().Set("Retry-After", strconv.Itoa(int(RateWindow/time.Second)))
		http.Error(w, "Too many questions for busy times. Wait a few minutes.", http.StatusTooManyRequests)
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != davobj.CalendarType {
		writeError(w, http.StatusUnsupportedMediaType, cn("supported-calendar-data"), "")
		return
	}
	data, tooLarge, ok := readObject(w, r)
	if !ok {
		return
	}
	if tooLarge {
		writeError(w, http.StatusRequestEntityTooLarge, cn(davobj.MaxResourceSize), "")
		return
	}
	cal, err := davobj.DecodeCalendar(data)
	if err != nil || !strings.EqualFold(strings.TrimSpace(propOf(cal.Component, ical.PropMethod)), sched.MethodRequest) {
		writeError(w, http.StatusBadRequest, cn("valid-scheduling-message"), "")
		return
	}
	var fb *ical.Component
	for _, c := range cal.Children {
		if c.Name == ical.CompFreeBusy {
			if fb != nil {
				fb = nil
				break
			}
			fb = c
		} else if c.Name != ical.CompTimezone {
			fb = nil
			break
		}
	}
	if fb == nil {
		// Invitations are sent by storing events (implicit scheduling);
		// the outbox only answers free/busy questions.
		writeError(w, http.StatusForbidden, cn("valid-scheduling-message"), "")
		return
	}
	orgProp := fb.Props.Get(ical.PropOrganizer)
	if orgProp == nil || !slices.Contains(sched.Addresses(rq.dir, rq.user), sched.Address(orgProp.Value)) {
		writeError(w, http.StatusForbidden, cn("originator-allowed"), "")
		return
	}
	start, err1 := utcTime(propOf(fb, ical.PropDateTimeStart))
	end, err2 := utcTime(propOf(fb, ical.PropDateTimeEnd))
	if err1 != nil || err2 != nil || !end.After(start) {
		writeError(w, http.StatusBadRequest, cn("valid-scheduling-message"), "")
		return
	}
	start, end = sched.ClampRange(start, end)
	recips := fb.Props.Values(ical.PropAttendee)
	if len(recips) == 0 {
		writeError(w, http.StatusBadRequest, cn("valid-scheduling-message"), "")
		return
	}
	if len(recips) > sched.MaxFreeBusyRecipients {
		writeError(w, http.StatusForbidden, cn("recipient-limit"), "")
		return
	}
	uid := strings.TrimSpace(propOf(fb, ical.PropUID))
	if !davobj.ValidUID(uid) {
		uid = ""
	}
	now := h.opts.Now()
	budget := sched.NewBudget()
	// Busy times once per mailbox, each address answered once.
	busy := map[string][]davobj.Period{}
	seen := map[string]bool{}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n" + `<c:schedule-response xmlns:d="DAV:" xmlns:c="` + nsCal + `">`)
	for i := range recips {
		if rq.ctx.Err() != nil {
			return
		}
		rp := &recips[i]
		addr := sched.Address(rp.Value)
		key := addr
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(rp.Value))
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		t, err := sched.ResolveFreeBusy(rq.ctx, rq.st, rq.dir, rq.user, addr)
		if err != nil {
			h.fail(w, err)
			return
		}
		inner := elem(cn("recipient"), href(rp.Value))
		if t.Mailbox == nil {
			why := "Invalid calendar user"
			if t.Status == sched.StatusNoAuthority {
				why = "No authority"
			}
			inner += elem(cn("request-status"), escText(t.Status+";"+why))
		} else {
			periods, done := busy[t.Mailbox.StorageID]
			if !done {
				periods, err = sched.Busy(rq.ctx, rq.st, rq.dir, t.Mailbox, start, end, budget)
				if errors.Is(err, sched.ErrBudget) {
					periods, err = nil, nil
				} else if err == nil && periods == nil {
					periods = []davobj.Period{}
				}
				if err != nil {
					h.fail(w, err)
					return
				}
				busy[t.Mailbox.StorageID] = periods
			}
			if periods == nil {
				// The request needed more work than it may: no answer
				// rather than an incomplete one.
				inner += elem(cn("request-status"), escText(sched.StatusNotDelivered+";Too much to compute, ask for a shorter time"))
			} else {
				reply := sched.FreeBusyCalendar(sched.MethodReply, uid, orgProp, rp, start, end, periods, now)
				inner += elem(cn("request-status"), "2.0;Success") + elem(cn("calendar-data"), escText(string(reply)))
			}
		}
		b.WriteString(elem(cn("response"), inner))
	}
	b.WriteString("</c:schedule-response>\n")
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(b.String()))
}

func propOf(c *ical.Component, name string) string {
	if p := c.Props.Get(name); p != nil {
		return p.Value
	}
	return ""
}

// utcTime reads a DATE-TIME in UTC (free/busy questions are in UTC, RFC
// 5545 section 3.6.4).
func utcTime(v string) (time.Time, error) {
	return time.Parse(utcFormat, strings.TrimSpace(v))
}

// freeBusyQuery answers the free-busy-query report (RFC 4791 section
// 7.10) on a calendar the mailbox may read: its busy times in the time
// range (at most sched.MaxFreeBusyRange) as a VFREEBUSY.
func (h *Handler) freeBusyQuery(w http.ResponseWriter, rq *request, res *resource, root *node) {
	if res.typ != resCollection || res.coll == nil || res.kind != davobj.Calendar || !res.privs.Has(PrivRead) {
		writeError(w, http.StatusForbidden, dn("supported-report"), "")
		return
	}
	tn := root.child(cn("time-range"))
	if tn == nil {
		http.Error(w, "A free-busy-query needs a time range.", http.StatusBadRequest)
		return
	}
	tr, err := parseTimeRange(tn)
	if err != nil || tr.Start.IsZero() || tr.End.IsZero() {
		http.Error(w, "The time range needs a start and an end.", http.StatusBadRequest)
		return
	}
	start, end := sched.ClampRange(tr.Start, tr.End)
	periods, err := sched.BusyIn(rq.ctx, rq.st, *res.coll, sched.Addresses(rq.dir, res.owner), start, end, sched.NewBudget())
	if errors.Is(err, sched.ErrBudget) {
		writeError(w, http.StatusInsufficientStorage, dn("number-of-matches-within-limits"), "")
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	out := sched.FreeBusyCalendar("", "", nil, nil, start, end, periods, h.opts.Now())
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write(out)
}
