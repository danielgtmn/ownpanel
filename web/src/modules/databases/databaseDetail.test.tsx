import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { createTestQueryClient, withQuery } from '../../shared/query/testing.tsx'
import { databaseKey, databasesKey } from './api.ts'
import { DatabaseDetail } from './DatabaseDetail.tsx'
import { DatabasesList } from './DatabasesList.tsx'
import type { Database, DatabaseList } from './types.ts'

const db: Database = {
  name: 'shop-db',
  engine: 'postgres',
  engine_label: 'PostgreSQL',
  major: '17',
  state: 'ready',
  status: { state: 'running', ready: true, restarts: 0, memory_used_bytes: 40 << 20 },
  data: { used_bytes: 12 << 20, limit_bytes: 1 << 30 },
  memory_bytes: 512 << 20,
  links: [{ site: 'shop', vars: { DATABASE_URL: 'url', PGHOST: 'host' }, created_at: '2026-11-30T10:00:00Z' }],
  connection: {
    url: 'postgresql://postgres@localhost/postgres?host=%2Frun%2Fownpanel%2Fdb%2Fshop-db',
    host: '/run/ownpanel/db/shop-db',
    port: 5432,
    user: 'postgres',
    database: 'postgres',
  },
  can_change: true,
  can_set_limits: false,
  created_at: '2026-11-30T10:00:00Z',
}

function render(node: React.ReactNode, data: [readonly unknown[], unknown][]) {
  const client = createTestQueryClient()
  for (const [key, value] of data) client.setQueryData(key, value)
  return renderToStaticMarkup(withQuery(node, client))
}

describe('a database', () => {
  it('shows how it runs, how apps connect and the linked apps, never a password', () => {
    const html = render(<DatabaseDetail name="shop-db" />, [[databaseKey('shop-db'), db]])
    expect(html).toContain('Ready')
    expect(html).toContain('PostgreSQL 17')
    expect(html).toContain('12 MB of 1 GB used')
    expect(html).toContain('/run/ownpanel/db/shop-db')
    expect(html).toContain('href="#/sites/shop"')
    expect(html).toContain('DATABASE_URL: Connection address')
    expect(html).toContain('PGHOST: Connection folder')
    expect(html).toContain('Make a new password')
    expect(html).toContain('Delete database')
    expect(html).not.toContain('Limits')
    // The text describes the effect, never the technology.
    for (const word of ['socket', 'pg_dump', 'container', 'Podman']) expect(html).not.toContain(word)
  })

  it('offers less to people who may not change it', () => {
    const html = render(<DatabaseDetail name="shop-db" />, [[databaseKey('shop-db'), { ...db, can_change: false }]])
    expect(html).not.toContain('Make a new password')
    expect(html).not.toContain('Delete database')
    expect(html).not.toContain('Unlink')
  })

  it('lists the databases with their state', () => {
    const list: DatabaseList = {
      databases: [db, { ...db, name: 'new-db', state: 'creating', status: undefined, data: undefined, links: [] }],
      engines: [{ name: 'postgres', label: 'PostgreSQL', majors: ['17'] }],
      offered: true,
      default_data_mb: 1024,
      max_data_mb: 1024,
    }
    const html = render(<DatabasesList />, [[databasesKey, list]])
    expect(html).toContain('href="#/databases/shop-db"')
    expect(html).toContain('1 app linked')
    expect(html).toContain('Being set up')
    expect(html).toContain('No app linked')
  })
})
