package mcp

import (
	"context"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// Shared mailboxes and access to them (G3). Making a shared mailbox
// personal again needs a password, which never passes through an AI agent:
// that is done in the web interface. People share their own personal
// mailbox themselves, in their own settings; here access can only be taken
// away from it.

type setMailboxKindInput struct {
	ID           string `json:"id" jsonschema:"mailbox id from list_mailboxes"`
	Kind         string `json:"kind,omitempty" jsonschema:"shared turns a mailbox into a shared one, resource into a room or equipment whose calendar answers invitations from the organisation by itself (only when the mail server offers it). From a personal mailbox both remove its password and app passwords and sign out everyone signed in to it; people then use it with their own mailbox. A resource made shared loses its booking rules. Leave empty to keep the kind. Making it personal again needs a password and is done in the web interface"`
	KeepSentCopy *bool  `json:"keep_sent_copy,omitempty" jsonschema:"shared mailboxes only: true keeps a copy of the mail sent for it in its Sent folder; leave out to keep the setting"`
}

type setMailboxAccessInput struct {
	ID      string   `json:"id" jsonschema:"id of a shared mailbox from list_mailboxes"`
	Address string   `json:"address" jsonschema:"address of a personal mailbox of the same organisation that gets access"`
	Rights  []string `json:"rights" jsonschema:"what it may do: read (folders and messages, with its own read state), write (flags, moving, deleting, folders; includes read), manage (filters and out-of-office of the shared mailbox), send-as (send with the shared address as sender), send-on-behalf (send for the shared address, showing who sent it)"`
}

type removeMailboxAccessInput struct {
	ID        string `json:"id" jsonschema:"id of the mailbox from list_mailboxes"`
	GranteeID string `json:"grantee_id" jsonschema:"mailbox_id of the mailbox losing access, from shared_with"`
}

type bookingInfo struct {
	Type             string   `json:"type" jsonschema:"room or equipment"`
	Auto             string   `json:"auto" jsonschema:"accept: a free time is booked at once; manual: it waits until someone with write access to the resource accepts or declines it in its calendar (they get a notice by mail)"`
	Bookers          []string `json:"bookers" jsonschema:"addresses of the personal or shared mailboxes that may book it; empty means everyone of the organisation. A shared mailbox listed lets everyone with write access book for it from its calendar"`
	WindowDays       int      `json:"window_days" jsonschema:"how many days ahead it can be booked (1 to 730)"`
	MaxMinutes       int      `json:"max_minutes" jsonschema:"longest single booking in minutes"`
	MaxBookedMinutes int      `json:"max_booked_minutes" jsonschema:"most minutes one organiser may have booked within the window"`
	Capacity         int      `json:"capacity" jsonschema:"people a room holds, for information; 0 when not given"`
}

type setResourceBookingInput struct {
	ID               string   `json:"id" jsonschema:"id of a room or equipment from list_mailboxes"`
	Type             string   `json:"type" jsonschema:"room or equipment"`
	Auto             string   `json:"auto,omitempty" jsonschema:"accept (the default): a free time is booked at once; manual: bookings wait for someone with write access to the resource"`
	Bookers          []string `json:"bookers,omitempty" jsonschema:"addresses of personal or shared mailboxes of the organisation that may book it; empty: everyone of the organisation. Replaces the list"`
	WindowDays       int      `json:"window_days,omitempty" jsonschema:"how many days ahead it can be booked, 1 to 730; 0 or missing: 365"`
	MaxMinutes       int      `json:"max_minutes,omitempty" jsonschema:"longest single booking in minutes; 0 or missing: 480"`
	MaxBookedMinutes int      `json:"max_booked_minutes,omitempty" jsonschema:"most minutes one organiser may have booked within the window; 0 or missing: 2400"`
	Capacity         int      `json:"capacity,omitempty" jsonschema:"people a room holds, for information"`
}

func addSharingTools(s *sdk.Server, p *panel.Service) {
	add(s, &sdk.Tool{
		Name:  "set_mailbox_kind",
		Title: "Make a mailbox shared or a room or equipment",
		Description: "Turn a mailbox into a shared mailbox (for example info@ or support@ that several people read with " +
			"their own sign-in) or into a room or equipment that people of the organisation book by inviting it, and choose " +
			"whether a shared mailbox keeps a copy of the mail sent for it. Making a personal mailbox shared or a resource " +
			"removes its password and app passwords and signs out everyone using it; only call it when the user asked " +
			"for it. Give people access with set_mailbox_access (write access lets them approve and cancel bookings) and set " +
			"the booking rules with set_resource_booking. Returns the mailbox.",
		Annotations: annotations("Make a mailbox shared or a room or equipment", false, true, true),
	}, func(ctx context.Context, c call, in setMailboxKindInput) (mailboxOutput, error) {
		var m panel.Mailbox
		var err error
		if in.Kind != "" {
			if in.Kind != "shared" && in.Kind != "resource" {
				return mailboxOutput{}, plainError("only kind shared or resource can be set here: making a mailbox personal needs a password, which is set in the web interface")
			}
			if m, err = p.SetMailboxKind(ctx, c.actor, in.ID, in.Kind, ""); err != nil && panel.KindOf(err) != panel.NotSynced {
				return mailboxOutput{}, err
			}
		}
		if in.KeepSentCopy != nil {
			m, err = p.SetMailboxKeepSentCopy(ctx, c.actor, in.ID, *in.KeepSentCopy)
		} else if in.Kind == "" {
			m, err = p.MailboxOf(ctx, c.actor, in.ID)
		}
		return mailboxOutput{mailboxInfoOf(m)}, err
	})

	add(s, &sdk.Tool{
		Name:  "set_resource_booking",
		Title: "Set the booking rules of a room or equipment",
		Description: "Set who may book a room or equipment and how its calendar answers invitations from the organisation: " +
			"at once or after approval, how far ahead, the longest booking and the minutes one organiser may hold. Invitations " +
			"that collide with another booking or break a rule are declined as a whole. Returns the resource.",
		Annotations: annotations("Set the booking rules of a room or equipment", false, true, true),
	}, func(ctx context.Context, c call, in setResourceBookingInput) (mailboxOutput, error) {
		m, err := p.SetResourceBooking(ctx, c.actor, in.ID, panel.BookingInput{Type: in.Type, Auto: in.Auto, Bookers: in.Bookers,
			WindowDays: in.WindowDays, MaxMinutes: in.MaxMinutes, MaxBookedMinutes: in.MaxBookedMinutes, Capacity: in.Capacity})
		return mailboxOutput{mailboxInfoOf(m)}, err
	})

	add(s, &sdk.Tool{
		Name:  "set_mailbox_access",
		Title: "Give access to a shared mailbox",
		Description: "Give a personal mailbox of the same organisation access to a shared mailbox, or change what it may do. " +
			"Its owner then sees the shared mailbox's folders under Shared/<address> in their mail program and, with send-as " +
			"or send-on-behalf, can send for it. Returns the shared mailbox with everyone who has access.",
		Annotations: annotations("Give access to a shared mailbox", false, false, true),
	}, func(ctx context.Context, c call, in setMailboxAccessInput) (mailboxOutput, error) {
		m, err := p.SetMailboxGrant(ctx, c.actor, in.ID, in.Address, in.Rights)
		return mailboxOutput{mailboxInfoOf(m)}, err
	})

	add(s, &sdk.Tool{
		Name:  "remove_mailbox_access",
		Title: "Take access to a mailbox away",
		Description: "Take away a mailbox's access to a shared mailbox, or to a personal mailbox its owner shared. Mail programs " +
			"that have one of its folders open are disconnected. Returns the mailbox.",
		Annotations: annotations("Take access to a mailbox away", false, true, true),
	}, func(ctx context.Context, c call, in removeMailboxAccessInput) (mailboxOutput, error) {
		m, err := p.RemoveMailboxGrant(ctx, c.actor, in.ID, in.GranteeID)
		return mailboxOutput{mailboxInfoOf(m)}, err
	})
}
