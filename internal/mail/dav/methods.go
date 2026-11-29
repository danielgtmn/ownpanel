package dav

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// readObject reads the body of a PUT: at most davobj.MaxObjectBytes.
// tooLarge is set when it is larger; ok false when it could not be read
// (answered).
func readObject(w http.ResponseWriter, r *http.Request) (data []byte, tooLarge, ok bool) {
	b, err := io.ReadAll(io.LimitReader(r.Body, davobj.MaxObjectBytes+1))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, true, true
		}
		http.Error(w, "The request body could not be read.", http.StatusBadRequest)
		return nil, false, false
	}
	if len(b) > davobj.MaxObjectBytes {
		return nil, true, true
	}
	return b, false, true
}

// etagList reads an If-Match or If-None-Match header: "*" or quoted
// ETags (weak ones compare like strong ones, as they are never weak
// here).
func etagList(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if part == "*" {
			out = append(out, "*")
			continue
		}
		part = strings.TrimPrefix(part, "W/")
		out = append(out, strings.Trim(part, `"`))
	}
	return out
}

func conditions(r *http.Request) storage.PutCondition {
	c := storage.PutCondition{IfMatch: etagList(r.Header.Get("If-Match")), IfNoneMatch: etagList(r.Header.Get("If-None-Match"))}
	if v, ok := r.Header["If-Schedule-Tag-Match"]; ok && len(v) > 0 {
		// RFC 6638 section 3.3: one quoted Schedule-Tag.
		c.IfScheduleTag = append([]string{}, etagList(v[0])...)
	}
	return c
}

// ---- GET, HEAD ----

func (h *Handler) get(w http.ResponseWriter, r *http.Request, rq *request, res *resource) {
	switch {
	case res.typ == resNone || !res.exists:
		http.NotFound(w, r)
	case res.typ == resObject:
		etag, _, comp, mod := objectFacts(res)
		var data []byte
		if res.card != nil {
			data = res.card.data
		} else {
			var err error
			data, err = rq.st.ReadDAVObject(*res.obj)
			if errors.Is(err, storage.ErrNoObject) {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				h.fail(w, err)
				return
			}
		}
		hd := w.Header()
		hd.Set("ETag", `"`+etag+`"`)
		hd.Set("Last-Modified", mod.UTC().Format(httpDate))
		hd.Set("Content-Type", contentType(res.kind, comp))
		if res.obj != nil && res.obj.ScheduleTag() != "" {
			hd.Set("Schedule-Tag", `"`+res.obj.ScheduleTag()+`"`)
		}
		for _, v := range etagList(r.Header.Get("If-None-Match")) {
			if v == "*" || v == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		hd.Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			w.Write(data)
		}
	case res.typ == resCollection && res.box == "":
		// The whole calendar or address book as one file.
		hd := w.Header()
		hd.Set("Content-Type", exportType(res.kind))
		hd.Set("Content-Disposition", `attachment; filename="`+ExportFileName(collectionTitle(res), res.kind)+`"`)
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		if res.dir != nil {
			for _, c := range res.dir.cards {
				if err := davobj.WriteCard(w, c.data); err != nil {
					return
				}
			}
			return
		}
		if err := Export(rq.ctx, rq.st, *res.coll, w); err != nil {
			h.log.Error("mail: export of a calendar or address book failed", "err", err)
		}
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, "This address is for calendar and contacts programs.\n")
	}
}

func collectionTitle(res *resource) string {
	switch {
	case res.dir != nil:
		return directoryDisplayName
	case res.view != nil:
		return res.view.DisplayName()
	}
	return res.name
}

// ---- PUT ----

var (
	preValidCalData   = cn(davobj.ValidCalendarData)
	preValidAddrData  = crn(davobj.ValidAddressData)
	preQuotaExceeded  = dn("quota-not-exceeded")
	preNeedPrivileges = dn("need-privileges")
)

func preconditionName(kind, pre string) xml.Name {
	if kind == davobj.Calendar {
		return cn(pre)
	}
	return crn(pre)
}

