import { ALL_PARTS, type BackupPart, type BackupProgress, type BackupRun, type BackupRunPart, type BackupTarget, type Retention, type Schedule, type TargetSettings, type TargetType } from './api.ts'

export const DEFAULT_TIME = '03:00'
export const DEFAULT_ALERT_DAYS = 3
export const MAX_ALERT_DAYS = 365
export const MAX_KEEP = 1000
export const DEFAULT_RETENTION: Retention = { last: 0, daily: 7, weekly: 4, monthly: 6 }

export type Provider = 'storagebox' | 'sftp' | 's3'

export const PROVIDERS: Record<Provider, { label: string; description: string; type: TargetType }> = {
  storagebox: {
    label: 'Hetzner Storage Box',
    description: 'Affordable storage space at Hetzner, separate from your server.',
    type: 'sftp',
  },
  sftp: {
    label: 'Another server you can sign in to',
    description: 'Any server or storage you reach with a user name and password or key, like a NAS.',
    type: 'sftp',
  },
  s3: {
    label: 'Cloud storage bucket',
    description: 'Amazon S3, Hetzner Object Storage, Backblaze B2, MinIO and others that work the same way.',
    type: 's3',
  },
}

export type Draft = {
  provider: Provider
  name: string
  // Server you sign in to
  host: string
  port: string
  user: string
  auth: 'password' | 'key'
  password: string
  privateKey: string
  passphrase: string
  hostKeys: string
  folder: string
  // Cloud storage
  endpoint: string
  region: string
  bucket: string
  prefix: string
  pathStyle: boolean
  accessKeyId: string
  secretAccessKey: string
}

export type DraftErrors = Partial<Record<keyof Draft | 'form', string>>

export function emptyDraft(provider: Provider = 'storagebox'): Draft {
  return {
    provider,
    name: '',
    host: '',
    port: provider === 'storagebox' ? '23' : '22',
    user: '',
    auth: 'password',
    password: '',
    privateKey: '',
    passphrase: '',
    hostKeys: '',
    folder: '',
    endpoint: '',
    region: '',
    bucket: '',
    prefix: '',
    pathStyle: false,
    accessKeyId: '',
    secretAccessKey: '',
  }
}

function splitAddr(addr: string): { host: string; port: string } {
  const bracket = /^\[(.+)\]:(\d+)$/.exec(addr)
  if (bracket) return { host: bracket[1], port: bracket[2] }
  const colon = addr.lastIndexOf(':')
  if (colon > 0 && addr.indexOf(':') === colon) return { host: addr.slice(0, colon), port: addr.slice(colon + 1) }
  return { host: addr, port: '22' }
}

export function draftFromTarget(target: BackupTarget): Draft {
  const s = target.settings
  if (target.type === 's3') {
    return {
      ...emptyDraft('s3'),
      name: target.name,
      endpoint: s.endpoint ?? '',
      region: s.region ?? '',
      bucket: s.bucket ?? '',
      prefix: s.prefix ?? '',
      pathStyle: s.path_style ?? false,
      accessKeyId: s.access_key_id ?? '',
    }
  }
  const { host, port } = splitAddr(s.addr ?? '')
  const provider: Provider = /\.your-storagebox\.de$/i.test(host) ? 'storagebox' : 'sftp'
  return {
    ...emptyDraft(provider),
    name: target.name,
    host,
    port,
    user: s.user ?? '',
    auth: (target.credentials_set ?? []).includes('private_key') ? 'key' : 'password',
    hostKeys: (s.host_keys ?? []).join('\n'),
    folder: s.root ?? '',
  }
}

export function storageBoxHost(user: string): string {
  const name = user.trim().split('-')[0]
  return name ? `${name}.your-storagebox.de` : 'u12345.your-storagebox.de'
}

function cleanLines(text: string): string[] {
  return text
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line !== '' && !line.startsWith('#'))
}

