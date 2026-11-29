// Package sched is the scheduling of calendars (wiki/Groupware-Architecture.md,
// G5a): what the server sends when an organiser or an attendee changes an
// event (RFC 6638 implicit scheduling, carried out by iMIP, RFC 6047, with
// the messages of iTIP, RFC 5546), what an attendee's reply changes in the
// organiser's copy, and busy times (free/busy).
//
// This package decides and builds; package dav calls it on PUT and DELETE
// and sends through the submission pipeline, package deliver hands it
// replies that arrive by mail. Every calendar it reads is untrusted: sizes
// are bounded by the callers (davobj.MaxObjectBytes), values that end up in
// mail headers are cleaned of line breaks and control characters, and a
// reply changes nothing but one attendee's participation.
package sched

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
)

// Limits.
const (
	// MaxAttendees is the most attendees of an event the server schedules.
	MaxAttendees = 100
	// MaxChanges is how many changes of one event per ChangeWindow send
	// mail; further ones are stored without (SCHEDULE-STATUS 5.1).
	MaxChanges   = 5
	ChangeWindow = time.Minute
	// MaxFreeBusyRecipients is the most recipients of one free/busy
	// question.
	MaxFreeBusyRecipients = 100
	// MaxFreeBusyRange is the longest time one free/busy question covers;
	// longer ones are cut.
	MaxFreeBusyRange = 366 * 24 * time.Hour
)

// Status codes of SCHEDULE-STATUS and REQUEST-STATUS (RFC 5546 section
// 3.6, RFC 6638 section 3.2.9).
const (
	StatusSent         = "1.1" // handed to the queue for the outside
	StatusDelivered    = "1.2" // delivered to a mailbox here
	StatusSuccess      = "2.0"
	StatusInvalidUser  = "3.7"
	StatusNoAuthority  = "3.8"
	StatusNotDelivered = "5.1"
	StatusNoScheduling = "5.3"
)

// Methods of iTIP.
const (
	MethodRequest = "REQUEST"
	MethodCancel  = "CANCEL"
	MethodReply   = "REPLY"
)

// Parameters of scheduling (RFC 6638 section 7) and the server's own one
// for the time of the last reply applied.
const (
	ParamScheduleAgent  = "SCHEDULE-AGENT"
	ParamScheduleStatus = "SCHEDULE-STATUS"
	ParamForceSend      = "SCHEDULE-FORCE-SEND"
	ParamPartStat       = "PARTSTAT"
	paramReplyStamp     = "X-OWNPANEL-REPLY-STAMP"
	// paramNotInvited marks an attendee added by someone who could not
	// send in the organiser's name (a share holder): never mailed until the
	// organiser sends to them on purpose (SCHEDULE-FORCE-SEND=REQUEST).
	paramNotInvited = "X-OWNPANEL-NOT-INVITED"
	paramPrefixOwn  = "X-OWNPANEL-"
	// propReplyOverride marks an override of the organiser's copy the
	// server made for an answer to one occurrence (G5b-1b).
	propReplyOverride = "X-OWNPANEL-REPLY-OVERRIDE"
)

// MaxReplyOverrides is the most overrides the server makes in one event
// for answers to single occurrences; beyond it such answers are not
// applied.
const MaxReplyOverrides = 100

// marked tells whether a component is an override the server made for an
// answer to one occurrence.
func marked(c *ical.Component) bool { return c.Props.Get(propReplyOverride) != nil }

const stampFormat = "20060102T150405Z"

// Address is the mail address of a calendar user address ("mailto:…",
// case of the scheme ignored), normalised; "" when it is no mailto address
// or not a valid address.
func Address(v string) string {
	v = strings.TrimSpace(v)
	if len(v) < 7 || !strings.EqualFold(v[:7], "mailto:") {
		return ""
	}
	a := directory.Normalize(v[7:])
	if !config.ValidAddress(a) {
		return ""
	}
	return a
}

// Addresses are the calendar user addresses of a mailbox: its own address
// and the aliases that lead to it alone (not the catch-all, not a group
// such as all@ that also reaches others: an invitation to a group is not
// the member's own, and the member may not organise or answer as the
// group).
func Addresses(dir *directory.Directory, m *config.Mailbox) []string {
	return addresses(dir, m, true)
}

// DirectoryAddresses are Addresses without the aliases hidden from the
// directory (what others may find).
func DirectoryAddresses(dir *directory.Directory, m *config.Mailbox) []string {
	return addresses(dir, m, false)
}

func addresses(dir *directory.Directory, m *config.Mailbox, hidden bool) []string {
	out := []string{m.Address}
	for _, a := range dir.Config().Aliases {
		if a.Address == m.Address || !hidden && a.HideFromDirectory {
			continue
		}
		if b := mailboxOf(dir, a.Address); b != nil && b.StorageID == m.StorageID {
			out = append(out, a.Address)
		}
	}
	return out
}

// events are the events and tasks of a calendar object.
func events(cal *ical.Calendar) []*ical.Component {
	var out []*ical.Component
	for _, c := range cal.Children {
		if c.Name == davobj.CompEvent || c.Name == davobj.CompToDo {
			out = append(out, c)
		}
	}
	return out
}

// master is the component without RECURRENCE-ID, else the first one.
func master(cal *ical.Calendar) *ical.Component {
	ev := events(cal)
	for _, c := range ev {
		if c.Props.Get(ical.PropRecurrenceID) == nil {
			return c
		}
	}
	if len(ev) > 0 {
		return ev[0]
	}
	return nil
}

// UID is the UID of a calendar object.
func UID(cal *ical.Calendar) string {
	if m := master(cal); m != nil {
		if p := m.Props.Get(ical.PropUID); p != nil {
			return p.Value
		}
	}
	return ""
}

