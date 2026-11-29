// Texts and checks for sharing calendars and address books (CollectionShareDialog, CalendarsSection).
import { validatePersonAddress } from '../shared/sharing/index.ts'
import type { CollectionKind, CollectionShare, ReceivedCollection, ShareAccess } from './api.ts'

export const ACCESSES: readonly ShareAccess[] = ['read', 'read-write']

export const ACCESS_LABEL: Record<ShareAccess, string> = {
  read: 'Can view',
  'read-write': 'Can view and change',
}

// One line about who a calendar or address book is shared with.
export function sharedWithText(shares: readonly CollectionShare[]): string {
  if (shares.length === 0) return 'Only you'
  if (shares.length === 1) return `Shared with ${shareName(shares[0])}`
  return `Shared with ${shares.length} people`
}

export function shareName(share: Pick<CollectionShare, 'address' | 'display_name'>): string {
  if (!share.address) return 'A removed mailbox'
  return share.display_name ? `${share.display_name} (${share.address})` : share.address
}

export const NOT_IN_EFFECT_HINT =
  'Not in effect: this mailbox is no longer one of your organisation’s people. It works again if that changes.'

// Why an address can't be added to the list, or null.
export function addShareError(value: string, own: string, list: readonly Pick<CollectionShare, 'address'>[]): string | null {
  const problem = validatePersonAddress(value)
  if (problem) return problem
  const address = value.trim().toLowerCase()
  if (address === own.toLowerCase()) return 'Enter the address of someone else.'
  if (list.some((share) => share.address.toLowerCase() === address)) return `${address} is in the list already.`
  return null
}

export function whatText(kind: CollectionKind): string {
  return kind === 'calendar' ? 'calendar' : 'address book'
}

// Where the person finds a received calendar or address book, and who it is from.
export function receivedFromText(item: Pick<ReceivedCollection, 'owner_address' | 'owner_display_name'>): string {
  return item.owner_display_name ? `From ${item.owner_display_name} (${item.owner_address})` : `From ${item.owner_address}`
}

// The people to suggest: not the person, not those in the list already.
export function suggestions<T extends { address: string }>(people: readonly T[], own: string, list: readonly { address: string }[]): T[] {
  const taken = new Set([own.toLowerCase(), ...list.map((share) => share.address.toLowerCase())])
  return people.filter((person) => !taken.has(person.address.toLowerCase()))
}
