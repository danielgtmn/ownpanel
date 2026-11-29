import { describe, expect, it } from 'vitest'
import { appVariableNameAllowed, checkAppVariables } from './appSettings.ts'
import { checkVariables, variablesInput, type VariableRow } from './builds.ts'
import {
  addSuggestions,
  looksLikeVariables,
  mergeSummary,
  mergeVariables,
  parseEnvText,
  rowsFromText,
  rowsToText,
  savedRows,
} from './variables.ts'

const row = (key: number, name: string, value: string, secret = false, stored = false): VariableRow => ({
  key,
  name,
  value,
  secret,
  stored,
})

describe('reading variables text', () => {
  it('reads names and values as a file has them', () => {
    const text = [
      '# a comment',
      '',
      'export API_URL=https://example.com',
      'PLAIN =  spaced value   # a comment',
      'HASH=a#b',
      "SINGLE='literal \\n $x # not a comment'",
      'DOUBLE="one\\ntwo \\"q\\" back\\\\slash" # after',
      'EMPTY=',
      'lower=kept as written',
      'API_URL=last wins',
    ].join('\n')
    expect(parseEnvText(text)).toEqual({
      entries: [
        { name: 'API_URL', value: 'last wins' },
        { name: 'PLAIN', value: 'spaced value' },
        { name: 'HASH', value: 'a#b' },
        { name: 'SINGLE', value: 'literal \\n $x # not a comment' },
        { name: 'DOUBLE', value: 'one\ntwo "q" back\\slash' },
        { name: 'EMPTY', value: '' },
        { name: 'lower', value: 'kept as written' },
      ],
      errors: [],
      twice: ['API_URL'],
    })
  })

  it('names the line and never the value in errors', () => {
    const { errors } = parseEnvText('OK=1\nSECRET="hunter22\nmore"\njust text\n=nothing\nX="a"b')
    expect(errors).toEqual([
      'Line 2: values must be on one line.',
      'Line 3: write it as NAME=value.',
      'Line 4: write it as NAME=value.',
      'Line 5: a name is missing before =.',
      'Line 6: there is more text after the closing quote.',
    ])
    expect(errors.join(' ')).not.toContain('hunter22')
  })

  it('tells variables from a pasted value', () => {
    expect(looksLikeVariables('API_KEY=abc', false)).toBe(true)
    expect(looksLikeVariables('API_KEY=abc', true)).toBe(false)
    expect(looksLikeVariables('dGVzdA==', true)).toBe(false)
    expect(looksLikeVariables('https://x.dev/?a=b', true)).toBe(false)
    expect(looksLikeVariables('just a value', false)).toBe(false)
    // Into a value field one line is always a value, also one that looks like NAME=value.
    expect(looksLikeVariables('CN=admin,DC=example,DC=com', true)).toBe(false)
    expect(looksLikeVariables('MZXW6YTBOI======', true)).toBe(false)
    expect(looksLikeVariables('QUJDRA==', true)).toBe(false)
    expect(looksLikeVariables('A=1\nB=2', true)).toBe(true)
    // Several lines into a value field count only when every one is NAME=value (a key ending in == is not).
    expect(looksLikeVariables('-----BEGIN KEY-----\nYk9JQ0tFWQ==\n-----END KEY-----', true)).toBe(false)
    expect(looksLikeVariables('A=1\nb=2', true)).toBe(false)
  })
})

