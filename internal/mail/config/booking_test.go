package config

import (
	"slices"
	"strings"
	"testing"
)

// bookingConfig: sharingConfig with a room room@example.com that anna and
// the team may book.
func bookingConfig() *Config {
	c := sharingConfig()
	c.Mailboxes = append(c.Mailboxes, Mailbox{StorageID: sid('e'), Address: "room@example.com", Kind: KindResource,
		Grants:  []Grant{{StorageID: sid('a'), Rights: []string{RightWrite}}},
		Booking: &BookingPolicy{Type: ResourceRoom, Bookers: []string{sid('a'), sid('d')}, Capacity: 8}})
	return c
}

func TestBookingValidate(t *testing.T) {
	if err := bookingConfig().Validate(); err != nil {
		t.Fatalf("valid config refused: %v", err)
	}
	for name, mod := range map[string]func(c *Config){
		"policy on shared":   func(c *Config) { c.Mailboxes[3].Booking = &BookingPolicy{Type: ResourceRoom} },
		"policy on personal": func(c *Config) { c.Mailboxes[0].Booking = &BookingPolicy{Type: ResourceRoom} },
		"bad type":           func(c *Config) { c.Mailboxes[4].Booking.Type = "car" },
		"bad auto":           func(c *Config) { c.Mailboxes[4].Booking.Auto = "maybe" },
		"booker outside":     func(c *Config) { c.Mailboxes[4].Booking.Bookers = []string{sid('c')} },
		"booker missing":     func(c *Config) { c.Mailboxes[4].Booking.Bookers = []string{sid('z')} },
		"booker twice":       func(c *Config) { c.Mailboxes[4].Booking.Bookers = []string{sid('a'), sid('a')} },
		"booker is resource": func(c *Config) { c.Mailboxes[4].Booking.Bookers = []string{sid('e')} },
		"window too long":    func(c *Config) { c.Mailboxes[4].Booking.WindowDays = 731 },
		"negative minutes":   func(c *Config) { c.Mailboxes[4].Booking.MaxMinutes = -1 },
		"password":           func(c *Config) { c.Mailboxes[4].PasswordHash = testHash },
		"keeps sent copy":    func(c *Config) { c.Mailboxes[4].KeepSentCopy = true },
		"grant to resource": func(c *Config) {
			c.Mailboxes[3].Grants = append(c.Mailboxes[3].Grants, Grant{StorageID: sid('e'), Rights: []string{RightRead}})
		},
	} {
		c := bookingConfig()
		mod(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestBookingDropInvalid(t *testing.T) {
	c := bookingConfig()
	room := &c.Mailboxes[4]
	room.Booking.Type, room.Booking.WindowDays = "car", 5000
	room.Booking.Bookers = []string{sid('a'), sid('c'), "bad", sid('a')}
	room.PasswordHash = testHash
	c.Mailboxes[3].Booking = &BookingPolicy{Type: ResourceRoom}
	notes := c.DropInvalid()
	if err := c.Validate(); err != nil {
		t.Fatalf("after DropInvalid: %v\n%s", err, strings.Join(notes, "\n"))
	}
	r := c.Mailboxes[4]
	if r.Address != "room@example.com" || r.PasswordHash != "" || r.Booking.Type != ResourceRoom || r.Booking.WindowDays != 0 ||
		!slices.Equal(r.Booking.Bookers, []string{sid('a')}) || r.Booking.Auto != "" || c.Mailboxes[3].Booking != nil {
		t.Fatalf("room %+v %+v team %+v", r, r.Booking, c.Mailboxes[3].Booking)
	}

	// Leaving out every booker must not open the room to everyone.
	c = bookingConfig()
	c.Mailboxes[4].Booking.Bookers = []string{sid('c')}
	c.DropInvalid()
	if b := c.Mailboxes[4].Booking; len(b.Bookers) != 0 || b.Auto != BookManual {
		t.Fatalf("no bookers left: %+v", b)
	}
}

func TestBookingEffective(t *testing.T) {
	m := Mailbox{Kind: KindResource}
	p := m.Policy()
	if p.Type != ResourceRoom || p.Auto != BookAccept || p.WindowDays != 365 || p.MaxMinutes != 480 || p.MaxBookedMinutes != 2400 {
		t.Fatalf("defaults %+v", p)
	}
	if !m.NoSignIn() || !m.Resource() || m.Shared() {
		t.Fatal("kind helpers")
	}
}
