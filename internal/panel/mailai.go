package panel

import "context"

// Whether mailboxes may be used from AI programs (G7): the domain owner
// decides per domain and per mailbox, allowed by default. The mail service
// refuses a mailbox when either is off (config.Domain.NoMCP,
// config.Mailbox.NoMCP).

func mayUseAIDetail(allowed bool) string {
	if allowed {
		return "allowed"
	}
	return "turned off"
}

// SetMailDomainMayUseAI allows or forbids using the domain's mailboxes from
// AI programs, and returns the domain.
func (s *Service) SetMailDomainMayUseAI(ctx context.Context, a Actor, domain string, allowed bool) (MailDomain, error) {
	md, err := s.visibleMailDomain(ctx, a, domain)
	if err != nil {
		return MailDomain{}, err
	}
	if err := needMailWrite(a); err != nil {
		return MailDomain{}, err
	}
	if md.NoMCP == !allowed {
		return s.mailDomainViewFor(ctx, a, md)
	}
	if err := s.store.SetMailDomainNoMCP(ctx, md.Domain, !allowed); err != nil {
		return MailDomain{}, storeError(err)
	}
	s.record(ctx, a, "mail.domain.may-use-ai", md.Domain, mayUseAIDetail(allowed))
	md.NoMCP = !allowed
	v, err := s.mailDomainViewFor(ctx, a, md)
	if err != nil {
		return MailDomain{}, err
	}
	return v, s.mailChanged(ctx, md.Domain)
}

// SetMailboxMayUseAI allows or forbids using the mailbox from AI programs,
// and returns the mailbox.
func (s *Service) SetMailboxMayUseAI(ctx context.Context, a Actor, id string, allowed bool) (view Mailbox, _ error) {
	defer s.offerMailboxExclusion(ctx, a, &view)
	m, err := s.visibleMailbox(ctx, a, id)
	if err != nil {
		return Mailbox{}, err
	}
	if err := needMailWrite(a); err != nil {
		return Mailbox{}, err
	}
	if m.NoMCP == !allowed {
		return s.mailboxWithSharing(ctx, m, s.mailUsage(ctx))
	}
	if err := s.store.SetMailboxNoMCP(ctx, m.ID, !allowed); err != nil {
		return Mailbox{}, storeError(err)
	}
	s.record(ctx, a, "mail.mailbox.may-use-ai", m.LocalPart+"@"+m.Domain, mayUseAIDetail(allowed))
	m.NoMCP = !allowed
	v, err := s.mailboxWithSharing(ctx, m, s.mailUsage(ctx))
	if err != nil {
		return Mailbox{}, err
	}
	return v, s.mailChanged(ctx, m.Domain)
}
