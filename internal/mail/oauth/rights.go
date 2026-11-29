// Package oauth lets programs connect to a mailbox by its address: the
// authorization server of the MCP endpoint (wiki/Groupware-Architecture.md,
// G7b).
package oauth

import "strings"

// Rights are what a person allowed a connected program to do with the
// mailbox (wiki/Groupware-Architecture.md, G7). They are stored with the
// grant and decided on the consent page, never taken from OAuth scopes.
// App passwords used as bearer tokens have AllRights.
type Rights uint8

const (
	// RightRead: list, search and read mail; always included.
	RightRead Rights = 1 << iota
	// RightOrganise: flags, moving, deleting, folders, drafts,
	// out-of-office.
	RightOrganise
	// RightSendInside: send to addresses of the mailbox's organisation.
	RightSendInside
	// RightSendOutside: send to anyone; implies RightSendInside.
	RightSendOutside

	AllRights = RightRead | RightOrganise | RightSendInside | RightSendOutside
)

// rightNames are the names in APIs and events, in this order.
var rightNames = []struct {
	r    Rights
	name string
}{
	{RightRead, "read"},
	{RightOrganise, "organise"},
	{RightSendInside, "send-inside"},
	{RightSendOutside, "send-outside"},
}

// Has tells whether every right of want is in r.
func (r Rights) Has(want Rights) bool { return r&want == want }

// Normalize adds what every grant has and what a right implies: read
// always, sending inside with sending outside. Unknown bits are dropped.
func (r Rights) Normalize() Rights {
	r = (r & AllRights) | RightRead
	if r.Has(RightSendOutside) {
		r |= RightSendInside
	}
	return r
}

// Names lists the rights by name.
func (r Rights) Names() []string {
	out := []string{}
	for _, n := range rightNames {
		if r.Has(n.r) {
			out = append(out, n.name)
		}
	}
	return out
}

// String is the names joined by ", " (logs).
func (r Rights) String() string { return strings.Join(r.Names(), ", ") }

// Describe says in words what the rights allow (events and the activity
// log): "read and organise mail and send mail to anyone".
func (r Rights) Describe() string {
	r = r.Normalize()
	s := "read"
	if r.Has(RightOrganise) {
		s += " and organise"
	}
	s += " mail"
	switch {
	case r.Has(RightSendOutside):
		s += " and send mail to anyone"
	case r.Has(RightSendInside):
		s += " and send mail within the organisation"
	}
	return s
}

// ParseRights reads names as Names writes them; ok is false for an
// unknown name. The result is normalized.
func ParseRights(names []string) (Rights, bool) {
	var r Rights
	for _, s := range names {
		found := false
		for _, n := range rightNames {
			if n.name == s {
				r |= n.r
				found = true
			}
		}
		if !found {
			return 0, false
		}
	}
	return r.Normalize(), true
}
