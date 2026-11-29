import { checkVariables, type VariableRow } from './builds.ts'
import { appPresets } from './releases.ts'
import type { AppSettings, AppVariable } from './types.ts'

/** Names the server sets for every app; the server refuses them too. */
const keptNames = new Set(['PORT', 'HOSTNAME', 'HOME', 'PATH', 'GCONV_PATH'])
const keptPrefixes = ['LD_', 'OWNPANEL_']

/** The most variables an app can have (as the server allows). */
export const MAX_APP_VARIABLES = 50

/** Checks the variables of a running app as the server does; a message for people, or null. */
export function checkAppVariables(rows: VariableRow[]): string | null {
  if (rows.length > MAX_APP_VARIABLES) return `An app can have at most ${MAX_APP_VARIABLES} variables.`
  for (const row of rows) {
    const name = row.name.trim()
    if (name === 'PORT') return 'PORT is set for you: change the port the app listens on in its settings instead.'
    if (keptNames.has(name)) return `${name} is set by the server for every app and can't be changed.`
    const prefix = keptPrefixes.find((p) => name.startsWith(p))
    if (prefix) return `${name}: names starting with ${prefix} are kept for the server.`
    if (/[\r\n]/.test(row.value)) return `The value of ${name} must be one line.`
  }
  return checkVariables(rows)
}

/** Rows to edit from the saved variables: secret values stay empty (unchanged unless typed). */
export function appVariableRows(variables: AppVariable[] | undefined): VariableRow[] {
  return (variables ?? []).map((v, key) => ({
    key,
    name: v.name,
    value: v.value ?? '',
    secret: v.secret,
    stored: true,
  }))
}

/** Checks a port as typed: empty is the one the app declares. A message for people, or null. */
export function validatePort(text: string): string | null {
  if (text.trim() === '') return null
  const port = Number(text)
  if (!Number.isInteger(port) || port < 1 || port > 65535)
    return 'The port is a whole number from 1 to 65535, or empty.'
  return null
}

/** The port as shown. */
export function portText(app: Pick<AppSettings, 'port'>): string {
  return app.port ? String(app.port) : 'The one the app declares, else 8080'
}

/** The kind of app as shown. */
export function presetText(preset: string): string {
  return appPresets.find((p) => p.value === preset)?.label ?? preset
}