func (h *Handler) put(w http.ResponseWriter, r *http.Request, rq *request, res *resource) {
	defer rq.releaseAll()
	if res.typ != resObject {
		if res.typ == resNone {
			http.NotFound(w, r)
		} else {
			w.Header().Set("Allow", allowHeader)
			http.Error(w, "Only calendar objects and contacts can be stored here.", http.StatusMethodNotAllowed)
		}
		return
	}
	if res.dir != nil || !res.privs.Has(PrivWriteContent) || !res.exists && !res.privs.Has(PrivBind) {
		writeError(w, http.StatusForbidden, preNeedPrivileges, "")
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		okType := err == nil && (res.kind == davobj.Calendar && mt == davobj.CalendarType ||
			res.kind == davobj.AddressBook && (mt == davobj.CardType || mt == "text/x-vcard"))
		if !okType {
			pre := davobj.SupportedCalendarData
			if res.kind == davobj.AddressBook {
				pre = davobj.SupportedAddressData
			}
			writeError(w, http.StatusUnsupportedMediaType, preconditionName(res.kind, pre), "")
			return
		}
	}
	data, tooLarge, ok := readObject(w, r)
	if !ok {
		return
	}
	if tooLarge {
		writeError(w, http.StatusRequestEntityTooLarge, preconditionName(res.kind, davobj.MaxResourceSize), "")
		return
	}
	var info davobj.Info
	var cal *ical.Calendar
	var err error
	if res.kind == davobj.Calendar {
		info, cal, err = davobj.ParseCalendar(data, res.coll.Components)
	} else {
		info, _, err = davobj.ParseCard(data)
	}
	var inv *davobj.Error
	if errors.As(err, &inv) {
		writeError(w, http.StatusForbidden, preconditionName(res.kind, inv.Precondition), "")
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	cond := conditions(r)
	stored := data
	var sc *scheduling
	if cal != nil {
		// If-Schedule-Tag-Match is checked before anything is decided,
		// and again when storing.
		if cond.IfScheduleTag != nil && (!res.exists || !containsString(cond.IfScheduleTag, res.obj.ScheduleTag()) || res.obj.ScheduleTag() == "") {
			http.Error(w, "The event was changed meanwhile.", http.StatusPreconditionFailed)
			return
		}
		sc, err = h.schedulePut(rq, res, cal)
		if errors.Is(err, errTooManyAttendees) {
			writeError(w, http.StatusForbidden, cn("max-attendees-per-instance"), "")
			return
		}
		if errors.Is(err, errResourceBooking) {
			http.Error(w, "Bookings of a room or equipment come from the organiser's invitation; only accepting or declining them is possible here.", http.StatusForbidden)
			return
		}
		var bc *bookingConflict
		if errors.As(err, &bc) {
			http.Error(w, "This booking collides with another one and cannot be accepted. "+bc.why, http.StatusConflict)
			return
		}
		if errors.Is(err, errResourceBusy) {
			w.Header().Set("Retry-After", "10")
			http.Error(w, "The room or equipment is busy with another booking. Try again in a moment.", http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			h.fail(w, err)
			return
		}
		if sc != nil && sc.data != nil {
			stored = sc.data
			if info, _, err = davobj.ParseCalendar(stored, res.coll.Components); err != nil {
				h.fail(w, err)
				return
			}
		}
	}
	var jobs []storage.SchedJob
	if sc != nil {
		jobs = sc.jobs
	}
	obj, created, err := rq.st.PutDAVObject(rq.ctx, *res.coll, res.name, stored, info, cond, jobs...)
	rq.releaseAll()
	if !h.storeError(w, res, err) {
		return
	}
	obj, stored = h.afterPut(rq, res, sc, obj, stored)
	answered := false
	if sc != nil && sc.book {
		// Rooms and equipment answer before the organiser's program hears
		// back (G5b-2); their answer changes the organiser's copy.
		answered = h.bookInline(rq, res, sc.owner, sc.uid, obj)
	}
	if tag := obj.ScheduleTag(); tag != "" {
		w.Header().Set("Schedule-Tag", `"`+tag+`"`)
	}
	// When the server changed the object, the client must fetch it again
	// (RFC 4791 section 5.3.4): no ETag then.
	if bytes.Equal(stored, data) && !answered {
		w.Header().Set("ETag", `"`+obj.ETag()+`"`)
	}
	if created {
		w.WriteHeader(http.StatusCreated)
	} else {
		w.WriteHeader(http.StatusNoContent)
	}
}

// storeError answers for an error of a change; true when there was none.
func (h *Handler) storeError(w http.ResponseWriter, res *resource, err error) bool {
	var uc *storage.UIDConflictError
	switch {
	case err == nil:
		return true
	case errors.Is(err, storage.ErrPrecondition):
		http.Error(w, "The object was changed or created meanwhile.", http.StatusPreconditionFailed)
	case errors.As(err, &uc):
		writeError(w, http.StatusForbidden, preconditionName(res.kind, "no-uid-conflict"), href(res.cpath+url.PathEscape(uc.Name)))
	case errors.Is(err, storage.ErrOverQuota):
		writeError(w, http.StatusInsufficientStorage, preQuotaExceeded, "")
	case errors.Is(err, storage.ErrTooManyObjects), errors.Is(err, storage.ErrTooManyCollections):
		http.Error(w, "There are too many objects here.", http.StatusInsufficientStorage)
	case errors.Is(err, storage.ErrSchedBody):
		http.Error(w, "This change is too large to be passed on to the other people's calendars.", http.StatusRequestEntityTooLarge)
	case errors.Is(err, storage.ErrTooManySchedJobs):
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Too many calendar changes are still waiting to reach the other people's calendars. Try again in a minute.", http.StatusTooManyRequests)
	case errors.Is(err, storage.ErrNoObject), errors.Is(err, storage.ErrNoCollection):
		http.Error(w, "Not found.", http.StatusNotFound)
	case errors.Is(err, storage.ErrInvalidDAVName):
		http.Error(w, "This name cannot be used.", http.StatusForbidden)
	default:
		h.fail(w, err)
	}
	return false
}

// ---- DELETE ----

func (h *Handler) delete(w http.ResponseWriter, r *http.Request, rq *request, res *resource) {
	if res.typ == resNone || !res.exists {
		http.NotFound(w, r)
		return
	}
	switch {
	case res.box != "" && res.typ == resCollection:
		// The scheduling inbox and outbox stay.
		writeError(w, http.StatusForbidden, preNeedPrivileges, "")
		return
	case res.box == boxInbox && res.typ == resObject:
		// A notice of the scheduling inbox: deleting it schedules nothing.
		if !h.storeError(w, res, rq.st.DeleteDAVObject(rq.ctx, *res.coll, res.name, conditions(r))) {
			return
		}
	case res.typ == resObject && res.dir == nil && res.privs.Has(PrivUnbind|PrivWriteContent):
		var sc *scheduling
		if res.kind == davobj.Calendar {
			if data, err := rq.st.ReadDAVObject(*res.obj); err == nil {
				if old, err := davobj.DecodeCalendar(data); err == nil {
					// Schedule-Reply: F (RFC 6638 section 8.1): an attendee
					// deletes without answering.
					noReply := strings.EqualFold(strings.TrimSpace(r.Header.Get("Schedule-Reply")), "F")
					if sc, err = h.scheduleDelete(rq, res, old, noReply); err != nil {
						h.fail(w, err)
						return
					}
				}
			}
		}
		var jobs []storage.SchedJob
		if sc != nil {
			jobs = sc.jobs
		}
		if !h.storeError(w, res, rq.st.DeleteDAVObject(rq.ctx, *res.coll, res.name, conditions(r), jobs...)) {
			return
		}
		h.afterDelete(rq, res, sc)
	case res.typ == resCollection && res.view != nil && res.view.Share != nil:
		// The receiver removes the share from its list, read-only or not;
		// the owner's collection stays.
		err := rq.st.DeleteReceivedDAVShare(rq.ctx, rq.user.StorageID, res.view.Share.ID)
		if errors.Is(err, storage.ErrNoShare) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			h.fail(w, err)
			return
		}
	case res.typ == resCollection && res.dir == nil && res.privs.Has(PrivAll):
		if !h.storeError(w, res, rq.st.DeleteDAVCollection(rq.ctx, res.owner.StorageID, res.coll.ID)) {
			return
		}
	default:
		writeError(w, http.StatusForbidden, preNeedPrivileges, "")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- MKCALENDAR, MKCOL ----

// collNameRe are the names a new collection may have.
var collNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@+~-]{0,127}$`)

func (h *Handler) mkcol(w http.ResponseWriter, r *http.Request, rq *request, res *resource) {
	if res.typ == resNone {
		http.NotFound(w, r)
		return
	}
	if res.typ != resCollection || res.exists {
		w.Header().Set("Allow", allowHeader)
		http.Error(w, "A collection cannot be created here.", http.StatusMethodNotAllowed)
		return
	}
	if !res.privs.Has(PrivBind) {
		writeError(w, http.StatusForbidden, preNeedPrivileges, "")
		return
	}
	// Names of collections of others (shared~…) are reserved.
	if !collNameRe.MatchString(res.name) || res.name == directoryName || strings.HasPrefix(strings.ToLower(res.name), SharedPrefix) {
		http.Error(w, "This name cannot be used for a collection.", http.StatusForbidden)
		return
	}
	root, ok := readXML(w, r)
	if !ok {
		return
	}
	c := storage.DAVCollection{Kind: res.kind, Name: res.name}
	var set *node
	if r.Method == "MKCALENDAR" {
		if res.kind != davobj.Calendar {
			http.Error(w, "Calendars are created in the calendar home.", http.StatusForbidden)
			return
		}
		if root != nil {
			if root.name != cn("mkcalendar") {
				http.Error(w, "Expected a mkcalendar element.", http.StatusBadRequest)
				return
			}
			set = root.child(dn("set")).child(dn("prop"))
		}
	} else {
		// Extended MKCOL (RFC 5689) with the resource type of the home.
		if root == nil || root.name != dn("mkcol") {
			http.Error(w, "Only calendars and address books can be created here.", http.StatusForbidden)
			return
		}
		set = root.child(dn("set")).child(dn("prop"))
		rt := set.child(pResourceType)
		want := cn("calendar")
		if res.kind == davobj.AddressBook {
			want = crn("addressbook")
		}
		if rt == nil || rt.child(dn("collection")) == nil || rt.child(want) == nil {
			writeError(w, http.StatusForbidden, dn("valid-resourcetype"), "")
			return
		}
	}
	for _, p := range set.kidsOrNil() {
		v := strings.TrimSpace(p.text.String())
		switch {
		case p.name == pDisplayName && oneLine(v, maxDisplayName):
			c.DisplayName = v
		case (p.name == pCalDescription || p.name == pCardDescription) && len(v) <= maxDescription:
			c.Description = v
		case p.name == pCalColor && colorRe.MatchString(v):
			c.Color = v
		case p.name == pSupportedCalComps && res.kind == davobj.Calendar:
			for _, comp := range p.children(cn("comp")) {
				name, _ := comp.attrValue("name")
				name = strings.ToUpper(name)
				if (name == davobj.CompEvent || name == davobj.CompToDo) && !containsString(c.Components, name) {
					c.Components = append(c.Components, name)
				}
			}
			if len(c.Components) == 0 {
				writeError(w, http.StatusForbidden, cn(davobj.SupportedComponent), "")
				return
			}
		}
	}
	if len(c.Components) == 2 {
		c.Components = nil
	}
	_, err := rq.st.CreateDAVCollection(rq.ctx, res.owner.StorageID, c)
	switch {
	case errors.Is(err, storage.ErrCollectionExists):
		http.Error(w, "The collection exists already.", http.StatusMethodNotAllowed)
		return
	case !h.storeError(w, res, err):
		return
	}
	w.Header().Set("Location", res.path)
	w.WriteHeader(http.StatusCreated)
}

func (n *node) kidsOrNil() []*node {
	if n == nil {
		return nil
	}
	return n.kids
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
