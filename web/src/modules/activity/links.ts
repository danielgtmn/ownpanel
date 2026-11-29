import { registrableDomain } from '../../shared/families/index.ts'
import { hrefFor } from '../../shared/routing/index.ts'
import type { Activity } from './types.ts'

// Where the thing an entry names lives now, read from the action and its target alone. Entries
// that removed the thing link nowhere. DNS entries don't carry the account a domain is in, and
// redirects of single paths live on their site, so both go to the domain's overview, which
// links on to them.
export function activityLink({ action, target }: Pick<Activity, 'action' | 'target'>): string | null {
  if (!target || /\.(delete|release|disconnect)$/.test(action) || action === 'site.source-remove') return null
  const [area] = action.split('.')
  switch (area) {
    case 'site':
      return hrefFor('sites', target)
    case 'mail': {
      // A mail domain's own entries name the domain.
      if (action.startsWith('mail.domain.') || action === 'mail.records.set') return hrefFor('mail', target)
      // Mailbox and forwarding entries name an address, the mail service's reports one when it has it
      // (else an internal id, which has no page). Others name the mail server or a spam list.
      const addressed =
        action.startsWith('mail.mailbox.') || action.startsWith('mail.alias.') || action === 'mail.delivery.not-forwarded'
      const at = target.lastIndexOf('@')
      if (!addressed || at < 0 || at === target.length - 1) return null
      return hrefFor('mail', target.slice(at + 1))
    }
    case 'redirect':
    case 'dns': {
      if (action === 'dns.connect') return null
      const domain = registrableDomain(target.split('/')[0])
      return domain ? hrefFor('d', domain) : null
    }
    case 'user':
      return hrefFor('people')
    default:
      return null
  }
}

// The sentence split around where it names the target, so that part can be a link. `from` skips the
// actor at the start, whose name may contain the target's.
export function splitAtTarget(sentence: string, target: string, from = 0): [string, string, string] | null {
  const shown = target.startsWith('*@') ? `all other addresses @${target.slice(2)}` : target
  const at = sentence.indexOf(shown, from)
  if (!shown || at < 0) return null
  return [sentence.slice(0, at), shown, sentence.slice(at + shown.length)]
}
