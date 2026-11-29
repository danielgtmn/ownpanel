package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// Rooms and equipment (G5b-2 in wiki/Groupware-Architecture.md).
//
// A resource is a mailbox nobody signs in to, like a shared one. Who may
// do what (the checks are all here):
//   - Making a mailbox a resource and setting its booking policy: whoever
//     may change the mailbox (its domain's owner, admins; needMailWrite on
//     a visible mailbox). The kind is offered only once the mail service
//     reports it knows it, since an older service leaves such a mailbox
//     out of its configuration.
//   - Bookers are personal or shared mailboxes of the resource's
//     organisation; anything else answers like a mailbox that does not
//     exist. Approvers are the holders of Write (the grants of G3).

// ResourceBooking is a resource's booking policy as callers see it, with
// the defaults filled in.
type ResourceBooking struct {
	// Type is "room" or "equipment"; Auto "accept" or "manual".
	Type string `json:"type"`
	Auto string `json:"auto"`
	// Bookers may book it; empty: everyone of the organisation.
	Bookers          []ResourceBooker `json:"bookers"`
	WindowDays       int              `json:"window_days"`
	MaxMinutes       int              `json:"max_minutes"`
	MaxBookedMinutes int              `json:"max_booked_minutes"`
	// Capacity is for information only; 0: not given.
	Capacity int `json:"capacity"`
}

// ResourceBooker is a mailbox that may book a resource.
type ResourceBooker struct {
	MailboxID   string `json:"mailbox_id"`
	Address     string `json:"address"`
	DisplayName string `json:"display_name"`
}

// BookingInput is a booking policy to set. Zero numbers take the defaults;
// Bookers are addresses.
type BookingInput struct {
	Type             string
	Auto             string
	Bookers          []string
	WindowDays       int
	MaxMinutes       int
	MaxBookedMinutes int
	Capacity         int
}

// storedBooking is the policy as kept on the mailbox row: bookers by
// mailbox id, so a booker renamed or deleted follows.
type storedBooking struct {
	Type             string   `json:"type"`
	Auto             string   `json:"auto,omitempty"`
	Bookers          []string `json:"bookers,omitempty"`
	WindowDays       int      `json:"window_days,omitempty"`
	MaxMinutes       int      `json:"max_minutes,omitempty"`
	MaxBookedMinutes int      `json:"max_booked_minutes,omitempty"`
	Capacity         int      `json:"capacity,omitempty"`
}

// parseBooking reads a stored policy; an empty or unreadable one is a room
// with the defaults.
func parseBooking(raw string) storedBooking {
	var b storedBooking
	if raw == "" || json.Unmarshal([]byte(raw), &b) != nil || b.Type == "" {
		return storedBooking{Type: config.ResourceRoom}
	}
	return b
}

func (b storedBooking) encode() string {
	out, err := json.Marshal(b)
	if err != nil {
		panic(err) // plain types
	}
	return string(out)
}

// policy is the configuration's form of b, with bookers as storage ids
// (byID: the mailboxes by id; bookers that no longer exist are left out).
func (b storedBooking) policy(byID map[string]store.Mailbox) *config.BookingPolicy {
	p := &config.BookingPolicy{Type: b.Type, Auto: b.Auto, WindowDays: b.WindowDays, MaxMinutes: b.MaxMinutes,
		MaxBookedMinutes: b.MaxBookedMinutes, Capacity: b.Capacity}
	for _, id := range b.Bookers {
		if m, ok := byID[id]; ok && m.Kind != config.KindResource {
			p.Bookers = append(p.Bookers, m.StorageID)
		}
	}
	if len(b.Bookers) > 0 && len(p.Bookers) == 0 {
		// Every booker is gone: rather than open the resource to everyone,
		// bookings wait for approval.
		p.Auto = config.BookManual
	}
	if p.Auto == config.BookAccept {
		p.Auto = ""
	}
	return p
}

// bookingView is the policy of a resource as callers see it.
func bookingView(m store.Mailbox) *ResourceBooking {
	if m.Kind != config.KindResource {
		return nil
	}
	b := parseBooking(m.Booking)
	eff := config.BookingPolicy{Type: b.Type, Auto: b.Auto, WindowDays: b.WindowDays, MaxMinutes: b.MaxMinutes,
		MaxBookedMinutes: b.MaxBookedMinutes}.Effective()
	v := &ResourceBooking{Type: eff.Type, Auto: eff.Auto, Bookers: []ResourceBooker{}, WindowDays: eff.WindowDays,
		MaxMinutes: eff.MaxMinutes, MaxBookedMinutes: eff.MaxBookedMinutes, Capacity: b.Capacity}
	for _, id := range b.Bookers {
		v.Bookers = append(v.Bookers, ResourceBooker{MailboxID: id})
	}
	return v
}

