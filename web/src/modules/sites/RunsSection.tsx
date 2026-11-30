import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { toast } from '@ui-sdk/react/toast'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { formatDateTime, isoTimestamp } from '../../shared/format/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { clearQuery, hrefFor, useSearchParams } from '../../shared/routing/index.ts'
import { ErrorState, ExternalIcon, FormDialog, LoadingState, Section, StatusBadge } from '../../shared/ui/index.ts'
import {
  ACTIVE_REFRESH_MS,
  cancelRun,
  getBuildSettings,
  getRunLog,
  LOG_REFRESH_MS,
  runFromQuery,
  settingsSummary,
  type BuildSettings,
} from './builds.ts'
import {
  commitLink,
  getSiteRuns,
  previewLink,
  pullRequestLink,
  runActive,
  runDuration,
  runNote,
  RUNS_REFRESH_MS,
  runTrigger,
} from './runs.ts'
import { tabSegments } from './sitePage.ts'
import { runAuthor, runStatus, type Run } from './source.ts'

const title = 'Builds'
const description = 'Every push to the linked branch and every “Build now” builds and publishes the site; pull requests get a preview.'
const descriptionImage = 'Every “Fetch again” fetches the image and makes it a new version once it answers.'
const descriptionWaiting = 'Pushes to the linked branch are listed here and built once building on the server is available.'

/** The commit's short id, a link to its page on GitHub when known; the image for a run of a ready-made image. */
export function CommitId({ run }: { run: Run }) {
  if (run.image) return <code className="run-commit">{run.image}</code>
  const href = commitLink(run)
  const id = (
    <code className="run-commit" title={run.commit}>
      {run.short_commit}
    </code>
  )
  if (!href) return id
  return (
    <a className="inline-link" href={href} target="_blank" rel="noreferrer noopener">
      {id}
      <span className="visually-hidden"> (open the commit on GitHub)</span>
      <ExternalIcon />
    </a>
  )
}

/** What started a run; for a pull request, a link to it on GitHub. */
function Trigger({ run }: { run: Run }) {
  const href = pullRequestLink(run)
  if (!href) return <>{runTrigger(run)}</>
  return (
    <a className="inline-link" href={href} target="_blank" rel="noreferrer noopener">
      {runTrigger(run)}
      <span className="visually-hidden"> (open it on GitHub)</span>
      <ExternalIcon />
    </a>
  )
}

/** "Open preview" for a run of a pull request whose preview still exists. */
function PreviewLink({ run }: { run: Run }) {
  const href = previewLink(run)
  if (!href) return null
  return (
    <a className="inline-link run-preview" href={href} target="_blank" rel="noreferrer noopener">
      Open preview<span className="visually-hidden"> of {runTrigger(run).toLowerCase()} (opens in a new tab)</span>
      <ExternalIcon />
    </a>
  )
}

const fallbackMessage = (run: Run) =>
  run.image
    ? 'Ready-made image'
    : run.trigger === 'manual'
      ? 'Newest commit of the branch'
      : run.trigger === 'pull_request'
        ? 'No title'
        : 'No message'

/** Time of a run as a <time> element. */
function When({ value }: { value: string }) {
  return <time dateTime={isoTimestamp(value)}>{formatDateTime(value)}</time>
}

type RowProps = { run: Run; onOpen: (run: Run) => void; onCancel?: (run: Run) => void }

/** One run. Message, author and pusher come from the repository: React shows them as text. */
export function RunRow({ run, onOpen, onCancel }: RowProps) {
  const status = runStatus(run)
  const author = run.trigger === 'push' || run.trigger === 'pull_request' ? runAuthor(run) : ''
  const fallback = fallbackMessage(run)
  const note = runNote(run)
  return (
    <li className="record-row run-row" data-preview={run.trigger === 'pull_request' ? '' : undefined}>
      <div className="record-main">
        <p className="run-message">{run.message || <span className="muted">{fallback}</span>}</p>
        <ul className="record-facts">
          <li>
            <CommitId run={run} />
          </li>
          {author ? <li>{author}</li> : null}
          <li>
            <Trigger run={run} />
          </li>
          <li>
            <When value={run.created_at} />
          </li>
        </ul>
        {note ? <p className="run-note">{note}</p> : null}
      </div>
      <div className="run-side">
        <StatusBadge tone={status.tone}>{status.label}</StatusBadge>
        <PreviewLink run={run} />
        <Button onClick={() => onOpen(run)}>
          Details<span className="visually-hidden"> of the build of {run.image ?? run.short_commit}</span>
        </Button>
        {onCancel && runActive(run) ? (
          <Button pendingAnnouncement="Cancelling" onClick={() => onCancel(run)}>
            Cancel<span className="visually-hidden"> the build of {run.image ?? run.short_commit}</span>
          </Button>
        ) : null}
      </div>
    </li>
  )
}

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="run-fact">
      <dt>{label}</dt>
      <dd>{children}</dd>
    </div>
  )
}