// stored: the secrets already saved for the place being changed (credentials_set),
// or null for a new place. Secrets left empty keep the stored ones, so only a
// sign-in method without a stored secret needs one.
export function validateDraft(draft: Draft, stored: string[] | null): DraftErrors {
  const editing = stored !== null
  const errors: DraftErrors = {}
  if (!draft.name.trim()) errors.name = 'Give this place a name.'
  else if (draft.name.trim().length > 100) errors.name = 'Use at most 100 characters.'
  if (draft.provider === 's3') {
    if (draft.endpoint.trim() && !/^https?:\/\/[^\s/]+\/?$/i.test(draft.endpoint.trim())) {
      errors.endpoint = 'Enter the address only, like https://fsn1.your-objectstorage.com.'
    } else if (/^http:\/\//i.test(draft.endpoint.trim()) && !/^http:\/\/(localhost|127\.0\.0\.1|\[::1\])(:\d+)?\/?$/i.test(draft.endpoint.trim())) {
      errors.endpoint = 'The address must start with https://.'
    }
    if (!draft.region.trim()) errors.region = 'Enter the region.'
    if (!draft.bucket.trim()) errors.bucket = 'Enter the name of the bucket.'
    else if (!/^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/.test(draft.bucket.trim())) {
      errors.bucket = 'Bucket names have 3 to 63 lowercase letters, digits, dots or dashes.'
    }
    if (draft.prefix.trim() && !/^[A-Za-z0-9._\-/]+$/.test(draft.prefix.trim())) {
      errors.prefix = 'Use letters, digits, dots, dashes, underscores and slashes only.'
    }
    if (!draft.accessKeyId.trim()) errors.accessKeyId = 'Enter the access key.'
    if (!editing && !draft.secretAccessKey) errors.secretAccessKey = 'Enter the secret key.'
    return errors
  }
  if (!draft.host.trim()) errors.host = 'Enter the server name.'
  else if (/\s|\/|:/.test(draft.host.trim())) errors.host = 'Enter the name only, like u12345.your-storagebox.de.'
  const port = Number(draft.port.trim() || '22')
  if (!Number.isInteger(port) || port < 1 || port > 65535) errors.port = 'Enter a number from 1 to 65535.'
  if (!draft.user.trim()) errors.user = 'Enter the user name.'
  const needs = (secret: string) => !stored?.includes(secret)
  if (draft.auth === 'password' && !draft.password && needs('password')) errors.password = 'Enter the password.'
  if (draft.auth === 'key' && !draft.privateKey.trim() && needs('private_key')) errors.privateKey = 'Paste the private key.'
  if (draft.auth === 'key' && draft.privateKey.trim() && !/-----BEGIN [A-Z ]*PRIVATE KEY-----/.test(draft.privateKey)) {
    errors.privateKey = 'Paste the whole private key, from the line with BEGIN to the line with END.'
  }
  const keys = cleanLines(draft.hostKeys)
  if (keys.length === 0) errors.hostKeys = "Paste the lines that identify the server (run the command below on your computer) so the panel can recognize it."
  else if (keys.length > 32) errors.hostKeys = 'Paste at most 32 lines.'
  else if (!keys.every((line) => /\b(ssh-[a-z0-9-]+|ecdsa-[a-z0-9-]+|sk-[a-z0-9@.-]+)\s+[A-Za-z0-9+/=]{20,}/.test(line))) {
    errors.hostKeys = 'Each line must hold a key type and the key, like "ssh-ed25519 AAAAC3Nza…".'
  }
  if (draft.folder.trim() && !/^[^\s\\]+(\/[^\s\\]+)*\/?$/.test(draft.folder.trim())) {
    errors.folder = 'Enter a folder name without spaces, like ownpanel.'
  }
  return errors
}

export function hasErrors(errors: DraftErrors): boolean {
  return Object.values(errors).some(Boolean)
}

