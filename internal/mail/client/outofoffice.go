package client

import (
	"context"
	"errors"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/rules"
	"github.com/danielgtmn/ownpanel/internal/mail/server"
)

// OutOfOffice is a mailbox's out-of-office reply (the simple settings of
// G2).
type OutOfOffice struct {
	Enabled bool
	Subject string
	Text    string
	// Start and End are dates (YYYY-MM-DD), "" for open.
	Start string
	End   string
	// Zone is the offset the dates are in ("+0100"), "" for the server's.
	Zone string
	// Days between two replies to the same sender.
	Days int
	// On: enabled and within its dates now (read only).
	On bool
	// HandWritten: the filters were written in a mail program; the reply
	// cannot be changed here (read only).
	HandWritten bool
}

func (c *Client) rules() (RulesBackend, error) {
	rb, ok := c.b.(RulesBackend)
	if !ok {
		return nil, ErrNotFound
	}
	return rb, nil
}

// rulesTarget is a mailbox whose out-of-office the caller may see or set:
// its own, or one it has the manage right on.
func (c *Client) rulesTarget(mailbox string) (target, error) {
	t, _, err := c.resolve(mailbox)
	if err != nil {
		return target{}, err
	}
	if err := t.need(config.Manage); err != nil {
		return target{}, err
	}
	return t, nil
}

func outOfOfficeView(mr config.MailRules, now time.Time) OutOfOffice {
	o := mr.OutOfOffice
	v := OutOfOffice{Enabled: o.Enabled, Subject: o.Subject, Text: o.Text, Start: o.Start, End: o.End, Zone: o.Zone,
		Days: o.Days, HandWritten: !mr.Managed}
	v.On = rules.Settings{OutOfOffice: o}.OutOfOfficeOn(now)
	return v
}

// OutOfOfficeOf reads a mailbox's out-of-office reply ("" for the own).
func (c *Client) OutOfOfficeOf(ctx context.Context, mailbox string) (OutOfOffice, error) {
	rb, err := c.rules()
	if err != nil {
		return OutOfOffice{}, err
	}
	t, err := c.rulesTarget(mailbox)
	if err != nil {
		return OutOfOffice{}, err
	}
	mr, err := rb.MailRules(ctx, t.sid())
	if errors.Is(err, server.ErrUnknownMailbox) {
		return OutOfOffice{}, ErrNotFound
	} else if err != nil {
		return OutOfOffice{}, err
	}
	return outOfOfficeView(mr, c.opts.Now()), nil
}

// SetOutOfOffice sets or clears (Enabled false) a mailbox's out-of-office
// reply. Filters written in a mail program are never replaced here
// (ErrHandWritten). A reply set for another mailbox records the caller as
// who set it, as the account page does.
func (c *Client) SetOutOfOffice(ctx context.Context, mailbox string, in OutOfOffice) (OutOfOffice, error) {
	rb, err := c.rules()
	if err != nil {
		return OutOfOffice{}, err
	}
	t, err := c.rulesTarget(mailbox)
	if err != nil {
		return OutOfOffice{}, err
	}
	o := config.OutOfOffice{Enabled: in.Enabled, Subject: in.Subject, Text: in.Text, Start: in.Start, End: in.End,
		Zone: in.Zone, Days: in.Days}
	if !in.Enabled {
		o = config.OutOfOffice{}
	} else if err := config.CheckOutOfOffice(&o); err != nil {
		return OutOfOffice{}, invalid("%s", err.Error())
	}
	if !t.own {
		o.SetBy, o.SetAt = c.g.Address, c.opts.Now().UTC().Truncate(time.Second)
	}
	mr, err := rb.UpdateRules(ctx, t.sid(), false, func(st *rules.Settings) error {
		st.OutOfOffice = o
		return nil
	})
	var inv *server.RulesInvalid
	switch {
	case errors.Is(err, server.ErrNotManaged):
		return OutOfOffice{}, ErrHandWritten
	case errors.As(err, &inv):
		return OutOfOffice{}, invalid("%s", inv.Error())
	case errors.Is(err, server.ErrUnknownMailbox):
		return OutOfOffice{}, ErrNotFound
	case err != nil:
		return OutOfOffice{}, err
	}
	return outOfOfficeView(mr, c.opts.Now()), nil
}
