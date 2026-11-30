import { validVariableName, type EnvExample, type VariableRow } from './builds.ts'

/** One NAME=value line as read. */
export type EnvEntry = { name: string; value: string }

/** What was read from variables text: the entries, or messages for people (never with values, they may be secret). */
export type EnvParse = { entries: EnvEntry[]; errors: string[]; twice: string[] }

/** The largest file of variables read in the browser. */
export const MAX_VARIABLES_FILE_BYTES = 256 * 1024

/**
 * Reads text in the usual variables file form: NAME=value per line, # comments, an optional `export `, values in
 * single quotes taken literally, in double quotes with \n, \r, \" and \\, unquoted values ending at " #". Names stay
 * exactly as written (the name check of the form says what's wrong); the last of a name twice wins, and `twice` names
 * them.
 */
export function parseEnvText(text: string): EnvParse {
  const found = new Map<string, string>()
  const errors: string[] = []
  const twice = new Set<string>()
  const lines = text.split(/\r\n|\n|\r/)
  lines.forEach((raw, index) => {
    const at = `Line ${index + 1}`
    let line = raw.trim()
    if (line === '' || line.startsWith('#')) return
    line = line.replace(/^export\s+/, '')
    const eq = line.indexOf('=')
    if (eq < 0) {
      errors.push(`${at}: write it as NAME=value.`)
      return
    }
    const name = line.slice(0, eq).trim()
    if (name === '') {
      errors.push(`${at}: a name is missing before =.`)
      return
    }
    const rest = line.slice(eq + 1).trimStart()
    const value = readValue(rest)
    if (typeof value !== 'string') {
      errors.push(`${at}: ${value.problem}`)
      return
    }
    if (found.has(name)) twice.add(name)
    found.set(name, value)
  })
  return { entries: [...found].map(([name, value]) => ({ name, value })), errors, twice: [...twice] }
}

