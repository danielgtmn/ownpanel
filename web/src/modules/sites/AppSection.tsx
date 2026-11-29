import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { errorMessage, isNotFound } from '../../shared/api/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { Section, StatusBadge } from '../../shared/ui/index.ts'
import {
  appStateText,
  formatLogSize,
  getAppLog,
  getSiteApp,
  keepNewest,
  lastProblemText,
  lineTime,
  liveLogUrl,
  parseLogEvent,
  restartApp,
  restartsText,
  stopApp,
  usageRows,
  usedPercent,
  versionLabel,
  type AppLogLine,
  type AppVersion,
  type SiteApp,
} from './app.ts'

// How often the state is read again while the page is open, and how many
// lines of output the page holds.
const REFRESH_MS = 5000
const MAX_LINES = 2000
const MAX_CHARS = 1_000_000

/** Reads the site's app again and again; null while it isn't one (or not known yet). */
function useSiteApp(site: string): {
  app: SiteApp | null
  reload: () => Promise<void>
} {
  const query = useQuery({
    queryKey: ['sites', site, 'app'],
    queryFn: async ({ signal }) => {
      try {
        return await getSiteApp(site, signal)
      } catch (error) {
        // Not an app (or no longer): nothing to show.
        if (isNotFound(error)) return null
        throw error
      }
    },
    // Read again while the page is visible. Other errors keep what is shown.
    refetchInterval: REFRESH_MS,
  })

  return {
    app: query.data ?? null,
    reload: async () => {
      await query.refetch()
    },
  }
}

export function UsageMeters({ version }: { version: AppVersion }) {
  const rows = usageRows(version)
  if (rows.length === 0) return null
  return (
    <dl className="app-usage">
      {rows.map((row) => {
        const percent = usedPercent(row.used, row.limit)
        return (
          <div key={row.label} className="app-usage-row">
            <dt>{row.label}</dt>
            <dd>
              <span>{row.value}</span>
              <span
                className="app-meter"
                role="meter"
                aria-label={row.label}
                aria-valuemin={0}
                aria-valuemax={100}
                aria-valuenow={percent}
                aria-valuetext={row.value}
                data-high={percent >= 90 ? '' : undefined}
              >
                <span className="app-meter-fill" style={{ width: `${percent}%` }} />
              </span>
            </dd>
          </div>
        )
      })}
    </dl>
  )
}

export function AppVersionState({ version, now }: { version: AppVersion; now?: number }) {
  const state = appStateText(version, now)
  const problem = lastProblemText(version)
  const restarts = restartsText(version)
  return (
    <div className="app-state">
      <div className="app-state-head">
        <StatusBadge tone={state.tone}>{state.label}</StatusBadge>
        {version.live ? null : <span className="muted">{versionLabel(version)}</span>}
      </div>
      <p>{state.text}</p>
      {restarts ? <p className="muted">{restarts}</p> : null}
      {problem && version.state !== 'stopped' ? <p className="muted">{problem}</p> : null}
      <UsageMeters version={version} />
    </div>
  )
}

type LogState = { lines: AppLogLine[]; live: boolean; note: string }

/** The output of a version: the end of it, then every new line while the page is open. */
function useAppOutput(site: string, version: string): LogState {
  const [state, setState] = useState<LogState>({
    lines: [],
    live: false,
    note: 'Loading the output…',
  })

  useEffect(() => {
    let closed = false
    let source: EventSource | null = null
    let retry: number | undefined

    function open() {
      if (closed) return
      if (typeof EventSource === 'undefined') {
        // No live output in this browser: read the end of it again and again.
        void getAppLog(site, version)
          .then(
            (log) =>
              !closed &&
              setState({
                lines: keepNewest(log.lines, MAX_LINES, MAX_CHARS),
                live: false,
                note: '',
              }),
          )
          .catch(
            (error: unknown) =>
              !closed &&
              setState((s) => ({
                ...s,
                note: `Couldn't load the output: ${errorMessage(error)}`,
              })),
          )
        retry = window.setTimeout(open, REFRESH_MS)
        return
      }
      const es = new EventSource(liveLogUrl(site, version))
      source = es
      let fresh = true
      es.addEventListener('version', () => {
        fresh = true
        setState((s) => ({ ...s, live: true, note: '' }))
      })
      es.addEventListener('line', (event) => {
        const line = parseLogEvent((event as MessageEvent<string>).data)
        if (!line) return
        setState((s) => {
          // A new connection sends the end of the output again.
          const lines = fresh ? [line] : keepNewest([...s.lines, line], MAX_LINES, MAX_CHARS)
          fresh = false
          return { lines, live: true, note: '' }
        })
      })
      const reopen = () => {
        es.close()
        if (source === es) source = null
        setState((s) => ({
          ...s,
          live: false,
          note: s.lines.length ? '' : 'Waiting for output…',
        }))
        if (!closed) retry = window.setTimeout(open, REFRESH_MS)
      }
      es.addEventListener('end', reopen)
      es.addEventListener('error', reopen)
    }

    open()
    return () => {
      closed = true
      source?.close()
      window.clearTimeout(retry)
    }
  }, [site, version])

  return state
}

