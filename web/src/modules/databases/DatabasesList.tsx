import { Button } from '@ui-sdk/react/button'
import { useState } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { ADD, AREA } from '../../shared/areas/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { clearQuery, hrefFor, navigate, useSearchParams } from '../../shared/routing/index.ts'
import { EmptyState, ErrorState, LoadingState, PageHeader, Section, StatusBadge } from '../../shared/ui/index.ts'
import { AddDatabaseDialog } from './AddDatabaseDialog.tsx'
import { createDatabase, databasesKey, listDatabases } from './api.ts'
import { PasswordDialog, type ShownPassword } from './PasswordDialog.tsx'
import { databaseState, formatSize } from './rules.ts'
import type { Database, NewDatabase } from './types.ts'

function DatabaseRow({ db }: { db: Database }) {
  const state = databaseState(db)
  const apps = db.links.length
  return (
    <li className="record-row">
      <div className="record-main">
        <h3 className="record-title">
          <a href={hrefFor('databases', db.name)}>{db.name}</a>
        </h3>
        <ul className="record-facts">
          <li>
            <StatusBadge tone={state.tone}>{state.label}</StatusBadge>
          </li>
          <li>
            {db.engine_label} {db.major}
          </li>
          {db.data ? <li>{formatSize(db.data.used_bytes)} used</li> : null}
          <li>{apps === 0 ? 'No app linked' : apps === 1 ? '1 app linked' : `${apps} apps linked`}</li>
        </ul>
      </div>
    </li>
  )
}

export function DatabasesList() {
  const query = useQuery({
    queryKey: databasesKey,
    queryFn: ({ signal }) => listDatabases(signal),
    refetchInterval: (q) => (q.state.data?.databases.some((d) => databaseState(d).busy) ? 3000 : false),
  })
  const params = useSearchParams()
  const [adding, setAdding] = useState(params.get('new') === '1')
  const [shown, setShown] = useState<ShownPassword | null>(null)
  // The password is shown once from state, never kept with the mutation.
  const create = useMutation({ mutationFn: createDatabase, gcTime: 0 })
  usePageTitle(AREA.databases)

  async function add(db: NewDatabase) {
    const created = await create.mutateAsync(db)
    setAdding(false)
    clearQuery()
    setShown({ name: created.name, password: created.password ?? '', address: created.connection.url, isNew: true })
  }

  const offered = query.data?.offered ?? false
  const addButton = (
    <Button data-variant="solid" onClick={() => setAdding(true)} disabled={!offered}>
      {ADD.database}
    </Button>
  )
  const list = query.data?.databases ?? []

  return (
    <>
      <PageHeader
        title={AREA.databases}
        description="Databases run on this server next to your apps. Link one to an app and it gets everything it needs to connect."
        actions={query.status === 'success' && list.length > 0 ? addButton : null}
      />
      {query.status === 'pending' ? <LoadingState label="Loading your databases…" /> : null}
      {query.status === 'error' ? (
        <ErrorState title="Couldn't load your databases" message={errorMessage(query.error)} onRetry={() => query.refetch()} />
      ) : null}
      {query.status === 'success' && !offered ? (
        <p className="muted database-note">This server can't run databases right now: it runs no apps. An administrator sets that up.</p>
      ) : null}
      {query.status === 'success' && list.length === 0 ? (
        <EmptyState
          title="No databases yet"
          description="Add a database when an app needs one to keep its data."
          action={addButton}
        />
      ) : null}
      {query.status === 'success' && list.length > 0 ? (
        <Section title="Your databases">
          <ul className="record-list" aria-label="Your databases">
            {list.map((db) => (
              <DatabaseRow key={db.name} db={db} />
            ))}
          </ul>
        </Section>
      ) : null}
      {query.data ? (
        <AddDatabaseDialog
          open={adding}
          onOpenChange={(open) => {
            setAdding(open)
            if (!open) clearQuery()
          }}
          list={query.data}
          onSubmit={add}
        />
      ) : null}
      <PasswordDialog
        shown={shown}
        onClose={() => {
          const name = shown?.name
          setShown(null)
          if (name) navigate('databases', name)
        }}
      />
    </>
  )
}