// addBookers fills in the addresses and names of the bookers of the
// views; bookers that no longer exist are left out.
func (s *Service) addBookers(ctx context.Context, views []Mailbox) error {
	var ids []string
	for _, v := range views {
		if v.Booking != nil {
			for _, b := range v.Booking.Bookers {
				ids = append(ids, b.MailboxID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	list, err := s.store.MailboxesByID(ctx, ids...)
	if err != nil {
		return storeError(err)
	}
	byID := map[string]store.Mailbox{}
	for _, m := range list {
		byID[m.ID] = m
	}
	for i := range views {
		if views[i].Booking == nil {
			continue
		}
		kept := []ResourceBooker{}
		for _, b := range views[i].Booking.Bookers {
			// A booker since made a room or equipment no longer books.
			if m, ok := byID[b.MailboxID]; ok && m.Kind != config.KindResource {
				kept = append(kept, ResourceBooker{MailboxID: m.ID, Address: m.LocalPart + "@" + m.Domain, DisplayName: m.DisplayName})
			}
		}
		views[i].Booking.Bookers = kept
	}
	return nil
}

// MailboxKinds are the mailbox kinds the mail service knows, as it reports
// them; a service that reports none (an older one) knows personal and
// shared. Without a mail service, or when it cannot be asked, rooms and
// equipment are not offered.
func (s *Service) MailboxKinds(ctx context.Context, a Actor) ([]string, error) {
	if err := needMailRead(a); err != nil {
		return nil, err
	}
	return s.mailKinds(ctx), nil
}

func (s *Service) mailKinds(ctx context.Context) []string {
	base := []string{config.KindPersonal, config.KindShared}
	if s.mail == nil {
		return base
	}
	ctx, cancel := context.WithTimeout(ctx, mailStatusTimeout)
	defer cancel()
	st, err := s.mail.Status(ctx)
	if err != nil || len(st.Kinds) == 0 {
		return base
	}
	out := []string{}
	for _, k := range st.Kinds {
		if k == config.KindPersonal || k == config.KindShared || k == config.KindResource {
			out = append(out, k)
		}
	}
	return out
}

// needResourceKind refuses while the mail service does not know rooms and
// equipment.
func (s *Service) needResourceKind(ctx context.Context) error {
	if !slices.Contains(s.mailKinds(ctx), config.KindResource) {
		return errorf(Invalid, "the mail server does not offer rooms and equipment yet; update it first")
	}
	return nil
}

// bookerFor finds the personal or shared mailbox address in the
// organisation of resource m. Anything else answers the same, so nothing
// outside the organisation shows.
func (s *Service) bookerFor(ctx context.Context, m store.Mailbox, address string, orgs map[string]string) (store.Mailbox, error) {
	addr := strings.ToLower(strings.TrimSpace(address))
	notHere := errorf(Invalid, "there is no mailbox %s in this organisation that could book", strings.TrimSpace(address))
	local, domain, ok := config.SplitAddress(addr)
	if !ok || !config.ValidAddress(addr) {
		return store.Mailbox{}, errorf(Invalid, "%q is not a valid e-mail address", strings.TrimSpace(address))
	}
	b, err := s.store.MailboxByAddress(ctx, domain, local)
	if errors.Is(err, store.ErrNotFound) {
		return store.Mailbox{}, notHere
	}
	if err != nil {
		return store.Mailbox{}, storeError(err)
	}
	if orgs[b.Domain] == "" || orgs[b.Domain] != orgs[m.Domain] || b.Kind == config.KindResource {
		return store.Mailbox{}, notHere
	}
	return b, nil
}

// SetResourceBooking sets the booking policy of a room or equipment.
func (s *Service) SetResourceBooking(ctx context.Context, a Actor, id string, in BookingInput) (view Mailbox, _ error) {
	defer s.offerMailboxExclusion(ctx, a, &view)
	m, err := s.visibleMailbox(ctx, a, id)
	if err != nil {
		return Mailbox{}, err
	}
	if err := needMailWrite(a); err != nil {
		return Mailbox{}, err
	}
	if m.Kind != config.KindResource {
		return Mailbox{}, errorf(Invalid, "only rooms and equipment have booking rules; make the mailbox a room or equipment first")
	}
	next := storedBooking{Type: strings.ToLower(strings.TrimSpace(in.Type)), Auto: strings.ToLower(strings.TrimSpace(in.Auto)),
		WindowDays: in.WindowDays, MaxMinutes: in.MaxMinutes, MaxBookedMinutes: in.MaxBookedMinutes, Capacity: in.Capacity}
	switch next.Type {
	case config.ResourceRoom, config.ResourceEquipment:
	default:
		return Mailbox{}, errorf(Invalid, "choose whether it is a room or equipment")
	}
	switch next.Auto {
	case "", config.BookAccept:
		next.Auto = ""
	case config.BookManual:
	default:
		return Mailbox{}, errorf(Invalid, "bookings are accepted at once or wait for approval")
	}
	switch {
	case next.WindowDays < 0 || next.WindowDays > config.MaxWindowDays:
		return Mailbox{}, errorf(Invalid, "bookings can reach 1 to %d days ahead", config.MaxWindowDays)
	case next.MaxMinutes < 0 || next.MaxMinutes > config.MaxBookingMinutes:
		return Mailbox{}, errorf(Invalid, "the longest booking is between 1 and %d minutes", config.MaxBookingMinutes)
	case next.MaxBookedMinutes < 0 || next.MaxBookedMinutes > config.MaxBookingMinutes:
		return Mailbox{}, errorf(Invalid, "the minutes one organiser may book are between 1 and %d", config.MaxBookingMinutes)
	case next.Capacity < 0 || next.Capacity > config.MaxCapacity:
		return Mailbox{}, errorf(Invalid, "the capacity is between 0 and %d people", config.MaxCapacity)
	}
	if len(in.Bookers) > config.MaxBookers {
		return Mailbox{}, errorf(Invalid, "at most %d mailboxes may be listed as bookers", config.MaxBookers)
	}
	var names []string
	if len(in.Bookers) > 0 {
		orgs, err := s.organisations(ctx)
		if err != nil {
			return Mailbox{}, err
		}
		for _, addr := range in.Bookers {
			if strings.TrimSpace(addr) == "" {
				continue
			}
			b, err := s.bookerFor(ctx, m, addr, orgs)
			if err != nil {
				return Mailbox{}, err
			}
			if b.ID == m.ID || slices.Contains(next.Bookers, b.ID) {
				continue
			}
			next.Bookers = append(next.Bookers, b.ID)
			names = append(names, b.LocalPart+"@"+b.Domain)
		}
	}
	if enc := next.encode(); enc != m.Booking {
		if err := s.store.SetMailboxBooking(ctx, m.ID, enc); err != nil {
			return Mailbox{}, storeError(err)
		}
		m.Booking = enc
		s.record(ctx, a, "mail.mailbox.booking", m.LocalPart+"@"+m.Domain, bookingDetail(next, names))
		v, err := s.mailboxWithSharing(ctx, m, nil)
		if err != nil {
			return Mailbox{}, err
		}
		return v, s.mailChanged(ctx, m.Domain)
	}
	return s.mailboxWithSharing(ctx, m, nil)
}

// bookingDetail describes a policy for the activity log.
func bookingDetail(b storedBooking, bookers []string) string {
	eff := config.BookingPolicy{Type: b.Type, Auto: b.Auto, WindowDays: b.WindowDays, MaxMinutes: b.MaxMinutes,
		MaxBookedMinutes: b.MaxBookedMinutes}.Effective()
	d := eff.Type
	if eff.Auto == config.BookManual {
		d += ", bookings wait for approval"
	} else {
		d += ", bookings are accepted at once"
	}
	who := "everyone of the organisation may book"
	if len(bookers) > 0 {
		who = "may book: " + strings.Join(bookers, ", ")
	}
	d += "; " + who + fmt.Sprintf("; up to %d days ahead, at most %d minutes each, %d minutes per organiser", eff.WindowDays, eff.MaxMinutes, eff.MaxBookedMinutes)
	if b.Capacity > 0 {
		d += fmt.Sprintf("; %d people", b.Capacity)
	}
	return d
}
