import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { toast } from '@ui-sdk/react/toast'
import { useState, type FormEvent, type ReactNode } from 'react'
import { ApiError, errorMessage } from '../../shared/api/index.ts'
import { formatDateTime, isoTimestamp } from '../../shared/format/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation, useQuery, wentThrough } from '../../shared/query/index.ts'
import { hrefFor, navigate } from '../../shared/routing/index.ts'
import { ArrowLeftIcon, copyText, ErrorState, LoadingState, PageHeader, Section, StatusBadge } from '../../shared/ui/index.ts'
import {
  APP_NEEDS_DATABASE,
  databaseKey,
  deleteDatabase,
  getDatabase,
  getDatabaseBackups,
  resetDatabasePassword,
  restoreDatabase,
  setDatabaseLimits,
  unlinkDatabase,
} from './api.ts'
import { LinkDialog } from './LinkDialog.tsx'
import { OutsideSection } from './OutsideSection.tsx'
import { PasswordDialog, type ShownPassword } from './PasswordDialog.tsx'
import { databaseState, describeVars, engineNote, formatSize, usedPercent } from './rules.ts'
import type { Database, DatabaseBackup, DatabaseBackups } from './types.ts'

const MB = 1 << 20

const backLink = (
  <a className="inline-link" href={hrefFor('databases')}>
    <ArrowLeftIcon />
    All databases
  </a>
)

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="database-fact">
      <dt>{label}</dt>
      <dd>{children}</dd>
    </div>
  )
}

export function DatabaseDetail({ name }: { name: string }) {
  const query = useQuery({
    queryKey: databaseKey(name),
    queryFn: ({ signal }) => getDatabase(name, signal),
    refetchInterval: (q) => (q.state.data && databaseState(q.state.data).busy ? 3000 : false),
  })
  const [shown, setShown] = useState<ShownPassword | null>(null)
  usePageTitle(name)

  if (query.isError && !query.data) {
    return (
      <>
        <PageHeader title={name} back={backLink} />
        <ErrorState title="Couldn't load the database" message={errorMessage(query.error)} onRetry={() => query.refetch()} />
      </>
    )
  }
  if (!query.data) {
    return (
      <>
        <PageHeader title={name} back={backLink} />
        <LoadingState label="Loading the database…" />
      </>
    )
  }
  const db = query.data
  const state = databaseState(db)
  return (
    <>
      <PageHeader
        title={db.name}
        back={backLink}
        description={`${db.engine_label} ${db.major}`}
        meta={<StatusBadge tone={state.tone}>{state.label}</StatusBadge>}
      />
      <StatusSection db={db} />
      <ConnectionSection db={db} onPassword={setShown} />
      <OutsideSection key={`${db.connection.outside?.port ?? 0}/${db.connection.outside?.allow.join(',') ?? ''}`} db={db} />
      <LinksSection db={db} />
      {db.can_set_limits && db.state === 'ready' ? <LimitsSection key={`${db.memory_bytes}/${db.data?.limit_bytes}`} db={db} /> : null}
      {db.can_change && db.state === 'ready' ? <BackupsSection db={db} /> : null}
      {db.can_change ? <DeleteSection db={db} /> : null}
      <PasswordDialog shown={shown} onClose={() => setShown(null)} />
    </>
  )
}

function StatusSection({ db }: { db: Database }) {
  const st = db.status
  const message = db.message || st?.message
  const percent = db.data ? usedPercent(db.data.used_bytes, db.data.limit_bytes) : 0
  const note = engineNote(db.engine)
  return (
    <Section title="How it runs">
      {note ? <p className="muted">{note}</p> : null}
      {db.state === 'creating' ? (
        <p className="muted">The database is being set up. The first start takes a minute or two.</p>
      ) : null}
      {message ? (
        <p className={db.state === 'failed' || (st && !st.ready) ? 'form-error' : 'muted'} role={db.state === 'failed' ? 'alert' : undefined}>
          {message}
        </p>
      ) : null}
      <dl className="database-facts">
        {db.data ? (
          <Fact label="Space">
            <span>
              {formatSize(db.data.used_bytes)} of {formatSize(db.data.limit_bytes)} used
            </span>
            <span
              className="database-meter"
              role="meter"
              aria-label="Space of the database"
              aria-valuemin={0}
              aria-valuemax={100}
              aria-valuenow={percent}
              data-high={percent >= 90 ? '' : undefined}
            >
              <span className="database-meter-fill" style={{ width: `${percent}%` }} />
            </span>
          </Fact>
        ) : null}
        {st?.memory_used_bytes ? (
          <Fact label="Memory">
            {formatSize(st.memory_used_bytes)}
            {db.memory_bytes ? ` of ${formatSize(db.memory_bytes)}` : ''}
          </Fact>
        ) : null}
        {st && st.restarts > 0 ? <Fact label="Restarts">{st.restarts}</Fact> : null}
        {db.owner ? <Fact label="Owner">{db.owner}</Fact> : null}
        <Fact label="Added">
          <time dateTime={isoTimestamp(db.created_at)}>{formatDateTime(db.created_at)}</time>
        </Fact>
      </dl>
    </Section>
  )
}