type LogState = { text: string; next: number; done: boolean; truncated: boolean; error: string | null }

/** Reads a run's log from where it stopped, again and again while the build runs. */
function useRunLog(site: string, run: Run, enabled: boolean): LogState {
  const [state, setState] = useState<LogState>({ text: '', next: 0, done: false, truncated: false, error: null })
  const active = runActive(run)
  const status = run.status
  useEffect(() => {
    if (!enabled) return
    let stopped = false
    let timer: number | undefined
    let next = 0
    setState({ text: '', next: 0, done: false, truncated: false, error: null })
    const read = async () => {
      try {
        const part = await getRunLog(site, run.id, next)
        if (stopped) return
        next = part.next
        setState((s) => ({ text: s.text + part.text, next, done: part.done, truncated: part.truncated, error: null }))
        if (part.text !== '' && !part.done) {
          void read()
          return
        }
        if (!part.done) timer = window.setTimeout(read, LOG_REFRESH_MS)
      } catch (error) {
        if (!stopped) setState((s) => ({ ...s, error: errorMessage(error) }))
      }
    }
    void read()
    return () => {
      stopped = true
      window.clearTimeout(timer)
    }
    // The status is a dependency so a log that was done waiting is read again once the run ends.
  }, [site, run.id, enabled, active, status])
  return state
}

function RunLog({ site, run, publishingAvailable }: { site: string; run: Run; publishingAvailable: boolean }) {
  const enabled = publishingAvailable && run.status !== 'skipped' && run.status !== 'queued'
  const log = useRunLog(site, run, enabled)
  const box = useRef<HTMLPreElement>(null)
  const follow = useRef(true)
  useEffect(() => {
    const el = box.current
    if (el && follow.current) el.scrollTop = el.scrollHeight
  }, [log.text])

  let note: string | null = null
  if (run.status === 'skipped') note = 'This push was not built: a newer one replaced it before it started.'
  else if (!publishingAvailable) note = 'The output of the build appears here once building on the server is available.'
  else if (run.status === 'queued') note = 'The output appears here once the build starts.'
  else if (log.error) note = `Couldn't load the output: ${log.error}`
  else if (log.done && log.text === '') note = 'There is no output for this build.'
  else if (log.text === '') note = runActive(run) ? 'Waiting for output…' : 'Loading the output…'

  return (
    <section className="run-log" aria-label="Output of the build">
      <h3 className="run-log-title">Output</h3>
      {log.text ? (
        <pre
          ref={box}
          className="run-log-text"
          tabIndex={0}
          aria-label="Output of the build"
          onScroll={(event) => {
            const el = event.currentTarget
            follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24
          }}
        >
          {log.text}
        </pre>
      ) : null}
      {log.truncated ? <p className="muted">The output was longer than the panel keeps: its middle is left out.</p> : null}
      {note ? <p className="muted">{note}</p> : null}
    </section>
  )
}

