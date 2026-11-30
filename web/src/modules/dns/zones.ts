import type { DomainUse } from '../../shared/dns/index.ts'
import type { Zone, ZoneList, ZoneProblem } from './types.ts'

export function problemMessage(problem: ZoneProblem): string {
  const reason = problem.error.trim()
  const base = `Couldn't load the domains from ${problem.connection_name}.`
  return reason ? `${base} ${reason}` : base
}

export type ZoneRow = {
  key: string
  connectionId: string
  connectionName: string
  name: string
  readOnly: boolean
  uses: DomainUse[]
}

export type ZonesView = {
  rows: ZoneRow[]
  notices: { key: string; text: string }[]
}

export function describeZones(list: ZoneList): ZonesView {
  const rows = [...list.zones]
    .sort((a, b) => a.name.localeCompare(b.name) || a.connection_name.localeCompare(b.connection_name))
    .map((zone: Zone) => ({
      key: `${zone.connection_id}/${zone.name}`,
      connectionId: zone.connection_id,
      connectionName: zone.connection_name,
      name: zone.name,
      readOnly: zone.read_only,
      uses: zone.uses,
    }))
  const notices = list.problems.map((problem) => ({ key: problem.connection_id, text: problemMessage(problem) }))
  return { rows, notices }
}

// What the list of domains shows. Only domains in connected accounts are listed, so without one it says what
// connecting brings instead of promising the domains the sites and e-mail use.
export function zonesDescription(hasAccounts: boolean): string {
  return hasAccounts
    ? 'The domains in your connected accounts that you manage here or that your sites, redirects or e-mail use. Pick one to see and change its DNS records.'
    : 'Your domains show up here once you connect the account at the company that manages them.'
}

export function findZone(list: ZoneList, connectionId: string, name: string): Zone | undefined {
  return list.zones.find((zone) => zone.connection_id === connectionId && zone.name === name)
}

export function parseConnectionId(segment: string | undefined): string | null {
  return segment ? segment : null
}

export function normalizeZoneName(value: string): string {
  return value.trim().replace(/\.$/, '').toLowerCase()
}

// Why the domain can't be deleted from here, or null when it can (other people's things that use it are only known
// when the server answers).
export function deleteBlocked(
  zone: Pick<Zone, 'read_only' | 'uses'>,
  account: { name: string; provider: string; canWrite: boolean | null },
): string | null {
  if (zone.read_only) return `It is read only at ${account.provider}, so it can't be deleted here.`
  if (account.canWrite === false) return `The account ${account.name} may only read, so the domain can't be deleted here.`
  if (zone.uses.length > 0) return 'Remove what uses it first (see Used by).'
  return null
}

export function canConfirmDelete(typed: string, zone: string): boolean {
  const name = normalizeZoneName(zone)
  return name !== '' && normalizeZoneName(typed) === name
}

export function nameserverList(nameservers: string[] | null | undefined): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of nameservers ?? []) {
    const name = normalizeZoneName(raw)
    if (name && !seen.has(name)) {
      seen.add(name)
      out.push(name)
    }
  }
  return out
}


export function validateZoneName(value: string): string | null {
  const name = normalizeZoneName(value)
  if (!name) return 'Enter the domain, like example.com.'
  if (/^[a-z]+:\/\//i.test(name) || name.includes('/')) return 'Enter just the domain, like example.com, without https:// or a path.'
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(name) || name.includes(':')) return 'Enter a domain like example.com, not an IP address.'
  if (/[^ -~]/.test(name)) return 'This domain has special characters. Enter it in its xn-- form.'
  if (!/^(?=.{1,253}$)([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(name)) {
    return `"${value.trim()}" isn't a valid domain. Enter one like example.com.`
  }
  return null
}