function CopyValue({ label, value }: { label: string; value: string }) {
  return (
    <Fact label={label}>
      <code className="database-value">{value}</code>
      <Button onClick={() => copyText(value)}>
        Copy<span className="visually-hidden"> {label.toLowerCase()}</span>
      </Button>
    </Fact>
  )
}

function ConnectionSection({ db, onPassword }: { db: Database; onPassword: (p: ShownPassword) => void }) {
  const reset = useMutation({ mutationFn: () => resetDatabasePassword(db.name), gcTime: 0, meta: { errorToast: true } })
  const c = db.connection

  async function newPassword() {
    const apps = db.links.length
    const yes = await confirm({
      title: 'Make a new password?',
      description:
        apps > 0
          ? `The old password stops working at once. The ${apps === 1 ? 'linked app starts' : `${apps} linked apps start`} again with the new one; the database restarts for a few seconds.`
          : 'The old password stops working at once. The database restarts for a few seconds.',
      confirmLabel: 'Make new password',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    try {
      const got = await reset.mutateAsync()
      onPassword({
        name: got.name,
        password: got.password ?? '',
        address: got.connection.url,
        outsideAddress: got.connection.outside?.url,
        isNew: false,
        problems: got.problems,
      })
    } catch {
      // The toast is already shown (meta.errorToast).
    }
  }

  return (
    <Section
      title="Connecting"
      description={
        c.outside
          ? 'Apps on this server that are linked to the database reach it through a folder only they see.'
          : "Apps on this server that are linked to the database reach it through a folder only they see. It can't be reached from outside the server."
      }
    >
      <dl className="database-facts">
        <CopyValue label="Connection address" value={c.url} />
        <CopyValue label="Connection folder" value={c.host} />
        <Fact label="Port">{c.port}</Fact>
        <Fact label="User name">
          <code className="database-value">{c.user}</code>
        </Fact>
        <Fact label="Database name">
          <code className="database-value">{c.database}</code>
        </Fact>
      </dl>
      <div className="database-row">
        <p className="muted">The password was shown once, when the database was added. Linked apps get it by themselves.</p>
        {db.can_change && db.state === 'ready' ? (
          <Button onClick={newPassword} pendingAnnouncement="Making a new password" disabled={reset.isPending}>
            Make a new password
          </Button>
        ) : null}
      </div>
    </Section>
  )
}

// needsDatabase: the change failed because an app doesn't start without the database.
function needsDatabase(err: unknown): err is ApiError {
  return err instanceof ApiError && err.code === APP_NEEDS_DATABASE
}

// Asks whether apps that don't start without the database may be stopped; reason is the server's
// refusal, which names the app.
function confirmStop(reason: string, what: 'unlink' | 'delete') {
  return confirm({
    title: what === 'unlink' ? 'Unlink and stop the app?' : 'Delete the database and stop the app?',
    description: `${reason}. ${
      what === 'unlink' ? 'Unlinking it anyway' : 'Deleting the database anyway'
    } stops the app until you give it another database or change its settings; nothing keeps the old connection.`,
    confirmLabel: what === 'unlink' ? 'Unlink and stop app' : 'Delete and stop app',
    cancelLabel: 'Cancel',
  })
}

function LinksSection({ db }: { db: Database }) {
  const [linking, setLinking] = useState(false)
  const unlink = useMutation({
    mutationFn: (v: { site: string; stop: boolean }) => unlinkDatabase(db.name, v.site, v.stop),
    meta: { errorToast: (err) => (needsDatabase(err) ? null : undefined) },
  })

  async function remove(site: string) {
    const yes = await confirm({
      title: `Unlink ${site}?`,
      description: `${site} starts again without the database and its variables. Its data in the database stays.`,
      confirmLabel: 'Unlink app',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    let got: Database
    try {
      got = await unlink.mutateAsync({ site, stop: false })
    } catch (err) {
      if (!needsDatabase(err) || !(await confirmStop(firstSentence(err.message), 'unlink'))) return
      try {
        got = await unlink.mutateAsync({ site, stop: true })
      } catch {
        return // The toast is already shown.
      }
    }
    const problems = got.problems ?? []
    if (problems.length > 0) toast.warning(problems.join(' '))
    else toast.success(`${site} was unlinked.`)
  }

  const canLink = db.can_change && db.state === 'ready'
  const linkButton = canLink ? <Button onClick={() => setLinking(true)}>Link an app</Button> : null
  return (
    <Section
      title="Linked apps"
      description="A linked app gets the connection in its variables and starts again with them, without a break for visitors."
      actions={db.links.length > 0 ? linkButton : null}
    >
      {db.links.length === 0 ? (
        <div className="database-row">
          <p className="muted">No app is linked to this database.</p>
          {linkButton}
        </div>
      ) : (
        <ul className="record-list" aria-label="Linked apps">
          {db.links.map((l) => (
            <li key={l.site} className="record-row">
              <div className="record-main">
                <h3 className="record-title">
                  <a href={hrefFor('sites', l.site)}>{l.site}</a>
                </h3>
                <ul className="record-facts">
                  {describeVars(l.vars).map((v) => (
                    <li key={v}>
                      <code>{v}</code>
                    </li>
                  ))}
                </ul>
              </div>
              {db.can_change ? (
                <div className="record-actions">
                  <Button pendingAnnouncement="Unlinking" onClick={() => remove(l.site)}>
                    Unlink<span className="visually-hidden"> {l.site}</span>
                  </Button>
                </div>
              ) : null}
            </li>
          ))}
        </ul>
      )}
      <LinkDialog open={linking} onOpenChange={setLinking} db={db} />
    </Section>
  )
}

// A refusal without what it asks to do next (". Confirm that…"), which the dialog asks itself.
function firstSentence(message: string): string {
  const i = message.lastIndexOf('. Confirm')
  return i < 0 ? message.replace(/\.$/, '') : message.slice(0, i)
}

function LimitsSection({ db }: { db: Database }) {
  const [memory, setMemory] = useState(db.memory_bytes ? String(Math.round(db.memory_bytes / MB)) : '')
  const [data, setData] = useState(db.data ? String(Math.round(db.data.limit_bytes / MB)) : '')
  const [error, setError] = useState<string | null>(null)
  const save = useMutation({ mutationFn: (l: { memory_mb?: number; data_mb?: number }) => setDatabaseLimits(db.name, l) })

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const limits: { memory_mb?: number; data_mb?: number } = {}
    const mem = Number(memory.trim())
    if (memory.trim() && (!Number.isInteger(mem) || mem < 64)) return setError('Enter the memory as a whole number of MB, at least 64.')
    if (memory.trim() && mem * MB !== db.memory_bytes) limits.memory_mb = mem
    const d = Number(data.trim())
    if (data.trim() && (!Number.isInteger(d) || d < 16)) return setError('Enter the space as a whole number of MB, at least 16.')
    if (data.trim() && db.data && d * MB !== db.data.limit_bytes) limits.data_mb = d
    if (limits.memory_mb === undefined && limits.data_mb === undefined) return setError('Nothing was changed.')
    setError(null)
    try {
      await save.mutateAsync(limits)
      toast.success('The limits were changed.')
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  return (
    <Section title="Limits" description="Only administrators change them. A new memory limit restarts the database for a few seconds.">
      <form className="form database-limits" onSubmit={submit} noValidate>
        <Field name="memory">
          <FieldLabel>Memory in MB</FieldLabel>
          <Input value={memory} inputMode="numeric" autoComplete="off" onValueChange={(v) => { setMemory(v); setError(null) }} />
        </Field>
        <Field name="data">
          <FieldLabel>Space in MB</FieldLabel>
          <Input value={data} inputMode="numeric" autoComplete="off" onValueChange={(v) => { setData(v); setError(null) }} />
          {db.data?.max_limit_bytes ? (
            <FieldDescription>At most {Math.floor(db.data.max_limit_bytes / MB)} MB.</FieldDescription>
          ) : null}
        </Field>
        {error ? (
          <p className="form-error" role="alert">
            {error}
          </p>
        ) : null}
        <div className="form-actions">
          <Button type="submit" disabled={save.isPending}>
            {save.isPending ? 'Saving…' : 'Save limits'}
          </Button>
        </div>
      </form>
    </Section>
  )
}

type BackupsState =
  | { kind: 'idle' }
  | { kind: 'loading' }
  | { kind: 'failed'; message: string }
  | { kind: 'loaded'; data: DatabaseBackups }

function BackupsSection({ db }: { db: Database }) {
  const [state, setState] = useState<BackupsState>({ kind: 'idle' })
  const restore = useMutation({ mutationFn: (b: DatabaseBackup) => restoreDatabase(db.name, b), meta: { errorToast: true } })

  async function look() {
    setState({ kind: 'loading' })
    try {
      setState({ kind: 'loaded', data: await getDatabaseBackups(db.name) })
    } catch (err) {
      setState({ kind: 'failed', message: errorMessage(err) })
    }
  }

  async function restoreFrom(b: DatabaseBackup) {
    const when = formatDateTime(b.backup_time)
    const yes = await confirm({
      title: 'Restore the database?',
      description: `The content of the database is replaced with the backup of ${when}. Everything saved since then is lost. Linked apps stop while it is restored and start again afterwards.`,
      confirmLabel: 'Restore database',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(restore.mutateAsync(b))) toast.success(`The database is back as it was on ${when}.`)
  }

  return (
    <Section title="Backups" description="Every backup of the sites holds the databases too.">
      <div className="database-row">
        <p className="muted">Get the database back as it was in a backup.</p>
        <Button onClick={look} disabled={state.kind === 'loading'}>
          {state.kind === 'idle' ? 'Restore from a backup' : 'Look in backups again'}
        </Button>
      </div>
      {state.kind === 'loading' ? <LoadingState label="Looking through the backups…" /> : null}
      {state.kind === 'failed' ? (
        <p className="form-error" role="alert">
          {state.message}
        </p>
      ) : null}
      {state.kind === 'loaded' ? (
        <>
          {state.data.problems.map((p) => (
            <p key={p.target} className="form-error" role="alert">
              Could not look in “{p.target_name}”: {p.error}
            </p>
          ))}
          {state.data.backups.length === 0 ? (
            <p className="muted">No backup holds this database yet.</p>
          ) : (
            <ul className="record-list" aria-label="Backups of the database">
              {state.data.backups.map((b) => (
                <li key={`${b.target}/${b.backup}`} className="record-row">
                  <div className="record-main">
                    <h3 className="record-title">
                      <time dateTime={isoTimestamp(b.backup_time)}>{formatDateTime(b.backup_time)}</time>
                    </h3>
                    <ul className="record-facts">
                      <li>{formatSize(b.bytes)}</li>
                      <li>on “{b.target_name}”</li>
                    </ul>
                  </div>
                  <div className="record-actions">
                    <Button pendingAnnouncement="Restoring the database" onClick={() => restoreFrom(b)}>
                      Restore<span className="visually-hidden"> (backup of {formatDateTime(b.backup_time)})</span>
                    </Button>
                  </div>
                </li>
              ))}
            </ul>
          )}
        </>
      ) : null}
    </Section>
  )
}

function DeleteSection({ db }: { db: Database }) {
  const remove = useMutation({
    mutationFn: (v: { unlink: boolean; stop: boolean }) => deleteDatabase(db.name, v.unlink, v.stop),
    meta: { errorToast: (err) => (needsDatabase(err) ? null : undefined) },
    onSuccess: () => navigate('databases'),
  })

  async function del() {
    const apps = db.links.length
    const yes = await confirm({
      title: `Delete ${db.name}?`,
      description:
        apps > 0
          ? `All its data is deleted. ${apps === 1 ? 'The linked app is' : `The ${apps} linked apps are`} unlinked first and start again without it. This can't be undone.`
          : "All its data is deleted. This can't be undone.",
      confirmLabel: 'Delete database',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    try {
      await remove.mutateAsync({ unlink: apps > 0, stop: false })
    } catch (err) {
      if (!needsDatabase(err) || !(await confirmStop(firstSentence(err.message), 'delete'))) return
      if (!(await wentThrough(remove.mutateAsync({ unlink: true, stop: true })))) return
    }
    toast.success(`${db.name} was deleted.`)
  }

  return (
    <Section title="Delete database" description="Deletes the database with all its data." tone="danger">
      <div className="database-row">
        <p className="muted">Backups made before keep their copy until they are pruned.</p>
        <Button data-variant="destructive" pendingAnnouncement="Deleting" onClick={del}>
          Delete database
        </Button>
      </div>
    </Section>
  )
}
