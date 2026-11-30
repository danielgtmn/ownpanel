import { formatDateTime, formatReleaseDate, parseReleaseDate } from '../../shared/format/index.ts'
import type { Activity } from './types.ts'

export const LIMITS = [50, 100, 200] as const

export function nextLimit(limit: number): number | null {
  return LIMITS.find((candidate) => candidate > limit) ?? null
}

type Entry = Pick<Activity, 'actor' | 'action' | 'target'>

function about(target: string, withTarget: (target: string) => string, without: string): string {
  return target ? withTarget(target) : without
}

const VIA_TOKEN = / via token (.+)$/

export function describeActor(actor: string): string {
  if (!actor) return 'Someone'
  const match = VIA_TOKEN.exec(actor)
  if (!match) return actor
  return `${actor.slice(0, match.index)} (with the access token “${match[1]}”)`
}

const ROLES: Record<string, string> = { admin: 'Administrator', member: 'Member' }

function describeRole(role: string): string {
  return ROLES[role] ?? role
}

const ACCOUNT_CHANGES: Record<string, string> = {
  'password changed': 'New password',
  'with e-mail address': 'With e-mail address',
  'e-mail address changed': 'New e-mail address',
  'e-mail address removed': 'E-mail address removed',
  'two-factor sign-in turned on': 'Two-factor sign-in turned on',
  'two-factor sign-in turned off': 'Two-factor sign-in turned off',
  'new backup codes': 'New backup codes',
  'with two-factor sign-in': 'With two-factor sign-in',
}

function describeAccountChange(part: string): string {
  return ACCOUNT_CHANGES[part] ?? part.replace(/^role (\w+)$/, (_, role: string) => `Role: ${describeRole(role)}`)
}

export function describeDetail({ action, detail }: Pick<Activity, 'action' | 'detail'>): string {
  if (!detail) return ''
  switch (action) {
    case 'site.publish':
    case 'site.publish-not-live':
    case 'site.make-live':
      return parseReleaseDate(detail) ? `Version from ${formatReleaseDate(detail)}` : detail
    case 'site.create':
    case 'site.domains':
      return `Domains: ${detail}`
    case 'site.source': {
      const match = /^(.+), branch (\S+), publish on push (on|off)$/.exec(detail)
      if (!match) return detail
      return `${match[1]}, branch ${match[2]}, ${match[3] === 'on' ? 'publish on push' : 'no publishing on push'}`
    }
    case 'user.create':
    case 'user.update':
    case 'account.email':
    case 'account.login':
    case 'account.two_factor':
      return detail.split(', ').map(describeAccountChange).join(' · ')
    case 'token.create': {
      const match = /^(read|write) access, (?:all sites|sites (.+))$/.exec(detail)
      if (!match) return detail
      const rights = match[1] === 'read' ? 'Read only' : 'Read and change'
      return `${rights} · ${match[2] ? `Only ${match[2]}` : 'All sites'}`
    }
    case 'setup':
      return ''
    case 'update.request': {
      const match = /^(\S+) to (\S+) \((stable|nightly)\)(, an older version)?$/.exec(detail)
      if (!match) return detail
      const channel = match[3] === 'nightly' ? 'Nightly builds' : 'Stable releases'
      return `From ${match[1]} to ${match[2]} · ${channel}${match[4] ? ' · Older version' : ''}`
    }
    case 'update.auto':
      return detail === 'off' ? 'Off' : `On: ${detail}`
    case 'update.result':
    case 'setup.complete':
      return detail.charAt(0).toUpperCase() + detail.slice(1)
    case 'settings.update':
      return detail.charAt(0).toUpperCase() + detail.slice(1).replaceAll('; ', ' · ')
    case 'site.upload-link': {
      const match = /^valid until (\S+?)(, not made live)?$/.exec(detail)
      if (!match) return detail
      return `Valid until ${formatDateTime(match[1])}${match[2] ? ' · Publishes without making it live' : ''}`
    }
    default:
      return detail
  }
}

