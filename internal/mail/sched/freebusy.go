package sched

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// ClampRange bounds a free/busy question to MaxFreeBusyRange.
func ClampRange(start, end time.Time) (time.Time, time.Time) {
	if end.Sub(start) > MaxFreeBusyRange {
		end = start.Add(MaxFreeBusyRange)
	}
	return start, end
}

// Budgets of one free/busy request, over all its recipients.
const (
	// BudgetObjects is how many events one request reads at most.
	BudgetObjects = 20_000
	// BudgetInstances is how many occurrences it computes at most.
	BudgetInstances = 200_000
)

// ErrBudget: the request needs more work than its Budget allows.
var ErrBudget = errors.New("too much to compute for these busy times")

// Budget is what one free/busy request may still read and compute.
type Budget struct{ Objects, Instances int }

// NewBudget returns the budget of one request.
func NewBudget() *Budget { return &Budget{Objects: BudgetObjects, Instances: BudgetInstances} }

// attendance tells how one of the addresses own takes part in a component
// (sched.Addresses of the calendar's owner): DECLINED is not busy,
// NEEDS-ACTION and TENTATIVE are tentative.
func attendance(own []string) func(c *ical.Component) (bool, bool) {
	return func(c *ical.Component) (bool, bool) {
		for _, p := range c.Props.Values(ical.PropAttendee) {
			if !slices.Contains(own, Address(p.Value)) {
				continue
			}
			switch partStat(&p) {
			case "DECLINED":
				return true, false
			case "NEEDS-ACTION", "TENTATIVE":
				return false, true
			}
			return false, false
		}
		return false, false
	}
}

// BusyIn returns the busy times of one calendar in [start, end); own are
// the calendar owner's addresses (Addresses). It fails with ErrBudget when
// the budget b runs out.
func BusyIn(ctx context.Context, st *storage.Store, c storage.DAVCollection, own []string, start, end time.Time, b *Budget) ([]davobj.Period, error) {
	objs, err := st.DAVObjects(ctx, c, start.Unix(), end.Unix())
	if err != nil {
		return nil, err
	}
	opts := davobj.BusyOptions{Attendance: attendance(own), Budget: &b.Instances}
	var out []davobj.Period
	for _, o := range objs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if o.Component != davobj.CompEvent {
			continue
		}
		if b.Objects <= 0 {
			return nil, ErrBudget
		}
		b.Objects--
		data, err := st.ReadDAVObject(o)
		if errors.Is(err, storage.ErrNoObject) {
			continue
		}
		if err != nil {
			return nil, err
		}
		cal, err := davobj.DecodeCalendar(data)
		if err != nil {
			continue
		}
		p, ok := davobj.BusyPeriods(cal, start, end, opts)
		if !ok {
			return nil, ErrBudget
		}
		out = append(out, p...)
	}
	return out, nil
}

// Busy returns the busy times of all of mailbox m's own calendars in
// [start, end), merged.
func Busy(ctx context.Context, st *storage.Store, dir *directory.Directory, m *config.Mailbox, start, end time.Time, b *Budget) ([]davobj.Period, error) {
	colls, err := st.DAVCollections(ctx, m.StorageID, davobj.Calendar)
	if err != nil {
		return nil, err
	}
	own := Addresses(dir, m)
	var all []davobj.Period
	for _, c := range colls {
		p, err := BusyIn(ctx, st, c, own, start, end, b)
		if err != nil {
			return nil, err
		}
		all = append(all, p...)
	}
	return davobj.MergePeriods(all), nil
}