export function RunDetails({ site, run, publishingAvailable }: { site: string; run: Run; publishingAvailable: boolean }) {
  const status = runStatus(run)
  const note = runNote(run)
  const author = run.trigger === 'push' || run.trigger === 'pull_request' ? runAuthor(run) : ''
  const duration = runDuration(run)
  const preview = previewLink(run)
  return (
    <div className="run-details">
      <div className="run-details-status">
        {/* Says when the build ends; the output itself is not read out line by line. */}
        <span role="status">
          <StatusBadge tone={status.tone}>{status.label}</StatusBadge>
        </span>
        {note ? <p className="run-note">{note}</p> : null}
      </div>
      <dl className="run-facts">
        <Fact label={run.image ? 'Image' : 'Commit'}>
          <CommitId run={run} />
        </Fact>
        <Fact label={run.trigger === 'pull_request' ? 'Title' : 'Message'}>
          {run.message || <span className="muted">{fallbackMessage(run)}</span>}
        </Fact>
        {author ? <Fact label="Author">{author}</Fact> : null}
        {run.trigger === 'push' && run.pusher && run.pusher !== run.author_login ? (
          <Fact label="Pushed by">{run.pusher}</Fact>
        ) : null}
        {run.repository ? <Fact label="Repository">{run.repository}</Fact> : null}
        {run.fork ? (
          <Fact label="Comes from">
            {run.head_repository ? `The fork ${run.head_repository}` : 'A fork that no longer exists'}. Built without
            the site's variables.
          </Fact>
        ) : null}
        {run.branch ? (
          <Fact label="Branch">
            <span className="source-branch">{run.branch}</span>
          </Fact>
        ) : null}
        <Fact label="Started by">
          <Trigger run={run} />
        </Fact>
        <Fact label="Received">
          <When value={run.created_at} />
        </Fact>
        {run.started_at ? (
          <Fact label="Build started">
            <When value={run.started_at} />
          </Fact>
        ) : null}
        {run.finished_at ? (
          <Fact label="Finished">
            <When value={run.finished_at} />
            {duration ? ` (took ${duration})` : ''}
          </Fact>
        ) : null}
        {run.release ? (
          <Fact label="Published as">
            {run.trigger === 'pull_request' ? 'preview, not live, ' : ''}version <code>{run.release}</code>
          </Fact>
        ) : null}
        {preview ? (
          <Fact label="Preview">
            <a className="inline-link" href={preview} target="_blank" rel="noreferrer noopener">
              Open preview<span className="visually-hidden"> (opens in a new tab)</span>
              <ExternalIcon />
            </a>{' '}
            <span className="muted">Anyone with this link can open it until the pull request is closed.</span>
          </Fact>
        ) : run.preview_gone ? (
          <Fact label="Preview">
            <span className="muted">Removed, or replaced by a newer one.</span>
          </Fact>
        ) : null}
      </dl>
      <RunLog site={site} run={run} publishingAvailable={publishingAvailable} />
    </div>
  )
}

function runDescription(run: Run): string {
  if (run.image) return `${runTrigger(run)}: fetches the ready-made image ${run.image}`
  if (run.trigger === 'pull_request') return `${runTrigger(run)} to ${run.repository}, built as a preview that is not live`
  const where = `${run.branch || run.ref} of ${run.repository}`
  return run.trigger === 'manual' ? `${runTrigger(run)}: the newest commit of ${where}` : `${runTrigger(run)} to ${where}`
}

function RunDialog({
  site,
  run,
  publishingAvailable,
  onClose,
  onCancel,
}: {
  site: string
  run: Run | null
  publishingAvailable: boolean
  onClose: () => void
  onCancel: (run: Run) => void
}) {
  // Keep the last run while the dialog closes, so it doesn't empty out.
  const [shown, setShown] = useState(run)
  if (run && run !== shown) setShown(run)
  return (
    <FormDialog
      open={run !== null}
      onOpenChange={(open) => (open ? null : onClose())}
      size="wide"
      title={shown ? `Build of ${shown.image ?? shown.short_commit}` : 'Build'}
      description={shown ? runDescription(shown) : ''}
    >
      {shown ? <RunDetails site={site} run={shown} publishingAvailable={publishingAvailable} /> : null}
      <div className="form-actions">
        {shown && runActive(shown) ? (
          <Button pendingAnnouncement="Cancelling" onClick={() => onCancel(shown)}>
            Cancel the build
          </Button>
        ) : null}
        <DialogClose>Close</DialogClose>
      </div>
    </FormDialog>
  )
}

