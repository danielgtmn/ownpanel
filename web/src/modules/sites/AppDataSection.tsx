import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { Field, FieldDescription, FieldLabel } from '@ui-sdk/react/field'
import { Input } from '@ui-sdk/react/input'
import { toast } from '@ui-sdk/react/toast'
import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { formatDateTime, isoTimestamp } from '../../shared/format/index.ts'
import { useMutation, useQuery, useQueryClient } from '../../shared/query/index.ts'
import { ErrorState, LoadingState, Section } from '../../shared/ui/index.ts'
import { usedPercent } from './app.ts'
import {
  dataUsedText,
  formatDataSize,
  appDataKey,
  getAppData,
  getAppDataBackups,
  parseLimitMB,
  restoreAppData,
  setAppDataLimit,
  type AppData,
  type AppDataBackup,
  type AppDataBackups,
} from './appData.ts'

type Props = {
  site: string
}

/**
 * The data an app keeps: how much it uses of its limit, the limit
 * (administrators), and getting it back from a backup.
 */
export function AppDataSection({ site }: Props) {
  const queryClient = useQueryClient()
  const query = useQuery({
    queryKey: appDataKey(site),
    queryFn: ({ signal }) => getAppData(site, signal),
  })

  return (
    <Section
      title="Stored data"
      description="Files the app saves stay when a new version goes live and when the app or the server restarts. They are deleted with the site."
    >
      {query.isError && !query.data ? (
        <ErrorState title="Couldn't load the stored data" message={errorMessage(query.error)} onRetry={() => query.refetch()} />
      ) : !query.data ? (
        <LoadingState label="Loading the stored data…" />
      ) : (
        <AppDataBody
          site={site}
          data={query.data}
          onSaved={(d) => queryClient.setQueryData(appDataKey(site), d)}
          onRestored={async () => {
            await query.refetch()
          }}
        />
      )}
    </Section>
  )
}

/** What the section shows once the data is known. */
export function AppDataBody({
  site,
  data,
  onSaved,
  onRestored,
}: {
  site: string
  data: AppData
  onSaved: (d: AppData) => void
  onRestored: () => Promise<void>
}) {
  return (
    <>
      <DataUsage data={data} />
      {data.message ? (
        <p className="form-error" role="alert">
          {data.message}
        </p>
      ) : null}
      {data.can_set_limit ? <LimitForm key={data.limit_bytes} site={site} data={data} onSaved={onSaved} /> : null}
      {data.can_restore ? <DataBackups site={site} onRestored={onRestored} /> : null}
    </>
  )
}

function DataUsage({ data }: { data: AppData }) {
  if (data.state === 'none' || data.state === 'new') {
    return (
      <p className="muted">
        Nothing stored yet. The app keeps its files in the folder <code>{data.path}</code>, which it gets when its first
        version starts.
      </p>
    )
  }
  const percent = usedPercent(data.used_bytes, data.limit_bytes)
  const text = dataUsedText(data)
  return (
    <>
      <p className="muted">
        The app keeps its files in the folder <code>{data.path}</code>. During a switch to a new version, both versions use
        it for a few seconds.
      </p>
      <dl className="app-usage">
        <div className="app-usage-row">
          <dt>Space</dt>
          <dd>
            <span>{data.state === 'restoring' ? `${text} · being restored` : text}</span>
            <span
              className="app-meter"
              role="meter"
              aria-label="Space of the stored data"
              aria-valuemin={0}
              aria-valuemax={100}
              aria-valuenow={percent}
              aria-valuetext={text}
              data-high={percent >= 90 ? '' : undefined}
            >
              <span className="app-meter-fill" style={{ width: `${percent}%` }} />
            </span>
          </dd>
        </div>
        {data.files_limit > 0 ? (
          <div className="app-usage-row">
            <dt>Files and folders</dt>
            <dd>
              <span>
                {data.files.toLocaleString()} of {data.files_limit.toLocaleString()}
              </span>
            </dd>
          </div>
        ) : null}
      </dl>
    </>
  )
}