function readValue(rest: string): string | { problem: string } {
  const quote = rest[0]
  if (quote !== '"' && quote !== "'") {
    const comment = rest.search(/\s#/)
    return (comment < 0 ? rest : rest.slice(0, comment)).trim()
  }
  let value = ''
  for (let i = 1; i < rest.length; i++) {
    const c = rest[i]
    if (c === quote) {
      const after = rest.slice(i + 1).trim()
      if (after !== '' && !after.startsWith('#')) return { problem: 'there is more text after the closing quote.' }
      return value
    }
    if (quote === '"' && c === '\\' && i + 1 < rest.length) {
      const next = rest[i + 1]
      const escaped = next === 'n' ? '\n' : next === 'r' ? '\r' : next === '"' || next === '\\' ? next : null
      if (escaped !== null) {
        value += escaped
        i++
        continue
      }
    }
    value += c
  }
  return { problem: 'values must be on one line.' }
}

/** The errors as one message: the first few, then how many more. */
export function parseErrorsText(errors: string[]): string {
  const shown = errors.slice(0, 3).join(' ')
  return errors.length > 3 ? `${shown} And ${errors.length - 3} more.` : shown
}

const linePattern = /^\s*(export\s+)?[A-Za-z_][A-Za-z0-9_]*\s*=/
const strictLinePattern = /^\s*(export\s+)?[A-Z_][A-Z0-9_]*=/

/**
 * Whether pasted text is variables rather than one value. Into a value field, one line is always a value (an LDAP name
 * like CN=admin,DC=example or a key ending in = is a value, not a variable), and several lines count only when every
 * one of them is NAME=value. Into a name field one line of NAME=value is enough.
 */
export function looksLikeVariables(text: string, intoValue: boolean): boolean {
  const lines = text.split(/\r\n|\n|\r/).filter((line) => line.trim() !== '' && !line.trim().startsWith('#'))
  if (lines.length === 0) return false
  if (intoValue) return lines.length > 1 && lines.every((line) => strictLinePattern.test(line))
  if (lines.length > 1) return lines.some((line) => linePattern.test(line))
  return linePattern.test(lines[0])
}

const nextKey = (rows: VariableRow[]) => rows.reduce((max, row) => Math.max(max, row.key), -1) + 1

export type MergeResult = { rows: VariableRow[]; added: number; changed: number }

/**
 * Pasted or uploaded entries merged into the rows: a row with the same name gets the new value (and keeps being
 * secret), new names are added as plain variables. `replace` is the empty row the paste happened in, taken out.
 */
export function mergeVariables(rows: VariableRow[], entries: EnvEntry[], replace?: number): MergeResult {
  let key = nextKey(rows)
  let added = 0
  let changed = 0
  const list = rows.filter(
    (row) => !(row.key === replace && !row.stored && row.name.trim() === '' && row.value === ''),
  )
  const out = [...list]
  for (const entry of entries) {
    const index = out.findIndex((row) => row.name.trim() === entry.name)
    if (index < 0) {
      out.push({ key: key++, name: entry.name, value: entry.value, secret: false, stored: false })
      added++
      continue
    }
    const row = out[index]
    if (row.value !== entry.value || (row.stored && row.secret && entry.value !== '')) changed++
    out[index] = { ...row, value: entry.value }
  }
  return { rows: out, added, changed }
}

/** "3 variables added, 1 changed." for what a paste or upload did. */
export function mergeSummary({ added, changed }: { added: number; changed: number }): string {
  const count = (n: number) => `${n} ${n === 1 ? 'variable' : 'variables'}`
  if (added && changed) return `${count(added)} added, ${changed} changed.`
  if (added) return `${count(added)} added.`
  if (changed) return `${count(changed)} changed.`
  return 'Nothing new: the variables already have these values.'
}

function quoted(value: string): string {
  if (!/[\n\r"\\]|^\s|\s$|\s#|^'|^#/.test(value)) return value
  return `"${value.replace(/\\/g, '\\\\').replace(/"/g, '\\"').replace(/\n/g, '\\n').replace(/\r/g, '\\r')}"`
}

/**
 * The rows as text, one NAME=value per line. A secret's value is never written, also not one just typed: it shows as
 * NAME= and stays as it is unless a new value is typed there.
 */
export function rowsToText(rows: VariableRow[]): string {
  return rows
    .filter((row) => row.name.trim() !== '' || row.value !== '')
    .map((row) => `${row.name.trim()}=${row.secret ? '' : quoted(row.value)}`)
    .join('\n')
}

/**
 * The rows from text written by rowsToText and changed: names keep their secret flag, stored state and hidden
 * value (an empty secret line keeps it), names left out are removed, new names are plain variables.
 */
export function rowsFromText(text: string, rows: VariableRow[]): { rows: VariableRow[] } | { errors: string[] } {
  const parsed = parseEnvText(text)
  if (parsed.errors.length) return { errors: parsed.errors }
  // As in the list: a name twice is refused, not merged (it could replace a stored secret unseen).
  if (parsed.twice.length) return { errors: parsed.twice.map((name) => `${name} is there twice.`) }
  let key = nextKey(rows)
  return {
    rows: parsed.entries.map((entry) => {
      const row = rows.find((r) => r.name.trim() === entry.name)
      if (!row) return { key: key++, name: entry.name, value: entry.value, secret: false, stored: false }
      return { ...row, name: entry.name, value: row.secret && entry.value === '' ? row.value : entry.value }
    }),
  }
}

/** The example file's names that aren't variables yet, added as empty rows marked with where they come from. */
export function addSuggestions(
  rows: VariableRow[],
  example: EnvExample,
  accept: (name: string) => boolean = validVariableName,
): VariableRow[] {
  let key = nextKey(rows)
  const have = new Set(rows.map((row) => row.name.trim()))
  // Only names that can be saved here: not lower-case ones, not the ones the server keeps for itself.
  const fresh = example.names.filter((name, i) => !have.has(name) && example.names.indexOf(name) === i && accept(name))
  return [
    ...rows,
    ...fresh.map((name) => ({ key: key++, name, value: '', secret: false, stored: false, suggested: example.path })),
  ]
}

/** The rows that are saved: a suggested name left empty is not. */
export function savedRows(rows: VariableRow[]): VariableRow[] {
  return rows.filter((row) => !(row.suggested && row.value === ''))
}