export function OutputLines({ lines }: { lines: AppLogLine[] }) {
  return (
    <>
      {lines.map((l, i) => (
        <span key={i} className="app-log-line">
          <time dateTime={l.time} className="app-log-time">
            {lineTime(l.time)}
          </time>{' '}
          {l.text}
          {'\n'}
        </span>
      ))}
    </>
  )
}

function AppOutput({ site, version }: { site: string; version: AppVersion }) {
  const log = useAppOutput(site, version.version)
  const box = useRef<HTMLPreElement>(null)
  const atEnd = useRef(true)

  // Stay at the newest line unless the reader scrolled up.
  useLayoutEffect(() => {
    const el = box.current
    if (el && atEnd.current) el.scrollTop = el.scrollHeight
  }, [log.lines])

  function onScroll() {
    const el = box.current
    if (el) atEnd.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24
  }

  let note = log.note
  if (!note && log.lines.length === 0) note = 'Nothing printed yet.'
  return (
    <section className="run-log app-log" aria-label="Output of the app">
      <div className="app-log-head">
        <h3 className="run-log-title">Output</h3>
        <span className="muted app-log-live" aria-live="polite">
          {log.live ? 'Live' : 'Not live, trying again…'}
        </span>
      </div>
      {log.lines.length > 0 ? (
        <pre ref={box} className="run-log-text app-log-text" tabIndex={0} onScroll={onScroll}>
          <OutputLines lines={log.lines} />
        </pre>
      ) : null}
      {note ? <p className="muted">{note}</p> : null}
      <p className="muted">
        Values of secret variables are hidden. The output is kept up to {formatLogSize(version.limits.log_bytes)}; older
        output is dropped.
      </p>
    </section>
  )
}

function VersionControls({
  site,
  version,
  onChanged,
}: {
  site: string
  version: AppVersion
  onChanged: () => Promise<void>
}) {
  const restartVersion = useMutation({ mutationFn: () => restartApp(site, version.version) })
  const stopVersion = useMutation({ mutationFn: () => stopApp(site, version.version) })
  const busy = restartVersion.isPending || stopVersion.isPending
  const stopped = version.stopped

  async function restart() {
    try {
      await restartVersion.mutateAsync()
      toast.success(stopped ? 'The app was started.' : 'The app was started again.')
    } catch (error) {
      toast.error(errorMessage(error))
    } finally {
      await onChanged()
    }
  }

  async function stop() {
    const yes = await confirm({
      title: 'Stop the app?',
      description: 'Visitors get an error until you start it again. It stays stopped when the server restarts.',
      confirmLabel: 'Stop app',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    try {
      await stopVersion.mutateAsync()
      toast.success('The app was stopped.')
    } catch (error) {
      toast.error(errorMessage(error))
    } finally {
      await onChanged()
    }
  }

  return (
    <div className="app-controls">
      <Button onClick={restart} disabled={busy}>
        {stopped ? 'Start' : 'Restart'}
        {version.live ? null : <span className="visually-hidden"> version {version.version}</span>}
      </Button>
      {stopped ? null : (
        <Button data-variant="destructive" onClick={stop} disabled={busy}>
          Stop
          {version.live ? null : <span className="visually-hidden"> version {version.version}</span>}
        </Button>
      )}
    </div>
  )
}

export function AppSection({ site }: { site: string }) {
  const { app, reload } = useSiteApp(site)
  const [shown, setShown] = useState<string | null>(null)
  if (!app || app.versions.length === 0) return null
  const current = app.versions.find((v) => v.version === shown) ?? app.versions[0]
  const others = app.versions.filter((v) => v !== app.versions[0])

  return (
    <Section title="App" description="The program of this site that answers visitors. It keeps running on the server.">
      <div className="app-version">
        <AppVersionState version={app.versions[0]} />
        <VersionControls site={site} version={app.versions[0]} onChanged={reload} />
      </div>
      {others.length > 0 ? (
        <details className="app-others">
          <summary>Other versions on the server ({others.length})</summary>
          {others.map((v) => (
            <div key={v.version} className="app-version">
              <AppVersionState version={v} />
              <div className="app-controls">
                <VersionControls site={site} version={v} onChanged={reload} />
                <Button onClick={() => setShown(v.version)} disabled={current.version === v.version}>
                  Show output
                  <span className="visually-hidden"> of version {v.version}</span>
                </Button>
              </div>
            </div>
          ))}
        </details>
      ) : null}
      {current !== app.versions[0] ? (
        <p className="muted">
          Output of {versionLabel(current).replace(/^Version/, 'version')}.{' '}
          <button type="button" className="app-link-button" onClick={() => setShown(null)}>
            Show the output of the {app.versions[0].live ? 'live' : 'newest'} version
          </button>
        </p>
      ) : null}
      <AppOutput key={current.version} site={site} version={current} />
    </Section>
  )
}
