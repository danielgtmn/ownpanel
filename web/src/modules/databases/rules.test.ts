import { describe, expect, it } from 'vitest'
import { databaseState, describeVars, formatSize, linkVars, nameError } from './rules.ts'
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