function LimitForm({ site, data, onSaved }: { site: string; data: AppData; onSaved: (d: AppData) => void }) {
  const [text, setText] = useState(String(Math.round(data.limit_bytes / (1 << 20))))
  const [error, setError] = useState<string | null>(null)
  const saveLimit = useMutation({ mutationFn: (bytes: number) => setAppDataLimit(site, bytes) })
  const busy = saveLimit.isPending
  const changed = text !== String(Math.round(data.limit_bytes / (1 << 20)))

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const parsed = parseLimitMB(text, data)
    if ('error' in parsed) {
      setError(parsed.error)
      return
    }
    try {
      onSaved(await saveLimit.mutateAsync(parsed.bytes))
      toast.success('The limit of the stored data was changed.')
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  return (
    <form className="form app-data-part" onSubmit={save} noValidate>
      <Field name="data_limit" invalid={error ? true : undefined}>
        <FieldLabel>Limit in MB</FieldLabel>
        <Input
          value={text}
          inputMode="numeric"
          autoComplete="off"
          onValueChange={(value) => {
            setText(value)
            setError(null)
          }}
        />
        <FieldDescription>
          {data.max_limit_bytes
            ? `At most ${Math.floor(data.max_limit_bytes / (1 << 20))} MB: the apps on this server share the room for stored data. Only administrators change it.`
            : 'Only administrators change it.'}
        </FieldDescription>
      </Field>
      {error ? (
        <p className="form-error" role="alert">
          {error}
        </p>
      ) : null}
      <div className="form-actions">
        <Button type="submit" disabled={busy || !changed}>
          {busy ? 'Saving…' : 'Save limit'}
        </Button>
      </div>
    </form>
  )
}

type BackupsState =
  | { kind: 'idle' }
  | { kind: 'loading' }
  | { kind: 'failed'; message: string }
  | { kind: 'loaded'; data: AppDataBackups }

function DataBackups({ site, onRestored }: { site: string; onRestored: () => Promise<void> }) {
  const [state, setState] = useState<BackupsState>({ kind: 'idle' })
  const restore = useMutation({
    mutationFn: (b: AppDataBackup) => restoreAppData(site, b),
    meta: { errorToast: true },
  })

  async function look() {
    setState({ kind: 'loading' })
    try {
      setState({ kind: 'loaded', data: await getAppDataBackups(site) })
    } catch (err) {
      setState({ kind: 'failed', message: errorMessage(err) })
    }
  }

  async function restoreFrom(b: AppDataBackup) {
    const when = formatDateTime(b.backup_time)
    const yes = await confirm({
      title: 'Replace the stored data?',
      description: `The data the app keeps now is replaced with the data from the backup of ${when}. Everything saved since then is lost. Until it is swapped in, the restored data needs room next to the data the app keeps now, within the app's limit. The app stops for a moment while the data is swapped.`,
      confirmLabel: 'Replace data',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    try {
      await restore.mutateAsync(b)
      toast.success(`The data from the backup of ${when} is back.`)
    } catch {
      // The toast is already shown (meta.errorToast).
    }
    await onRestored()
  }

  return (
    <div className="app-data-part">
      <div className="app-data-row">
        <p className="muted">Get the data back as it was in a backup.</p>
        <Button onClick={look} disabled={state.kind === 'loading'}>
          {state.kind === 'idle' ? 'Restore from a backup' : 'Look in backups again'}
        </Button>
      </div>
      {state.kind === 'loading' ? (
        <LoadingState label="Looking through the backups…" />
      ) : state.kind === 'failed' ? (
        <p className="form-error" role="alert">
          {state.message}
        </p>
      ) : state.kind === 'loaded' ? (
        <>
          {state.data.problems.map((p) => (
            <p key={p.target} className="form-error" role="alert">
              Could not look in “{p.target_name}”: {p.error}
            </p>
          ))}
          {state.data.excluded ? (
            <p className="muted">This site is left out of backups, so backups made since then hold none of its data.</p>
          ) : null}
          {state.data.backups.length === 0 ? (
            <p className="muted">No backup holds data of this app yet.</p>
          ) : (
            <ul className="version-list" aria-label="Backups of the stored data">
              {state.data.backups.map((b) => (
                <li key={`${b.target}/${b.backup}`} className="version-row">
                  <div className="version-main">
                    <time dateTime={isoTimestamp(b.backup_time)}>{formatDateTime(b.backup_time)}</time>
                    <span className="muted">
                      {formatDataSize(b.bytes)} in {b.files.toLocaleString()} files · on “{b.target_name}”
                    </span>
                  </div>
                  <div className="version-actions">
                    <Button pendingAnnouncement="Restoring the data" onClick={() => restoreFrom(b)}>
                      Restore<span className="visually-hidden"> (backup of {formatDateTime(b.backup_time)})</span>
                    </Button>
                  </div>
                </li>
              ))}
            </ul>
          )}
        </>
      ) : null}
    </div>
  )
}
