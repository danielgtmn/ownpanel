package mcp

import (
	"context"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// Whether mailboxes may be used from AI programs (G7): the same operations
// as PUT /api/mail/domains/{domain}/may-use-ai and
// PUT /api/mail/mailboxes/{id}/may-use-ai.

type mailDomainAIAccessInput struct {
	Domain  string `json:"domain" jsonschema:"the mail domain, e.g. example.com"`
	Allowed bool   `json:"allowed" jsonschema:"true lets the domain's mailboxes be used from AI programs (the default); false turns it off for every mailbox of the domain"`
}

type mailboxAIAccessInput struct {
	ID      string `json:"id" jsonschema:"mailbox id from list_mailboxes"`
	Allowed bool   `json:"allowed" jsonschema:"true lets the mailbox be used from AI programs (the default); false turns it off"`
}

func addMailAIAccessTools(s *sdk.Server, p *panel.Service) {
	add(s, &sdk.Tool{
		Name:  "set_mail_domain_ai_access",
		Title: "Allow AI programs for a mail domain",
		Description: "Allow or forbid using the mailboxes of a mail domain from AI programs (assistants that read and organise " +
			"mail with an app password). Allowed by default; when off, no mailbox of the domain can be used that way, whatever " +
			"its own setting. Only call it with allowed false when the user asked for it. Safe to repeat. Returns the mail domain.",
		Annotations: annotations("Allow AI programs for a mail domain", false, false, true),
	}, func(ctx context.Context, c call, in mailDomainAIAccessInput) (mailDomainOutput, error) {
		d, err := p.SetMailDomainMayUseAI(ctx, c.actor, in.Domain, in.Allowed)
		return mailDomainOutput{mailDomainInfoOf(d)}, err
	})

	add(s, &sdk.Tool{
		Name:  "set_mailbox_ai_access",
		Title: "Allow AI programs for a mailbox",
		Description: "Allow or forbid using one mailbox from AI programs (assistants that read and organise mail with an app " +
			"password). Allowed by default; it also needs may_use_ai of the mailbox's mail domain. Only call it with allowed " +
			"false when the user asked for it. Safe to repeat. Returns the mailbox.",
		Annotations: annotations("Allow AI programs for a mailbox", false, false, true),
	}, func(ctx context.Context, c call, in mailboxAIAccessInput) (mailboxOutput, error) {
		m, err := p.SetMailboxMayUseAI(ctx, c.actor, in.ID, in.Allowed)
		return mailboxOutput{mailboxInfoOf(m)}, err
	})
}