export function settingsFromDraft(draft: Draft): TargetSettings {
  if (draft.provider === 's3') {
    return {
      type: 's3',
      endpoint: draft.endpoint.trim().replace(/\/$/, ''),
      region: draft.region.trim(),
      bucket: draft.bucket.trim(),
      prefix: draft.prefix.trim().replace(/^\/+|\/+$/g, ''),
      path_style: draft.pathStyle,
      access_key_id: draft.accessKeyId.trim(),
      secret_access_key: draft.secretAccessKey,
    }
  }
  const host = draft.host.trim()
  const port = draft.port.trim() || '22'
  const settings: TargetSettings = {
    type: 'sftp',
    addr: `${host.includes(':') ? `[${host}]` : host}:${port}`,
    user: draft.user.trim(),
    host_keys: cleanLines(draft.hostKeys),
    root: draft.folder.trim().replace(/\/+$/, ''),
  }
  if (draft.auth === 'password' && draft.password) settings.password = draft.password
  if (draft.auth === 'key' && draft.privateKey.trim()) {
    settings.private_key = draft.privateKey.trim() + '\n'
    if (draft.passphrase) settings.private_key_passphrase = draft.passphrase
  }
  return settings
}

export type TargetChange = { name?: string; settings?: TargetSettings; parts?: string[] }

// What saving the form changes on an existing place, or null if nothing.
export function targetChange(
  target: BackupTarget,
  name: string,
  settings: TargetSettings,
  settingsChanged: boolean,
  parts: BackupPart[],
): TargetChange | null {
  const change: TargetChange = {}
  if (name !== target.name) change.name = name
  if (settingsChanged) change.settings = settings
  // Parts this page doesn't know (a newer server may back up more) can't be
  // chosen here; they are kept as they are instead of being dropped.
  const unknown = target.parts.filter((part) => !isPart(part))
  const chosen = [...normalParts(parts), ...unknown]
  if (chosen.join() !== [...normalParts(target.parts), ...unknown].join()) change.parts = chosen
  return change.name !== undefined || change.settings || change.parts ? change : null
}

// The parts of a backup in words, and why each one matters.
export const PART_INFO: Record<BackupPart, { label: string; word: string; description: string }> = {
  panel: {
    label: 'Panel settings',
    word: 'panel settings',
    description:
      'People, sites, domains, mailboxes and the key that unlocks stored passwords. Always included: nothing else can be brought back without them.',
  },
  sites: { label: 'Sites', word: 'sites', description: 'The files of every version of every site, the data apps keep and the databases.' },
  mail: { label: 'E-mail', word: 'e-mail', description: 'The messages, calendars and contacts of every mailbox.' },
  certificates: {
    label: 'Certificates',
    word: 'certificates',
    description: 'What makes your addresses secure. They can be issued again if lost; keeping them saves the wait after a restore.',
  },
}

export function isPart(name: string): name is BackupPart {
  return (ALL_PARTS as readonly string[]).includes(name)
}

// The parts in their usual order, always with the panel settings.
export function normalParts(parts: readonly string[] | null | undefined): BackupPart[] {
  return ALL_PARTS.filter((part) => part === 'panel' || (parts ?? []).includes(part))
}

// What the form starts with: everything for a new place, so the request
// always carries the explicit list.
export function initialParts(target: BackupTarget | null): BackupPart[] {
  return normalParts(target ? target.parts : ALL_PARTS)
}

// The sizes of a run count the data of apps and the databases apart from the sites they are backed up with.
const RESULT_LABEL: Record<string, string> = { 'app-data': 'Data of apps', databases: 'Databases' }

export function partLabel(name: string): string {
  return isPart(name) ? PART_INFO[name].label : (RESULT_LABEL[name] ?? name)
}

// What a target backs up, in words: "Everything" or "Panel settings and e-mail".
export function chosenPartsText(parts: readonly string[]): string {
  const chosen = normalParts(parts)
  if (chosen.length === ALL_PARTS.length) return 'Everything'
  const words = chosen.map((part) => PART_INFO[part].word)
  const text = listWords(words)
  return text.charAt(0).toUpperCase() + text.slice(1)
}

export type StepState = 'done' | 'running' | 'waiting'
export type Step = { part: string; state: StepState }

// The parts of a backup under way as steps. Before the first report every
// part waits; a part the server names that the target no longer lists (it
// was changed during the backup) is still shown.
export function progressSteps(parts: readonly string[], progress: BackupProgress | null | undefined): Step[] {
  const done = progress?.done ?? []
  const order: string[] = [...done]
  if (progress && !order.includes(progress.part)) order.push(progress.part)
  for (const part of normalParts(parts)) if (!order.includes(part)) order.push(part)
  return order.map((part) => ({
    part,
    state: done.includes(part) ? 'done' : part === progress?.part ? 'running' : 'waiting',
  }))
}

