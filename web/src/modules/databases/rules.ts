import type { Database } from './types.ts'

const MB = 1 << 20
const GB = 1 << 30

// What a link can give an app, as people read it (the values the panel takes).
export const FIELDS: { value: string; label: string }[] = [
  { value: 'url', label: 'Connection address' },
  { value: 'host', label: 'Connection folder' },
  { value: 'port', label: 'Port' },
  { value: 'user', label: 'User name' },
  { value: 'password', label: 'Password' },
  { value: 'database', label: 'Database name' },
]

export function fieldLabel(value: string): string {
  return FIELDS.find((f) => f.value === value)?.label ?? value
}

export const DEFAULT_VARIABLE = 'DATABASE_URL'

/** "12 MB", "1.5 GB", "less than 1 MB". */
export function formatSize(bytes: number): string {
  if (bytes >= GB) {
    const value = bytes / GB
    return `${Number.isInteger(value) || value >= 10 ? Math.round(value) : value.toFixed(1)} GB`
  }
  if (bytes > 0 && bytes < MB) return 'less than 1 MB'
  return `${Math.round(bytes / MB)} MB`
}

export function usedPercent(used: number, limit: number): number {
  if (limit <= 0) return 0
  return Math.min(100, Math.max(0, Math.round((used / limit) * 100)))
}

export type DatabaseState = { label: string; tone: 'positive' | 'neutral' | 'warning'; busy: boolean }

/** What a database is doing, for a badge; busy means it changes by itself soon (keep looking). */
export function databaseState(db: Database): DatabaseState {
  if (db.state === 'creating') return { label: 'Being set up', tone: 'neutral', busy: true }
  if (db.state === 'failed') return { label: "Couldn't be set up", tone: 'warning', busy: false }
  const st = db.status
  if (!st) return { label: 'Not running', tone: 'warning', busy: true }
  if (st.ready) return { label: 'Ready', tone: 'positive', busy: false }
  switch (st.state) {
    case 'starting':
    case 'running':
      return { label: 'Starting', tone: 'neutral', busy: true }
    case 'restarting':
      return { label: 'Starting again', tone: 'warning', busy: true }
    case 'crash_loop':
    case 'failed':
      return { label: 'Keeps stopping', tone: 'warning', busy: true }
    case 'stopped':
      return { label: 'Stopped', tone: 'warning', busy: false }
    case 'paused':
      return { label: 'Paused', tone: 'warning', busy: true }
  }
  return { label: 'Not running', tone: 'warning', busy: true }
}

const nameRe = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/

/** Why a database name is not taken, or null. Sites and databases share their names. */
export function nameError(name: string): string | null {
  if (!name.trim()) return 'Enter a name.'
  if (!nameRe.test(name.trim())) return 'Use lower-case letters, digits and -, not at the start or end.'
  return null
}

const varRe = /^[A-Z_][A-Z0-9_]*$/

export type VarRow = { name: string; field: string }

/** The variables of a link from the rows of the form, or why they can't be saved. */
export function linkVars(rows: VarRow[]): { vars: Record<string, string> } | { error: string } {
  const vars: Record<string, string> = {}
  const named = rows.filter((r) => r.name.trim() !== '')
  if (named.length === 0) return { error: 'Add at least one variable.' }
  if (named.length > 8) return { error: 'A link sets at most 8 variables.' }
  for (const row of named) {
    const name = row.name.trim()
    if (!varRe.test(name)) return { error: `${name}: use upper-case letters, digits and _, not starting with a digit.` }
    if (name in vars) return { error: `${name} is there twice.` }
    vars[name] = row.field
  }
  return { vars }
}

/** The variables of a link, sorted, as "NAME: what". */
export function describeVars(vars: Record<string, string>): string[] {
  return Object.keys(vars)
    .sort()
    .map((name) => `${name}: ${fieldLabel(vars[name])}`)
}

// How many networks may be allowed to reach a database from outside (as the panel takes).
export const MAX_ALLOWED_NETWORKS = 64

/** The networks of the "allowed networks" field: one per line (commas and spaces work too). */
export function parseNetworks(text: string): string[] {
  const out: string[] = []
  for (const part of text.split(/[\s,]+/)) {
    const v = part.trim()
    if (v && !out.includes(v)) out.push(v)
  }
  return out
}

/** Whether the allowed networks let everyone on the internet try to connect: none named, or all addresses of a kind. */
export function opensToEveryone(networks: string[]): boolean {
  return networks.length === 0 || networks.some((n) => n === '0.0.0.0/0' || n === '::/0')
}

/** A note for a database whose engine needs something of the server, or null. */
export function engineNote(engine: string): string | null {
  return engine === 'mongodb'
    ? "MongoDB doesn't start on Intel or AMD servers with an older processor: it needs one with AVX, which most made since about 2011 have. Your hosting provider can tell you which processor your server has."
    : null
}
