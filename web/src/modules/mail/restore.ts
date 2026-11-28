import { formatBytes } from './rules.ts'
import type { MailRestore } from './types.ts'

export const RESTORE_FOLDER_MAX = 100
// Folders from the backup go below the new folder, within 255 bytes in all.
const RESTORE_FOLDER_MAX_BYTES = 200

// The new folder is named after today's date in the person's own time zone.
export function defaultRestoreFolder(now: Date): string {
  const pad = (n: number) => String(n).padStart(2, '0')
  return `Restored ${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`
}

export function validateRestoreFolder(name: string): string | null {
  const value = name.trim()
  if (!value) return 'Enter a name for the new folder.'
  if (value.includes('/')) return 'The name can’t contain “/”.'
  if (/[*%]/.test(value) || [...value].some((c) => c.charCodeAt(0) < 0x20 || c.charCodeAt(0) === 0x7f)) {
    return 'The name can’t contain “*”, “%” or control characters.'
  }
  if (value.toUpperCase() === 'INBOX') return 'Choose another name than INBOX.'
  if ([...value].length > RESTORE_FOLDER_MAX) return `Use at most ${RESTORE_FOLDER_MAX} characters.`
  if (new TextEncoder().encode(value).length > RESTORE_FOLDER_MAX_BYTES) return 'Use a shorter name.'

  return null
}

export function restoreActive(restore: Pick<MailRestore, 'finished_at'> | null): boolean {
  return restore !== null && !restore.finished_at
}

type Tone = 'positive' | 'neutral' | 'warning'

export function restoreState(restore: Pick<MailRestore, 'state' | 'folder'>): {
  label: string
  tone: Tone
} {
  switch (restore.state) {
    case 'fetching':
      return { label: 'Fetching from the backup', tone: 'neutral' }
    case 'handover':
      return { label: 'Handing over to the mail server', tone: 'neutral' }
    case 'importing':
      return { label: 'Putting the mail back', tone: 'neutral' }
    case 'done':
      return { label: 'Restored', tone: 'positive' }
    case 'failed':
      return { label: 'Failed', tone: 'warning' }
    case 'cancelled':
      return { label: 'Cancelled', tone: 'neutral' }
  }
  return { label: restore.state, tone: 'neutral' }
}

function count(n: number, one: string, many: string): string {
  return `${n.toLocaleString('en')} ${n === 1 ? one : many}`
}

export function restoreSentence(r: MailRestore): string {
  switch (r.state) {
    case 'fetching':
      return r.fetched
        ? `${count(r.fetched, 'message', 'messages')} fetched (${formatBytes(r.fetched_bytes)}).`
        : 'Reading the backup…'
    case 'handover':
      return `${formatBytes(r.sent)} of ${formatBytes(r.size)} handed over.`
    case 'importing':
      return r.messages
        ? `${(r.copied + r.skipped + r.failed).toLocaleString('en')} of ${count(r.messages, 'message', 'messages')} put into “${r.folder}”.`
        : 'The mail server is reading the mail.'
  }
  const parts: string[] = []
  if (r.copied || r.state === 'done') parts.push(`${count(r.copied, 'message', 'messages')} put into “${r.folder}”`)
  if (r.skipped) parts.push(`${r.skipped.toLocaleString('en')} already there`)
  if (r.failed) parts.push(`${r.failed.toLocaleString('en')} could not be restored`)
  return parts.length ? `${parts.join(' · ')}.` : ''
}

// restoreShare is how far a restore got (0 to 100), or null while unknown.
export function restoreShare(r: MailRestore): number | null {
  if (r.state === 'handover' && r.size > 0) return Math.min(100, Math.round((r.sent / r.size) * 100))
  if (r.state === 'importing' && r.messages > 0) {
    return Math.min(100, Math.round(((r.copied + r.skipped + r.failed) / r.messages) * 100))
  }
  return null
}