export function describeActivity({ actor, action, target }: Entry): string {
  const who = describeActor(actor)
  switch (action) {
    case 'site.create':
      return about(target, (t) => `${who} created the site ${t}`, `${who} created a site`)
    case 'site.domains':
      return about(target, (t) => `${who} changed the domains of ${t}`, `${who} changed the domains of a site`)
    case 'site.publish':
      return about(target, (t) => `${who} published new files for ${t}`, `${who} published new files for a site`)
    case 'site.publish-not-live':
      return about(
        target,
        (t) => `${who} published new files for ${t} without making them live`,
        `${who} published new files for a site without making them live`,
      )
    case 'site.make-live':
      return about(target, (t) => `${who} made another version of ${t} live`, `${who} made another version of a site live`)
    case 'site.delete':
      return about(target, (t) => `${who} removed the site ${t}`, `${who} removed a site`)
    case 'site.source':
      return about(target, (t) => `${who} linked ${t} to a repository`, `${who} linked a site to a repository`)
    case 'site.source-remove':
      return about(target, (t) => `${who} unlinked ${t} from its repository`, `${who} unlinked a site from its repository`)
    case 'user.create':
      return about(target, (t) => `${who} added ${t}`, `${who} added a person`)
    case 'user.update':
      return about(target, (t) => `${who} changed the account of ${t}`, `${who} changed a person's account`)
    case 'user.delete':
      return about(target, (t) => `${who} removed ${t}`, `${who} removed a person`)
    case 'token.create':
      return about(target, (t) => `${who} created the access token ${t}`, `${who} created an access token`)
    case 'token.delete':
      return about(target, (t) => `${who} deleted the access token ${t}`, `${who} deleted an access token`)
    case 'account.password':
      return `${who} changed their password`
    case 'account.login':
      return `${who} signed in`
    case 'account.email':
      return `${who} changed their e-mail address`
    case 'account.two_factor':
      return `${who} changed their two-factor sign-in`
    case 'account.oauth_grant':
      return about(target, (t) => `${who} connected the program ${t}`, `${who} connected a program`)
    case 'account.oauth_revoke':
      return about(target, (t) => `${who} disconnected the program ${t}`, `${who} disconnected a program`)
    case 'setup':
      return `${who} set up the panel`
    case 'update.request':
      return `${who} started an update of the panel`
    case 'update.auto':
      return `${who} changed the automatic updates`
    case 'update.result':
      return 'An update of the panel finished'
    case 'setup.complete':
      return `${who} finished setting up the panel`
    case 'settings.update':
      return `${who} changed the settings`
    case 'site.upload-link':
      return about(target, (t) => `${who} created an upload link for ${t}`, `${who} created an upload link`)
    case 'redirect.create':
      return about(target, (t) => `${who} added a redirect from ${t}`, `${who} added a redirect`)
    case 'redirect.update':
      return about(target, (t) => `${who} changed the redirect from ${t}`, `${who} changed a redirect`)
    case 'redirect.delete':
      return about(target, (t) => `${who} removed the redirect from ${t}`, `${who} removed a redirect`)
    case 'dns.connect':
      return about(target, (t) => `${who} connected ${t}`, `${who} connected a domain provider`)
    case 'dns.disconnect':
      return about(target, (t) => `${who} disconnected ${t}`, `${who} disconnected a domain provider`)
    case 'dns.zone.create':
      return about(target, (t) => `${who} added the domain ${t}`, `${who} added a domain`)
    case 'dns.zone.delete':
      return about(target, (t) => `${who} removed the domain ${t}`, `${who} removed a domain`)
    case 'dns.record.set':
      return about(target, (t) => `${who} changed a DNS record of ${t}`, `${who} changed a DNS record`)
    case 'dns.record.delete':
      return about(target, (t) => `${who} deleted a DNS record of ${t}`, `${who} deleted a DNS record`)
    case 'dns.point':
      return about(target, (t) => `${who} pointed ${t} to this server`, `${who} pointed a domain to this server`)
    default:
      return about(target, (t) => `${who} made a change to ${t}`, `${who} made a change`)
  }
}