describe('merging pasted or uploaded variables', () => {
  it('changes rows with the same name, adds new ones and keeps a secret secret', () => {
    const rows = [row(0, 'MODE', 'dev'), row(1, 'API_KEY', '', true, true), row(2, '', '')]
    const merged = mergeVariables(rows, parseEnvText('MODE=prod\nAPI_KEY=new-secret\nNEW=1\nOTHER=2').entries, 2)
    expect(merged.rows).toEqual([
      row(0, 'MODE', 'prod'),
      row(1, 'API_KEY', 'new-secret', true, true),
      row(3, 'NEW', '1'),
      row(4, 'OTHER', '2'),
    ])
    expect(mergeSummary(merged)).toBe('2 variables added, 2 changed.')
    expect(mergeSummary({ added: 0, changed: 1 })).toBe('1 variable changed.')
    expect(mergeSummary({ added: 1, changed: 0 })).toBe('1 variable added.')
  })

  it('leaves names as written for the checks to complain about', () => {
    const merged = mergeVariables([], parseEnvText('lower=1').entries)
    expect(checkVariables(merged.rows)).toMatch(/upper-case/)
  })
})

describe('the text view', () => {
  it('never shows a secret value, also not one just typed, and keeps it when switching back', () => {
    const rows = [row(0, 'MODE', 'dev # x'), row(1, 'API_KEY', '', true, true), row(2, 'TOKEN', 'typed-secret', true)]
    const text = rowsToText(rows)
    expect(text).toBe('MODE="dev # x"\nAPI_KEY=\nTOKEN=')
    expect(text).not.toContain('typed-secret')
    const back = rowsFromText(text, rows)
    expect(back).toEqual({ rows })
    if ('rows' in back) {
      expect(variablesInput(back.rows)).toEqual([
        { name: 'MODE', value: 'dev # x', secret: false },
        { name: 'API_KEY', secret: true },
        { name: 'TOKEN', value: 'typed-secret', secret: true },
      ])
    }
  })

  it('removes left out lines, changes values and adds plain variables', () => {
    const rows = [row(0, 'MODE', 'dev'), row(1, 'API_KEY', '', true, true)]
    expect(rowsFromText('API_KEY=replaced\nNEW=x', rows)).toEqual({
      rows: [row(1, 'API_KEY', 'replaced', true, true), row(2, 'NEW', 'x')],
    })
  })

  it('refuses a name twice, as the list does', () => {
    const rows = [{ ...row(0, 'TOKEN', ''), secret: true, stored: true }, row(1, 'TOKEN', 'abcd1')]
    expect(rowsFromText(rowsToText(rows), rows)).toEqual({ errors: ['TOKEN is there twice.'] })
    expect(rowsFromText('A=1\nA=2', [])).toEqual({ errors: ['A is there twice.'] })
  })

  it('blocks switching back while a line is wrong', () => {
    expect(rowsFromText('A=1\nbroken', [])).toEqual({ errors: ['Line 2: write it as NAME=value.'] })
  })
})

describe('names from the repository', () => {
  const example = { path: 'apps/web/.env.example', names: ['MODE', 'DATABASE_URL', 'SMTP_HOST', 'DATABASE_URL'] }

  it('adds names that are missing once, and leaves the empty ones out of saving', () => {
    const rows = addSuggestions([row(0, 'MODE', 'dev')], example)
    expect(rows).toEqual([
      row(0, 'MODE', 'dev'),
      { ...row(1, 'DATABASE_URL', ''), suggested: example.path },
      { ...row(2, 'SMTP_HOST', ''), suggested: example.path },
    ])
    expect(checkVariables(rows)).toBe('Enter a value for DATABASE_URL.')
    const filled = rows.map((r) => (r.name === 'SMTP_HOST' ? { ...r, value: 'mail.example.com' } : r))
    const saved = savedRows(filled)
    expect(saved.map((r) => r.name)).toEqual(['MODE', 'SMTP_HOST'])
    expect(checkAppVariables(saved)).toBeNull()
  })

  it('suggests only names that can be saved there', () => {
    const odd = { path: '.env.example', names: ['lower_case', 'PORT', 'OWNPANEL_X', 'HOSTNAME', 'API_KEY'] }
    expect(addSuggestions([], odd).map((r) => r.name)).toEqual(['PORT', 'OWNPANEL_X', 'HOSTNAME', 'API_KEY'])
    expect(addSuggestions([], odd, appVariableNameAllowed).map((r) => r.name)).toEqual(['API_KEY'])
  })
})
