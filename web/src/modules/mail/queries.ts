// The keys of the data the e-mail pages load. One key always stands for the same answer, so two parts
// of a page that show the same data share it; tests fill them in with `setQueryData`.
type MailboxRef = { address: string }

export const mailKeys = {
  domains: ['mail', 'domains'] as const,
  domainSources: ['mail', 'domain-sources'] as const,
  domain: (domain: string) => ['mail', 'domains', domain] as const,
  mailboxes: (domain: string) => ['mail', 'domains', domain, 'mailboxes'] as const,
  aliases: (domain: string) => ['mail', 'domains', domain, 'aliases'] as const,
  records: (domain: string) => ['mail', 'domains', domain, 'records'] as const,
  status: ['mail', 'status'] as const,
  kinds: ['mail', 'mailbox-kinds'] as const,
  organisations: ['mail', 'organisations'] as const,
  appPasswords: (mailboxId: string) => ['mail', 'mailbox', mailboxId, 'app-passwords'] as const,
  rules: (mailboxId: string) => ['mail', 'mailbox', mailboxId, 'rules'] as const,
  imports: (mailbox: MailboxRef) => ['mail', 'mailbox', mailbox.address, 'imports'] as const,
  import: (mailbox: MailboxRef, id: string) => ['mail', 'mailbox', mailbox.address, 'imports', id] as const,
  restore: (mailbox: MailboxRef) => ['mail', 'mailbox', mailbox.address, 'restore'] as const,
  backups: (mailbox: MailboxRef) => ['mail', 'mailbox', mailbox.address, 'backups'] as const,
}
