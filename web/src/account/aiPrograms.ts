import type { ProgramRight } from './api.ts'

// The choices on the page where a program is connected, in the order shown. Read is always included.
export const PROGRAM_RIGHTS: { right: ProgramRight; label: string; description: string }[] = [
  { right: 'read', label: 'Read your mail', description: 'Search and read your messages and attachments. Always included.' },
  {
    right: 'organise',
    label: 'Organise your mail',
    description: 'Mark messages, move and delete them, manage folders and drafts, and set your out-of-office reply.',
  },
  {
    right: 'send-inside',
    label: 'Send mail within your organisation',
    description: 'Send, reply and forward to addresses of your organisation.',
  },
  {
    right: 'send-outside',
    label: 'Send mail to anyone',
    description: 'Send, reply and forward to any address, also outside your organisation.',
  },
]

// What the person starts with: reading only; everything else they choose.
export const DEFAULT_RIGHTS: ProgramRight[] = ['read']

// Turns a choice on or off. Read can't be turned off; sending to anyone includes sending within the organisation,
// which then can't be turned off on its own.
export function toggleRight(current: ProgramRight[], right: ProgramRight, on: boolean): ProgramRight[] {
  if (right === 'read') return current
  if (!on && right === 'send-inside' && current.includes('send-outside')) return current
  const next = new Set(current)
  next.add('read')
  if (on) next.add(right)
  else next.delete(right)
  if (next.has('send-outside')) next.add('send-inside')
  return PROGRAM_RIGHTS.map((r) => r.right).filter((r) => next.has(r))
}

// Whether a choice is fixed (can't be changed by the person right now).
export function rightLocked(current: ProgramRight[], right: ProgramRight): boolean {
  return right === 'read' || (right === 'send-inside' && current.includes('send-outside'))
}

// The rights of a connected program in words, for the list.
export function rightsText(rights: string[]): string {
  const has = (r: string) => rights.includes(r)
  const parts = ['read']
  if (has('organise')) parts.push('organise')
  if (has('send-outside')) parts.push('send to anyone')
  else if (has('send-inside')) parts.push('send within your organisation')
  const text = parts.length === 1 ? parts[0] : `${parts.slice(0, -1).join(', ')} and ${parts[parts.length - 1]}`
  return 'May ' + text
}

// A program's name, marked when the program gave it itself.
export function programName(program: { name: string; self_reported: boolean }): string {
  return program.self_reported ? `${program.name} (name given by the program)` : program.name
}

// The request id in the page's address (?connect=…), or null.
export function connectRequestId(search: string): string | null {
  const id = new URLSearchParams(search).get('connect')
  return id && id.trim() ? id.trim() : null
}

// Answers a request and sends the browser back to the program.
export async function answerAndReturn(
  answer: () => Promise<{ redirect_to: string }>,
  go: (url: string) => void,
): Promise<void> {
  const { redirect_to } = await answer()
  go(redirect_to)
}

// What stands in for the app password in the examples; the person puts in one of their own.
export const APP_PASSWORD_PLACEHOLDER = '<app password>'

// The command that adds the mailbox to Claude Code.
export function claudeCommand(url: string): string {
  return `claude mcp add --transport http mail ${url} --header "Authorization: Bearer ${APP_PASSWORD_PLACEHOLDER}"`
}

// The setting most other programs (Cursor, Claude Desktop with a configuration file, …) take.
export function programSettings(url: string): string {
  return JSON.stringify(
    { mcpServers: { mail: { type: 'http', url, headers: { Authorization: `Bearer ${APP_PASSWORD_PLACEHOLDER}` } } } },
    null,
    2,
  )
}