// How far along the backup is, from the files of the last backup that
// worked: 0 to 99 (the count may differ this time, so it never claims to
// be finished), or null when there is nothing to compare with.
export function progressShare(progress: BackupProgress | null | undefined, expected: number | null | undefined): number | null {
  if (!progress || !expected || expected <= 0) return null
  return Math.max(0, Math.min(99, Math.floor((progress.files / expected) * 100)))
}

// The counts are for the whole backup so far, not for the part under way.
export function progressCounts(progress: BackupProgress): string {
  const files = progress.files === 1 ? '1 file' : `${progress.files.toLocaleString()} files`
  const sofar = `${files} so far in this backup`
  return progress.new_bytes > 0 ? `${sofar}, ${formatSize(progress.new_bytes)} of it new` : `${sofar}, nothing new yet`
}

// After about a minute without news from the backup, says how old the
// numbers on screen are, so they don't look current; otherwise null.
export const STALE_AFTER_MS = 60_000

export function staleText(progress: BackupProgress | null | undefined, now: number): string | null {
  if (!progress) return null
  const updated = new Date(progress.updated_at).getTime()
  if (!Number.isFinite(updated) || now - updated < STALE_AFTER_MS) return null
  return `Last news from the backup ${formatDuration(progress.updated_at, new Date(now).toISOString())} ago.`
}

export function runPartText(part: BackupRunPart): string {
  const files = part.files === 1 ? '1 file' : `${part.files.toLocaleString()} files`
  const parts = [`${files}, ${formatSize(part.bytes)}`]
  parts.push(part.new_bytes > 0 ? `${formatSize(part.new_bytes)} new` : 'nothing new')
  return parts.join(', ')
}

// "2 sites and 1 mailbox were left out, as set on their pages." or null.
export function excludedText(run: BackupRun): string | null {
  const sites = run.excluded_sites ?? 0
  const mailboxes = run.excluded_mailboxes ?? 0
  if (sites <= 0 && mailboxes <= 0) return null
  const items: string[] = []
  if (sites > 0) items.push(plural(sites, 'site', 'sites'))
  if (mailboxes > 0) items.push(plural(mailboxes, 'mailbox', 'mailboxes'))
  return `${listWords(items)} not backed up, as set on ${sites + mailboxes === 1 ? 'its page' : 'their pages'}.`
}

// A form dialog stays open while it saves: closed early, the answer (like a
// new recovery key) would arrive with nobody there to show it.
export function mayClose(nextOpen: boolean, saving: boolean): boolean {
  return nextOpen || !saving
}

// Where the backups go, in words: "u12345.your-storagebox.de, folder ownpanel".
export function placeText(target: BackupTarget): string {
  const s = target.settings
  if (target.type === 's3') {
    const where = s.prefix ? `${s.bucket}/${s.prefix}` : (s.bucket ?? '')
    let host = 'Amazon S3'
    if (s.endpoint) {
      try {
        host = new URL(s.endpoint).host
      } catch {
        host = s.endpoint
      }
    }
    return `Bucket ${where} at ${host}`
  }
  const { host } = splitAddr(s.addr ?? '')
  return s.root ? `${host}, folder ${s.root}` : host
}

export function providerLabel(target: BackupTarget): string {
  if (target.type === 's3') return 'Cloud storage'
  return /\.your-storagebox\.de(:\d+)?$/i.test(target.settings.addr ?? '') ? 'Hetzner Storage Box' : 'Server'
}

const sizeUnits = ['bytes', 'KB', 'MB', 'GB', 'TB']

export function formatSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return 'Unknown size'
  if (bytes < 1000) return bytes === 1 ? '1 byte' : `${bytes} bytes`
  let value = bytes
  let unit = 0
  while (value >= 1000 && unit < sizeUnits.length - 1) {
    value /= 1000
    unit++
  }
  const digits = value < 10 ? 1 : 0
  return `${value.toFixed(digits)} ${sizeUnits[unit]}`
}

