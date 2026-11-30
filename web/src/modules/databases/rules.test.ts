import { describe, expect, it } from 'vitest'
import { databaseState, describeVars, engineNote, formatSize, linkVars, nameError, opensToEveryone, parseNetworks } from './rules.ts'
import type { Database } from './types.ts'

const base: Database = {
  name: 'shop-db',
  engine: 'postgres',
  engine_label: 'PostgreSQL',
  major: '17',
  state: 'ready',
  memory_bytes: 0,
  links: [],
  connection: { url: '', host: '', port: 5432, user: 'postgres', database: 'postgres' },
  can_change: true,
  can_set_limits: false,
  public_offered: false,
  created_at: '2026-11-30T10:00:00Z',
}

describe('databaseState', () => {
  it('tells what the database does', () => {
    expect(databaseState({ ...base, state: 'creating' })).toMatchObject({ label: 'Being set up', busy: true })
    expect(databaseState({ ...base, state: 'failed' }).tone).toBe('warning')
    expect(databaseState({ ...base, status: { state: 'running', ready: true, restarts: 0 } }).label).toBe('Ready')
    expect(databaseState({ ...base, status: { state: 'running', ready: false, restarts: 0 } })).toMatchObject({ label: 'Starting', busy: true })
    expect(databaseState({ ...base, status: { state: 'crash_loop', ready: false, restarts: 4 } }).label).toBe('Keeps stopping')
    expect(databaseState(base).label).toBe('Not running')
  })
})

describe('linkVars', () => {
  it('takes upper-case names once each', () => {
    expect(linkVars([{ name: 'DATABASE_URL', field: 'url' }, { name: ' ', field: 'host' }])).toEqual({ vars: { DATABASE_URL: 'url' } })
    expect(linkVars([])).toHaveProperty('error')
    expect(linkVars([{ name: 'db_url', field: 'url' }])).toHaveProperty('error')
    expect(linkVars([{ name: '1X', field: 'url' }])).toHaveProperty('error')
    expect(linkVars([{ name: 'A', field: 'url' }, { name: 'A', field: 'host' }])).toHaveProperty('error')
  })
  it('describes them for people', () => {
    expect(describeVars({ PGHOST: 'host', DATABASE_URL: 'url' })).toEqual(['DATABASE_URL: Connection address', 'PGHOST: Connection folder'])
  })
})

describe('names and sizes', () => {
  it('checks names like site names', () => {
    expect(nameError('shop-db')).toBeNull()
    expect(nameError('Shop')).not.toBeNull()
    expect(nameError('-x')).not.toBeNull()
    expect(nameError('')).not.toBeNull()
  })
  it('formats sizes', () => {
    expect(formatSize(5 << 20)).toBe('5 MB')
    expect(formatSize(1536 << 20)).toBe('1.5 GB')
    expect(formatSize(10)).toBe('less than 1 MB')
  })
})

describe('networks allowed from outside', () => {
  it('takes one per line, commas and spaces too, each once', () => {
    expect(parseNetworks(' 203.0.113.0/24\n\n198.51.100.7, 2001:db8::/32  203.0.113.0/24 ')).toEqual([
      '203.0.113.0/24',
      '198.51.100.7',
      '2001:db8::/32',
    ])
    expect(parseNetworks('  \n ')).toEqual([])
  })

  it('knows which networks let everyone try', () => {
    expect(opensToEveryone([])).toBe(true)
    expect(opensToEveryone(['0.0.0.0/0'])).toBe(true)
    expect(opensToEveryone(['203.0.113.0/24', '::/0'])).toBe(true)
    expect(opensToEveryone(['203.0.113.0/24'])).toBe(false)
  })

  it('notes what MongoDB needs of the server', () => {
    expect(engineNote('mongodb')).toContain('AVX')
    expect(engineNote('postgres')).toBeNull()
  })
})
