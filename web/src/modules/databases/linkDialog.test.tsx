import { Dialog } from '@ui-sdk/react/dialog'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { createTestQueryClient, withQuery } from '../../shared/query/testing.tsx'
import { databasesKey } from './api.ts'
import { LinkForm } from './LinkDialog.tsx'
import type { Database, DatabaseList } from './types.ts'

const base: Database = {
  name: 'new-db',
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

function render(dbs: Database[]) {
  const client = createTestQueryClient()
  client.setQueryData(['databases', 'app-sites'], ['shop'])
  const list: DatabaseList = { databases: dbs, engines: [], offered: true, default_data_mb: 0, max_data_mb: 0 }
  client.setQueryData(databasesKey, list)
  return renderToStaticMarkup(withQuery(
      <Dialog open>
        <LinkForm db={base} onDone={() => {}} />
      </Dialog>,
      client,
    ))
}

describe('linking an app', () => {
  it('offers moving an app from the database of the same kind it uses now', () => {
    const old: Database = { ...base, name: 'old-db', links: [{ site: 'shop', vars: { DATABASE_URL: 'url' }, created_at: '' }] }
    const html = render([old, base])
    expect(html).toContain('Switch from old-db to new-db')
    expect(html).toContain('in the same variables (DATABASE_URL)')
    expect(html).toContain('Switch database')
    expect(html).not.toContain('Variables the app gets')
  })

  it('links as before when the app uses no other database of this kind', () => {
    const mongo: Database = { ...base, name: 'mg', engine: 'mongodb', links: [{ site: 'shop', vars: { MONGO_URL: 'url' }, created_at: '' }] }
    const html = render([mongo, base])
    expect(html).not.toContain('Switch from')
    expect(html).toContain('Variables the app gets')
    expect(html).toContain('Link app')
  })
})