// Organizer is the organiser's address of a calendar object and its
// property ("" and nil when there is none).
func Organizer(cal *ical.Calendar) (string, *ical.Prop) {
	for _, c := range events(cal) {
		if p := c.Props.Get(ical.PropOrganizer); p != nil {
			return Address(p.Value), p
		}
	}
	return "", nil
}

// serverAgent tells whether the server schedules for a calendar user
// (SCHEDULE-AGENT absent or SERVER).
func serverAgent(p *ical.Prop) bool {
	a := strings.ToUpper(p.Params.Get(ParamScheduleAgent))
	return a == "" || a == "SERVER"
}

func seqOf(c *ical.Component) int {
	if p := c.Props.Get(ical.PropSequence); p != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(p.Value)); err == nil && n >= 0 {
			return n
		}
	}
	return 0
}

func maxSeq(cal *ical.Calendar) int {
	n := 0
	for _, c := range events(cal) {
		n = max(n, seqOf(c))
	}
	return n
}

func setSeq(c *ical.Component, n int) {
	p := ical.NewProp(ical.PropSequence)
	p.Value = strconv.Itoa(n)
	c.Props.Set(p)
}

// Cancelled tells whether a calendar object's event is cancelled as a
// whole.
func Cancelled(cal *ical.Calendar) bool {
	m := master(cal)
	return m != nil && m.Props.Get(ical.PropRecurrenceID) == nil && strings.EqualFold(propText(m, ical.PropStatus), "CANCELLED")
}

func propText(c *ical.Component, name string) string {
	if p := c.Props.Get(name); p != nil {
		return strings.TrimSpace(p.Value)
	}
	return ""
}

// partStat is the PARTSTAT of an attendee property (NEEDS-ACTION when
// absent).
func partStat(p *ical.Prop) string {
	if v := strings.ToUpper(strings.TrimSpace(p.Params.Get(ParamPartStat))); v != "" {
		return v
	}
	return "NEEDS-ACTION"
}

var tokenRe = regexp.MustCompile(`^[A-Z][A-Z0-9-]{0,39}$`)

// attendeeIn returns the ATTENDEE of c with address addr, or nil.
func attendeeIn(c *ical.Component, addr string) *ical.Prop {
	list := c.Props[ical.PropAttendee]
	for i := range list {
		if Address(list[i].Value) == addr {
			return &list[i]
		}
	}
	return nil
}

// clone copies a calendar.
func clone(cal *ical.Calendar) *ical.Calendar {
	return &ical.Calendar{Component: cloneComp(cal.Component)}
}

func cloneComp(c *ical.Component) *ical.Component {
	n := &ical.Component{Name: c.Name, Props: make(ical.Props, len(c.Props))}
	for name, list := range c.Props {
		cp := make([]ical.Prop, len(list))
		for i, p := range list {
			params := make(ical.Params, len(p.Params))
			for k, v := range p.Params {
				params[k] = append([]string(nil), v...)
			}
			cp[i] = ical.Prop{Name: p.Name, Params: params, Value: p.Value}
		}
		n.Props[name] = cp
	}
	for _, ch := range c.Children {
		n.Children = append(n.Children, cloneComp(ch))
	}
	return n
}

// SetStatus sets SCHEDULE-STATUS on the attendees of cal whose addresses
// are in statuses; it tells whether anything changed.
func SetStatus(cal *ical.Calendar, statuses map[string]string) bool {
	changed := false
	for _, c := range events(cal) {
		list := c.Props[ical.PropAttendee]
		for i := range list {
			st, ok := statuses[Address(list[i].Value)]
			if !ok || list[i].Params.Get(ParamScheduleStatus) == st && len(list[i].Params.Values(ParamScheduleStatus)) == 1 {
				continue
			}
			list[i].Params.Set(ParamScheduleStatus, st)
			changed = true
		}
	}
	return changed
}

// clean leaves out what never leaves the server in a message: the
// scheduling parameters (RFC 6638 section 7), the server's own parameters
// and properties, and the organiser's alarms.
func clean(c *ical.Component) {
	for name, list := range c.Props {
		if strings.HasPrefix(strings.ToUpper(name), paramPrefixOwn) {
			delete(c.Props, name)
			continue
		}
		sched := name == ical.PropOrganizer || name == ical.PropAttendee
		for i := range list {
			for k := range list[i].Params {
				if strings.HasPrefix(k, paramPrefixOwn) || sched && (k == ParamScheduleAgent || k == ParamScheduleStatus || k == ParamForceSend) {
					delete(list[i].Params, k)
				}
			}
		}
	}
	kids := c.Children[:0]
	for _, ch := range c.Children {
		if ch.Name != ical.CompAlarm {
			kids = append(kids, ch)
		}
	}
	c.Children = kids
}

// newMessage is an iTIP calendar of method with comps (copied and cleaned)
// and the time zones of src.
func newMessage(method string, src *ical.Calendar, comps []*ical.Component, now time.Time) *ical.Calendar {
	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropVersion, "2.0")
	cal.Props.SetText(ical.PropProductID, davobj.ProdID)
	cal.Props.SetText(ical.PropMethod, method)
	for _, c := range src.Children {
		if c.Name == ical.CompTimezone {
			cal.Children = append(cal.Children, cloneComp(c))
		}
	}
	for _, c := range comps {
		n := cloneComp(c)
		clean(n)
		stamp := ical.NewProp(ical.PropDateTimeStamp)
		stamp.Value = now.UTC().Format(stampFormat)
		n.Props.Set(stamp)
		cal.Children = append(cal.Children, n)
	}
	return cal
}

// Encode writes a calendar.
func Encode(cal *ical.Calendar) []byte { return davobj.EncodeCalendar(cal) }