export function formatDuration(from: string, to: string): string {
  const ms = new Date(to).getTime() - new Date(from).getTime()
  if (!Number.isFinite(ms) || ms < 0) return ''
  const seconds = Math.round(ms / 1000)
  if (seconds < 60) return seconds <= 1 ? 'under a second' : `${seconds} seconds`
  const minutes = Math.round(seconds / 60)
  if (minutes < 60) return minutes === 1 ? '1 minute' : `${minutes} minutes`
  const hours = Math.floor(minutes / 60)
  const rest = minutes % 60
  const h = hours === 1 ? '1 hour' : `${hours} hours`
  return rest ? `${h} ${rest} min` : h
}

function plural(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`
}

export function listWords(items: string[]): string {
  if (items.length <= 1) return items.join('')
  return `${items.slice(0, -1).join(', ')} and ${items[items.length - 1]}`
}

export function retentionText(r: Retention): string {
  const parts: string[] = []
  if (r.last > 0) parts.push(`the newest ${plural(r.last, 'backup', 'backups')}`)
  if (r.daily > 0) parts.push(`one a day for ${plural(r.daily, 'day', 'days')}`)
  if (r.weekly > 0) parts.push(`one a week for ${plural(r.weekly, 'week', 'weeks')}`)
  if (r.monthly > 0) parts.push(`one a month for ${plural(r.monthly, 'month', 'months')}`)
  return parts.length ? `Keeps ${listWords(parts)}.` : 'Keeps every backup.'
}

export function scheduleText(s: Schedule): string {
  if (s.times.length === 0) return 'Only when you start one'
  return `Every day at ${listWords([...s.times].sort())}`
}

// The toast after the schedule dialog: what changed, for which place. Null when nothing did.
export function scheduleSavedText(
  place: string,
  change: { schedule: Schedule | null; retention: Retention | null },
): string | null {
  const when = change.schedule
    ? change.schedule.times.length === 0
      ? `${place} is backed up only when you start it`
      : `${place} is backed up every day at ${listWords([...change.schedule.times].sort())}`
    : null
  const keeps = change.retention ? retentionText(change.retention).replace(/^Keeps/, 'keeps').replace(/\.$/, '') : null
  if (when && keeps) return `${when}, and ${keeps}.`
  if (when) return `${when}.`
  if (keeps) return `${place} now ${keeps}.`
  return null
}

export function retentionProblem(r: Retention): string | null {
  const values = [r.last, r.daily, r.weekly, r.monthly]
  if (values.some((v) => !Number.isInteger(v) || v < 0 || v > MAX_KEEP)) return `Use whole numbers from 0 to ${MAX_KEEP}.`
  if (values.every((v) => v === 0)) return 'Keep at least one backup.'
  return null
}

export function scheduleProblem(times: (string | null)[], alertDays: number): string | null {
  if (times.some((t) => !t || !/^([01]\d|2[0-3]):[0-5]\d$/.test(t))) return 'Enter every time, or remove it.'
  if (new Set(times).size !== times.length) return 'Each time can only be there once.'
  if (!Number.isInteger(alertDays) || alertDays < 0 || alertDays > MAX_ALERT_DAYS) {
    return `Use a whole number of days from 0 to ${MAX_ALERT_DAYS}.`
  }
  return null
}

export function partsText(parts: string[] | null): string {
  const names: Record<string, string> = {
    panel: 'panel settings',
    'ownpanel.db': 'panel settings',
    'secret.key': 'panel settings',
    certificates: 'certificates',
    sites: 'sites',
    'app-data': 'data of apps',
    databases: 'databases',
    mail: 'e-mail',
    caddy: 'certificates',
    'mail-tls': 'certificates',
  }
  const words: string[] = []
  for (const part of parts ?? []) {
    const word = names[part] ?? part
    if (!words.includes(word)) words.push(word)
  }
  return words.length ? `Holds ${listWords(words)}` : ''
}

// The panel describes problems with a target in plain words (the technical
// details stay in the server log). This turns them into sentences that say
// what to check; anything else is shown as the panel wrote it.
export function explainError(message: string): string {
  const text = message.trim()
  const lower = text.toLowerCase()
  const known: [RegExp, string][] = [
    [/another recovery key/, 'This place holds backups of another server or an older setup. Choose another folder, or another bucket or folder in the bucket.'],
    [/no backups there|not set up/, 'The backups are no longer there. Check that the settings still point at the right place.'],
    [/using the target right now/, 'Another backup or clean-up was using this place. The next one will try again.'],
    [/did not answer in time/, "The storage didn't answer in time. Check the server name and port, and that it is reachable."],
    [/host key does not match/, "The server doesn't match the lines that identify it, which you entered. Check them again before you continue."],
    [/refused the sign-in/, 'The storage refused the sign-in. Check the user name, password or key.'],
    [/cannot be reached/, "Nothing answered at this address. Check the server name and port, and that the storage is turned on."],
    [/broke off/, "The connection to the storage broke off. Check that it's reachable and try again."],
    [/bucket does not exist/, "This bucket doesn't exist. Create it first, or check its name and region."],
    [/folder on the server does not exist/, "The folder doesn't exist on the storage. Create it first, or check its name."],
    [/certificate/, "The storage's address couldn't be verified securely. Check the address."],
    [/does not allow this/, "The storage doesn't allow this. Check the permissions of the account or key."],
    [/no space left/, 'The storage is full.'],
    [/damaged/, "Data on the storage is damaged or wasn't written by this panel."],
    [/stopped before it was done/, 'The backup was stopped before it was done. The next one will try again.'],
    [/other backups than when it was set up/, 'This place holds other backups than when it was set up. Were its settings changed?'],
  ]
  for (const [pattern, summary] of known) {
    if (pattern.test(lower)) return summary
  }
  if (text === '') return 'Something went wrong.'
  const sentence = text.charAt(0).toUpperCase() + text.slice(1)
  return /[.!?]$/.test(sentence) ? sentence : `${sentence}.`
}

// The panel's message for a backup that worked but whose clean-up failed
// starts with this; the rest says why.
const prunePrefix = 'the backup worked, but old backups could not be removed: '

export function pruneProblem(message: string): string | null {
  return message.toLowerCase().startsWith(prunePrefix) ? message.slice(prunePrefix.length) : null
}

export function skippedText(run: BackupRun): string | null {
  if (!run.skipped) return null
  return run.skipped === 1
    ? "1 file was left out: it couldn't be read or isn't an ordinary file. Everything else is saved."
    : `${run.skipped.toLocaleString()} files were left out: they couldn't be read or aren't ordinary files. Everything else is saved.`
}

export type TargetState =
  | { tone: 'neutral'; label: 'Waiting to start' | 'Backing up' | 'No backup yet' }
  | { tone: 'warning'; label: 'Last backup failed' | 'Overdue' | "Didn't start" }
  | { tone: 'positive'; label: 'Backed up' }

export function targetState(target: BackupTarget): TargetState {
  if (target.running) return { tone: 'neutral', label: 'Backing up' }
  if (target.requested && target.request_stuck) return { tone: 'warning', label: "Didn't start" }
  if (target.requested) return { tone: 'neutral', label: 'Waiting to start' }
  if (target.last_run?.status === 'failed') return { tone: 'warning', label: 'Last backup failed' }
  if (target.overdue) return { tone: 'warning', label: 'Overdue' }
  if (target.last_success) return { tone: 'positive', label: 'Backed up' }
  return { tone: 'neutral', label: 'No backup yet' }
}

// A backup runs, or "back up now" waits for it to start. A request that
// waited too long (request_stuck) isn't: it can be asked for again.
export function isBusy(target: BackupTarget): boolean {
  return target.running !== null || (target.requested && !target.request_stuck)
}

export function runSummary(run: BackupRun): string {
  if (run.status === 'failed') return 'Failed'
  const parts = [`${run.files.toLocaleString()} files, ${formatSize(run.bytes)}`]
  parts.push(run.uploaded > 0 ? `${formatSize(run.new_bytes)} new` : 'nothing new to send')
  return parts.join(', ')
}