/** How the site is built, above the list; the settings themselves are under Settings. */
function BuildSummary({
  site,
  app,
  image,
  settings,
}: {
  site: string
  app: boolean
  image?: string
  settings?: BuildSettings
}) {
  const settingsLink = (
    <a className="inline-link" href={hrefFor(...tabSegments(site, 'settings'))}>
      {app ? 'App settings' : 'Build settings'}
    </a>
  )
  if (app && image) {
    return (
      <p className="build-summary">
        Fetched as the ready-made image <code>{image}</code>; every build fetches it again. {settingsLink}
      </p>
    )
  }
  if (app) {
    return (
      <p className="build-summary">
        Built from the recipe in your source, or as the kind of app chosen in the settings. {settingsLink}
      </p>
    )
  }
  if (!settings) return null
  return (
    <p className="build-summary">
      {settingsSummary(settings)} {settingsLink}
    </p>
  )
}

export function RunsSection({ site, app = false, image = '' }: { site: string; app?: boolean; image?: string }) {
  const runs = useQuery({
    queryKey: ['sites', site, 'runs'],
    queryFn: () => getSiteRuns(site),
    // Looks for new pushes now and then while the page is visible, more often while a build waits or runs,
    // and again when the page is shown.
    refetchInterval: (query) => {
      if (query.state.status !== 'success' || !query.state.data) return false
      return query.state.data.runs.some(runActive) ? ACTIVE_REFRESH_MS : RUNS_REFRESH_MS
    },
    refetchOnWindowFocus: true,
  })
  const settings = useQuery({
    queryKey: ['sites', site, 'build-settings'],
    queryFn: () => getBuildSettings(site),
    enabled: !app,
  })
  const cancelBuild = useMutation({ mutationFn: (run: string) => cancelRun(site, run), meta: { errorToast: true } })
  const query = useSearchParams()
  const [openId, setOpenId] = useState<string | null>(null)
  // A link to a run (from GitHub) opens it once.
  const fromQuery = runFromQuery(query)
  const [linked, setLinked] = useState<string | null>(null)
  if (fromQuery && fromQuery !== linked) {
    setLinked(fromQuery)
    setOpenId(fromQuery)
  }
  useEffect(() => {
    if (fromQuery) clearQuery()
  }, [fromQuery])

  async function cancel(run: Run) {
    const next = await cancelBuild.mutateAsync(run.id).catch(() => undefined)
    if (next) {
      toast.success(
        next.status === 'cancelled' ? `The build of ${run.image ?? run.short_commit} is cancelled.` : 'Stopping the build…',
      )
    }
  }

  if (runs.status === 'pending') {
    return (
      <Section title={title} description={descriptionWaiting}>
        <LoadingState label="Loading the builds…" />
      </Section>
    )
  }
  if (runs.status === 'error') {
    return (
      <Section title={title} description={descriptionWaiting}>
        <ErrorState title="Couldn't load the builds" message={errorMessage(runs.error)} onRetry={() => runs.refetch()} />
      </Section>
    )
  }
  const { runs: list, kept, publishing_available: publishingAvailable } = runs.data
  // The open run follows the list, so its status stays current.
  const open = openId ? (list.find((run) => run.id === openId) ?? null) : null

  return (
    <Section
      title={title}
      description={`${image ? descriptionImage : publishingAvailable ? description : descriptionWaiting} The newest ${kept} are kept.`}
    >
      {publishingAvailable ? (
        <BuildSummary
          site={site}
          app={app}
          image={image}
          settings={settings.status === 'success' ? settings.data : undefined}
        />
      ) : null}
      {publishingAvailable && !app && settings.status === 'error' ? (
        <p className="form-error">Couldn't load the build settings: {errorMessage(settings.error)}</p>
      ) : null}
      {list.length === 0 && image ? (
        <p className="muted">No builds yet. “Fetch again” fetches the image and makes it a new version.</p>
      ) : list.length === 0 ? (
        <p className="muted">
          No builds yet. Once the site is linked to a repository with publishing on push turned on, every push to its
          branch appears here, and so does every “Build now” and every pull request against the branch.
        </p>
      ) : (
        <ol className="record-list run-list" aria-label={`Builds of ${site}`}>
          {list.map((run) => (
            <RunRow key={run.id} run={run} onOpen={(next) => setOpenId(next.id)} onCancel={cancel} />
          ))}
        </ol>
      )}
      <RunDialog
        site={site}
        run={open}
        publishingAvailable={publishingAvailable}
        onClose={() => setOpenId(null)}
        onCancel={cancel}
      />
    </Section>
  )
}