// FreeBusyCalendar is a VFREEBUSY of the busy periods: with method REPLY
// (and the asking request's UID, organiser and the attendee asked) as the
// answer of a scheduling outbox, or without method as the answer of a
// free-busy-query report.
func FreeBusyCalendar(method, uid string, organizer, attendee *ical.Prop, start, end time.Time, periods []davobj.Period, now time.Time) []byte {
	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropVersion, "2.0")
	cal.Props.SetText(ical.PropProductID, davobj.ProdID)
	if method != "" {
		cal.Props.SetText(ical.PropMethod, method)
	}
	fb := ical.NewComponent(ical.CompFreeBusy)
	set := func(name, v string) {
		p := ical.NewProp(name)
		p.Value = v
		fb.Props.Set(p)
	}
	set(ical.PropDateTimeStamp, now.UTC().Format(stampFormat))
	set(ical.PropDateTimeStart, start.UTC().Format(stampFormat))
	set(ical.PropDateTimeEnd, end.UTC().Format(stampFormat))
	if uid != "" {
		set(ical.PropUID, uid)
	}
	for _, p := range []*ical.Prop{organizer, attendee} {
		if p != nil {
			fb.Props.Set(&ical.Prop{Name: p.Name, Params: ical.Params{}, Value: p.Value})
		}
	}
	var busy, tent []string
	for _, p := range davobj.MergePeriods(periods) {
		v := p.Start.UTC().Format(stampFormat) + "/" + p.End.UTC().Format(stampFormat)
		if p.Tentative {
			tent = append(tent, v)
		} else {
			busy = append(busy, v)
		}
	}
	for _, g := range []struct {
		kind string
		list []string
	}{{"BUSY", busy}, {"BUSY-TENTATIVE", tent}} {
		// One property per period keeps lines short and every program
		// reads it.
		for _, v := range g.list {
			p := ical.NewProp(ical.PropFreeBusy)
			p.Params.Set("FBTYPE", g.kind)
			p.Value = v
			fb.Props.Add(p)
		}
	}
	cal.Children = append(cal.Children, fb)
	return Encode(cal)
}

// FreeBusyTarget is whose busy times an address asks for, as one mailbox
// of the asker's organisation sees it.
type FreeBusyTarget struct {
	Mailbox *config.Mailbox
	// Status is the request status when there is no answer with busy
	// times: 3.7 for addresses outside the organisation (or no personal
	// mailbox), 3.8 when the person does not show when they are busy.
	Status string
}

// ResolveFreeBusy resolves a recipient of a free/busy question asked by
// mailbox asker: a personal mailbox of the same organisation, by its
// address or an alias that leads to it alone, that shows its busy times,
// or a room or equipment of the organisation, whose busy times everyone
// of it sees (G5b-2; the details only its grant holders).
func ResolveFreeBusy(ctx context.Context, st *storage.Store, dir *directory.Directory, asker *config.Mailbox, addr string) (FreeBusyTarget, error) {
	m := mailboxOf(dir, addr)
	if m == nil || m.NoSignIn() && !m.Resource() {
		return FreeBusyTarget{Status: StatusInvalidUser}, nil
	}
	o1, ok1 := dir.OrganisationOf(asker.StorageID)
	o2, ok2 := dir.OrganisationOf(m.StorageID)
	if !ok1 || !ok2 || o1 != o2 {
		return FreeBusyTarget{Status: StatusInvalidUser}, nil
	}
	if m.StorageID != asker.StorageID && !m.Resource() {
		hidden, err := st.FreeBusyHidden(ctx, m.StorageID)
		if err != nil {
			return FreeBusyTarget{}, err
		}
		if hidden {
			return FreeBusyTarget{Status: StatusNoAuthority}, nil
		}
	}
	return FreeBusyTarget{Mailbox: m}, nil
}

// mailboxOf is the mailbox of an address: the mailbox itself, or the one
// mailbox an alias (not the catch-all) leads to alone.
func mailboxOf(dir *directory.Directory, addr string) *config.Mailbox {
	if addr == "" {
		return nil
	}
	if m, ok := dir.Mailbox(addr); ok {
		return m
	}
	local, _, ok := config.SplitAddress(addr)
	if !ok || local == "*" || strings.HasPrefix(local, "*") {
		return nil
	}
	if _, isAlias := dir.Group(addr); !isAlias {
		return nil
	}
	r, out := dir.Resolve(addr)
	if out != directory.Deliver || len(r.Mailboxes) != 1 || len(r.External) > 0 {
		return nil
	}
	return r.Mailboxes[0]
}
