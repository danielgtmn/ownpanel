package sched

import (
	"context"
	"errors"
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

// BusyIn returns the busy times of one calendar in [start, end).
func BusyIn(ctx context.Context, st *storage.Store, c storage.DAVCollection, start, end time.Time) ([]davobj.Period, error) {
	objs, err := st.DAVObjects(ctx, c, start.Unix(), end.Unix())
	if err != nil {
		return nil, err
	}
	var out []davobj.Period
	for _, o := range objs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if o.Component != davobj.CompEvent {
			continue
		}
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
		out = append(out, davobj.BusyPeriods(cal, start, end)...)
	}
	return out, nil
}

// Busy returns the busy times of all of a mailbox's own calendars in
// [start, end), merged.
func Busy(ctx context.Context, st *storage.Store, id string, start, end time.Time) ([]davobj.Period, error) {
	colls, err := st.DAVCollections(ctx, id, davobj.Calendar)
	if err != nil {
		return nil, err
	}
	var all []davobj.Period
	for _, c := range colls {
		p, err := BusyIn(ctx, st, c, start, end)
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
// address or an alias that leads to it alone, that shows its busy times.
func ResolveFreeBusy(ctx context.Context, st *storage.Store, dir *directory.Directory, asker *config.Mailbox, addr string) (FreeBusyTarget, error) {
	m := mailboxOf(dir, addr)
	if m == nil || m.Shared() {
		return FreeBusyTarget{Status: StatusInvalidUser}, nil
	}
	o1, ok1 := dir.OrganisationOf(asker.StorageID)
	o2, ok2 := dir.OrganisationOf(m.StorageID)
	if !ok1 || !ok2 || o1 != o2 {
		return FreeBusyTarget{Status: StatusInvalidUser}, nil
	}
	if m.StorageID != asker.StorageID {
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
