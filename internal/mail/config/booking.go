package config

// Rooms and equipment (G5b-2 in wiki/Groupware-Architecture.md).
//
// A resource is a mailbox nobody signs in to, like a shared one: it
// receives mail, has a quota and takes grants. Read holders see its
// calendar, Write holders approve, decline and cancel bookings. Its
// calendar answers invitations from the organisation by itself, following
// its BookingPolicy.

import (
	"fmt"
	"slices"
)

// Resource types.
const (
	ResourceRoom      = "room"
	ResourceEquipment = "equipment"
)

// Booking answers.
const (
	// BookAccept: a free time is accepted at once ("" means this).
	BookAccept = "accept"
	// BookManual: a free time waits for a Write holder.
	BookManual = "manual"
)

// Booking limits and defaults.
const (
	MaxBookers              = 100
	DefaultWindowDays       = 365
	MaxWindowDays           = 730
	DefaultMaxMinutes       = 480
	DefaultMaxBookedMinutes = 2400
	// MaxBookingMinutes bounds max_minutes and max_booked_minutes (a year).
	MaxBookingMinutes = 366 * 24 * 60
	MaxCapacity       = 100000
)

// BookingPolicy says who may book a resource and how its calendar answers.
// Zero values take the defaults (Effective).
type BookingPolicy struct {
	// Type is ResourceRoom or ResourceEquipment.
	Type string `json:"type"`
	// Auto is BookAccept ("" too) or BookManual.
	Auto string `json:"auto,omitempty"`
	// Bookers are storage ids of personal or shared mailboxes of the
	// resource's organisation (at most MaxBookers); empty: everyone of the
	// organisation.
	Bookers []string `json:"bookers,omitempty"`
	// WindowDays: how far ahead it can be booked, 1 to MaxWindowDays
	// (0: DefaultWindowDays).
	WindowDays int `json:"window_days,omitempty"`
	// MaxMinutes: the longest occurrence (0: DefaultMaxMinutes).
	MaxMinutes int `json:"max_minutes,omitempty"`
	// MaxBookedMinutes: what one organiser may have booked inside the
	// window (0: DefaultMaxBookedMinutes).
	MaxBookedMinutes int `json:"max_booked_minutes,omitempty"`
	// Capacity: people a room holds, for information only (0: not given).
	Capacity int `json:"capacity,omitempty"`
}

// Effective returns p with the defaults filled in.
func (p BookingPolicy) Effective() BookingPolicy {
	if p.Auto == "" {
		p.Auto = BookAccept
	}
	if p.WindowDays == 0 {
		p.WindowDays = DefaultWindowDays
	}
	if p.MaxMinutes == 0 {
		p.MaxMinutes = DefaultMaxMinutes
	}
	if p.MaxBookedMinutes == 0 {
		p.MaxBookedMinutes = DefaultMaxBookedMinutes
	}
	return p
}

// Resource tells whether the mailbox is a room or equipment.
func (m *Mailbox) Resource() bool { return m.Kind == KindResource }

// Policy is the mailbox's booking policy with defaults (a room when none
// is set).
func (m *Mailbox) Policy() BookingPolicy {
	if m.Booking == nil {
		return BookingPolicy{Type: ResourceRoom}.Effective()
	}
	return m.Booking.Effective()
}

// CheckBooking checks a policy on its own: everything but whether the
// bookers exist and fit.
func CheckBooking(p BookingPolicy) error {
	if p.Type != ResourceRoom && p.Type != ResourceEquipment {
		return fmt.Errorf("a resource is a room or equipment")
	}
	if p.Auto != "" && p.Auto != BookAccept && p.Auto != BookManual {
		return fmt.Errorf("bookings are accepted or wait for approval")
	}
	if len(p.Bookers) > MaxBookers {
		return fmt.Errorf("at most %d mailboxes may book", MaxBookers)
	}
	seen := map[string]bool{}
	for _, b := range p.Bookers {
		if !ValidStorageID(b) || seen[b] {
			return fmt.Errorf("booker %q is not valid or listed twice", b)
		}
		seen[b] = true
	}
	if p.WindowDays < 0 || p.WindowDays > MaxWindowDays {
		return fmt.Errorf("bookings reach 1 to %d days ahead", MaxWindowDays)
	}
	if p.MaxMinutes < 0 || p.MaxMinutes > MaxBookingMinutes || p.MaxBookedMinutes < 0 || p.MaxBookedMinutes > MaxBookingMinutes {
		return fmt.Errorf("booking minutes out of range")
	}
	if p.Capacity < 0 || p.Capacity > MaxCapacity {
		return fmt.Errorf("capacity out of range")
	}
	return nil
}

// BookerProblem tells why booker id of resource m does not fit, or "": it
// must exist, be personal or shared, and belong to m's organisation.
func BookerProblem(m Mailbox, id string, byStorage map[string]*Mailbox, orgs map[string]string) string {
	b, ok := byStorage[id]
	if !ok {
		return "the mailbox it names does not exist"
	}
	if b.Resource() {
		return "a room or equipment cannot book"
	}
	_, md, _ := SplitAddress(m.Address)
	_, bd, _ := SplitAddress(b.Address)
	if orgs[md] == "" || orgs[md] != orgs[bd] {
		return "the mailbox it names belongs to another organisation"
	}
	return ""
}

// dropInvalidBooking is DropInvalid's part for the policy of m on its own
// (the bookers are checked against the others later).
func dropInvalidBooking(m Mailbox, note func(string, ...any)) *BookingPolicy {
	if !m.Resource() {
		note("mailbox %q: only rooms and equipment have a booking policy; removed", m.Address)
		return nil
	}
	p := *m.Booking
	if p.Type != ResourceRoom && p.Type != ResourceEquipment {
		note("mailbox %q: resource type not valid; it is a room", m.Address)
		p.Type = ResourceRoom
	}
	if p.Auto != "" && p.Auto != BookAccept && p.Auto != BookManual {
		note("mailbox %q: booking answer not valid; bookings wait for approval", m.Address)
		p.Auto = BookManual
	}
	if p.WindowDays < 0 || p.WindowDays > MaxWindowDays {
		note("mailbox %q: booking window not valid; the default is used", m.Address)
		p.WindowDays = 0
	}
	if p.MaxMinutes < 0 || p.MaxMinutes > MaxBookingMinutes {
		note("mailbox %q: longest booking not valid; the default is used", m.Address)
		p.MaxMinutes = 0
	}
	if p.MaxBookedMinutes < 0 || p.MaxBookedMinutes > MaxBookingMinutes {
		note("mailbox %q: booked minutes per organiser not valid; the default is used", m.Address)
		p.MaxBookedMinutes = 0
	}
	if p.Capacity < 0 || p.Capacity > MaxCapacity {
		note("mailbox %q: capacity not valid; removed", m.Address)
		p.Capacity = 0
	}
	if len(p.Bookers) > 0 {
		had := len(p.Bookers)
		kept := make([]string, 0, min(len(p.Bookers), MaxBookers))
		for _, b := range p.Bookers {
			switch {
			case !ValidStorageID(b) || slices.Contains(kept, b):
				note("mailbox %q: booker %q left out: not valid or listed twice", m.Address, b)
			case len(kept) == MaxBookers:
				note("mailbox %q: booker %q left out: more than %d", m.Address, b, MaxBookers)
			default:
				kept = append(kept, b)
			}
		}
		p.Bookers = kept
		if had > 0 && len(kept) == 0 {
			note("mailbox %q: no booker left; bookings wait for approval", m.Address)
			p.Auto = BookManual
		}
	}
	return &p
}
