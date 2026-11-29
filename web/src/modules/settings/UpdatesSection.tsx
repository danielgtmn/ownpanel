import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { DialogClose } from '@ui-sdk/react/dialog'
import { Field, FieldDescription, FieldError, FieldLabel } from '@ui-sdk/react/field'
import { Switch, SwitchThumb } from '@ui-sdk/react/switch'
import { TimeInput } from '@ui-sdk/react/time-input'
import { toast } from '@ui-sdk/react/toast'
import { useEffect, useState } from 'react'
import { errorMessage } from '../../shared/api/index.ts'
import { formatDate, formatDateTime } from '../../shared/format/index.ts'
import { useMutation, useQuery, useQueryClient, wentThrough } from '../../shared/query/index.ts'
import { startPolling } from '../../shared/settings/index.ts'
import { ExternalIcon, FormDialog, LoadingState, Section, StatusBadge } from '../../shared/ui/index.ts'
import {
  CHANNELS,
  channelHint,
  channelName,
  checkResult,
  isBusy,
  lastCheckedText,
  latestBeforeInstall,
  needsReload,
  POLL_INTERVAL,
  progressText,
  progressTitle,
  resultNotice,
  splitWindow,
  updateQuestion,
  windowProblem,
} from './updates.ts'
import { checkForUpdates, getUpdates, requestUpdate, setAutoUpdate, type Channel, type UpdateInfo, updatesKey } from './updatesApi.ts'

const TITLE = 'Updates'
const DESCRIPTION = 'New versions of the panel and the web server that serves your sites.'

// The version this page was loaded with: the web app comes with the panel, so after an update it reloads.
let loadedVersion: string | null = null

function Progress({ info, unreachable }: { info: UpdateInfo; unreachable: boolean }) {
  return (
    <div className="update-progress" role="status" aria-live="polite">
      <span className="spinner" aria-hidden="true" />
      <div className="choice-text">
        <strong>{progressTitle(info.status)}</strong>
        <span className="muted">{progressText(info.status, unreachable)}</span>
      </div>
    </div>
  )
}

function LastResult({ info }: { info: UpdateInfo }) {
  const notice = resultNotice(info.status)
  if (!notice) return null
  return (
    <div className="update-result" data-tone={notice.tone}>
      <StatusBadge tone={notice.tone}>{notice.title}</StatusBadge>
      {notice.detail ? <p>{notice.detail}</p> : null}
      {info.status.finished_at ? <p className="muted">{formatDateTime(info.status.finished_at)}</p> : null}
    </div>
  )
}

type ChannelRowProps = {
  info: UpdateInfo
  channel: Channel
  busy: boolean
  onInstall: (channel: Channel) => void
}

function ChannelRow({ info, channel, busy, onInstall }: ChannelRowProps) {
  const release = info.available[channel]
  const current = info.installed.channel === channel
  const upToDate = current && release?.version === info.installed.version
  const disabled = busy || !info.supported

  let action = null
  if (current && info.update_available && release) {
    action = (
      <Button data-variant="solid" disabled={disabled} onClick={() => onInstall(channel)}>
        Update to {release.version}
      </Button>
    )
  } else if (upToDate) {
    action = <StatusBadge tone="positive">Up to date</StatusBadge>
  } else if (!current && release) {
    action = (
      <Button disabled={disabled} onClick={() => onInstall(channel)}>
        Switch to this channel
      </Button>
    )
  }

  return (
    <li className="update-channel" data-current={current ? '' : undefined}>
      <div className="update-channel-main">
        <div className="update-channel-name">
          <strong>{channelName(channel)}</strong>
          {current ? <StatusBadge tone="neutral">Installed</StatusBadge> : null}
        </div>
        <span className="muted">{channelHint(channel)}</span>
        {release ? (
          <span className="update-channel-release">
            Newest: <strong>{release.version}</strong>, {formatDate(release.published_at)}
            {release.notes_url ? (
              <>
                {' · '}
                <a className="inline-link" href={release.notes_url} target="_blank" rel="noreferrer noopener">
                  What's new
                  <ExternalIcon />
                </a>
              </>
            ) : null}
            {release.older && !current ? <span className="muted"> (older than the installed version)</span> : null}
          </span>
        ) : (
          <span className="muted">{info.check_failed ? 'Unknown right now.' : 'Nothing released yet.'}</span>
        )}
      </div>
      {action ? <div className="update-channel-action">{action}</div> : null}
    </li>
  )
}

type AutoProps = { info: UpdateInfo; onSaved: (info: UpdateInfo) => void }

function AutoUpdatesForm({ info, onSaved, onDone }: AutoProps & { onDone: () => void }) {
  const channel = info.installed.channel
  const [initialFrom, initialTo] = splitWindow(info.auto.window)
  const [enabled, setEnabled] = useState(info.auto.mode !== 'off')
  const [from, setFrom] = useState<string | null>(initialFrom)
  const [to, setTo] = useState<string | null>(initialTo)
  const [error, setError] = useState<string | null>(null)
  const saveAuto = useMutation({ mutationFn: setAutoUpdate })
  const unavailable = !info.supported || channel === ''
  const unchanged = enabled === (info.auto.mode !== 'off') && `${from}-${to}` === info.auto.window

  async function save() {
    const problem = enabled ? windowProblem(from, to) : null
    if (problem) {
      setError(problem)
      return
    }
    try {
      const next = await saveAuto.mutateAsync({
        mode: enabled && channel ? channel : 'off',
        window: from && to ? `${from}-${to}` : info.auto.window,
      })
      onSaved(next)
      toast.success(next.auto.mode === 'off' ? 'Automatic updates are off.' : 'Automatic updates are on.')
      onDone()
    } catch (caught) {
      setError(errorMessage(caught))
    }
  }

  return (
    <form className="form update-auto" onSubmit={(event) => event.preventDefault()} noValidate>
      <Field className="update-switch" disabled={unavailable}>
        <Switch
          checked={enabled}
          onCheckedChange={(next) => {
            setEnabled(next === true)
            setError(null)
          }}
        >
          <SwitchThumb />
        </Switch>
        <div className="choice-text">
          <FieldLabel>Install new versions automatically</FieldLabel>
          <FieldDescription>
            Once a day{enabled ? ' within the hours below (server time)' : ''}, a newer version
            {channel ? ` from ${channelName(channel).toLowerCase()}` : ''} is installed. If it doesn't start, the previous
            version is put back.
          </FieldDescription>
        </div>
      </Field>
      {enabled ? (
        <div className="update-window">
          <Field invalid={error ? true : undefined} disabled={unavailable}>
            <FieldLabel>From</FieldLabel>
            <TimeInput hourCycle={24} value={from} onValueChange={(value) => { setFrom(value); setError(null) }} />
          </Field>
          <Field invalid={error ? true : undefined} disabled={unavailable}>
            <FieldLabel>Until</FieldLabel>
            <TimeInput hourCycle={24} value={to} onValueChange={(value) => { setTo(value); setError(null) }} />
          </Field>
        </div>
      ) : null}
      {error ? (
        <Field invalid>
          <FieldError match>{error}</FieldError>
        </Field>
      ) : null}
      <div className="form-actions">
        <DialogClose>Cancel</DialogClose>
        <Button
          type="submit"
          data-variant="solid"
          pendingAnnouncement="Saving"
          disabled={unavailable}
          onClick={unchanged ? onDone : save}
        >
          Save
        </Button>
      </div>
    </form>
  )
}

function autoSummary(info: UpdateInfo): string {
  if (info.auto.mode === 'off') return 'Off. New versions are installed only when you start an update.'
  const [from, to] = splitWindow(info.auto.window)
  const hours = from && to ? ` between ${from} and ${to} (server time)` : ''
  return `On. Once a day${hours}, a newer version from ${channelName(info.auto.mode).toLowerCase()} is installed.`
}

function AutoUpdates({ info, onSaved }: AutoProps) {
  const [open, setOpen] = useState(false)
  const unavailable = !info.supported || info.installed.channel === ''
  return (
    <div className="update-auto">
      <div className="update-auto-row">
        <div className="choice-text">
          <h3>Automatic updates</h3>
          <span className="muted">{autoSummary(info)}</span>
        </div>
        {unavailable ? null : (
          <Button onClick={() => setOpen(true)}>
            Change<span className="visually-hidden"> automatic updates</span>
          </Button>
        )}
      </div>
      <FormDialog
        open={open}
        onOpenChange={setOpen}
        title="Automatic updates"
        description="Let the panel install new versions by itself, at a time that suits you."
      >
        <AutoUpdatesForm info={info} onSaved={onSaved} onDone={() => setOpen(false)} />
      </FormDialog>
    </div>
  )
}

// Re-renders every half minute so "Last checked …" stays right.
function useNow(): Date {
  const [now, setNow] = useState(() => new Date())
  useEffect(() => {
    const timer = window.setInterval(() => setNow(new Date()), 30_000)
    return () => window.clearInterval(timer)
  }, [])
  return now
}

type InstalledProps = {
  info: UpdateInfo
  busy: boolean
  now: Date
  onCheck: () => Promise<void>
}

export function InstalledVersion({ info, busy, now, onCheck }: InstalledProps) {
  const lastChecked = lastCheckedText(info.checked_at, now)
  return (
    <div className="update-installed-row">
      <div className="choice-text">
        <p className="update-installed">
          Installed: <strong>{info.installed.version}</strong>
          {info.installed.channel ? <span className="muted"> · {channelName(info.installed.channel)}</span> : null}
        </p>
        {lastChecked ? <span className="muted">{lastChecked}</span> : null}
      </div>
      <Button disabled={busy} pendingAnnouncement="Checking for updates" onClick={onCheck}>
        Check for updates
      </Button>
    </div>
  )
}

function Loaded({ info }: { info: UpdateInfo }) {
  const queryClient = useQueryClient()
  const setInfo = (next: UpdateInfo) => queryClient.setQueryData(updatesKey, next)
  const [watching, setWatching] = useState(() => isBusy(info.status))
  const [unreachable, setUnreachable] = useState(false)
  // The check button shows a failure; the check before an install keeps what is known instead.
  const checkUpdates = useMutation({ mutationFn: checkForUpdates, meta: { errorToast: true } })
  const checkBeforeInstall = useMutation({ mutationFn: checkForUpdates })
  const startUpdate = useMutation({ mutationFn: requestUpdate, meta: { errorToast: true } })
  const now = useNow()
  // Also when an update turns up that was started elsewhere (the answer loads again in the background).
  const polling = watching || isBusy(info.status)

  useEffect(() => {
    if (loadedVersion === null) loadedVersion = info.installed.version
  }, [info])

  // Not a query: while the panel restarts, requests are expected to fail for a while, and the page has to
  // reload once the new version answers. Each answer goes into the cached data the page shows.
  useEffect(() => {
    if (!polling) return
    return startPolling({
      load: (signal) => getUpdates(signal),
      interval: POLL_INTERVAL,
      onResult: (next) => {
        setUnreachable(false)
        queryClient.setQueryData(updatesKey, next)
        if (needsReload(loadedVersion, next)) {
          window.location.reload()
          return
        }
        if (!isBusy(next.status)) setWatching(false)
      },
      // While the panel restarts, requests fail; keep asking.
      onError: () => setUnreachable(true),
      isDone: (next) => !isBusy(next.status),
    })
  }, [polling, queryClient])

  async function install(channel: Channel) {
    const current = await latestBeforeInstall(info, () => checkBeforeInstall.mutateAsync())
    setInfo(current)
    const release = current.available[channel]
    const yes = await confirm({ ...updateQuestion(current, channel), cancelLabel: 'Cancel' })
    if (!yes) return
    const starting = startUpdate.mutateAsync({ channel, allow_downgrade: release?.older === true })
    if (!(await wentThrough(starting))) return
    setInfo(await starting)
    setWatching(true)
  }

  async function check() {
    const noticeShown = info.check_failed
    const checking = checkUpdates.mutateAsync()
    if (!(await wentThrough(checking))) return
    const next = await checking
    setInfo(next)
    const result = checkResult(next)
    // A failed check is said once: by the notice that appears on the page (check_failed), or, when
    // it was already there and "Check again" failed too, by a toast.
    if (result.kind === 'failed') {
      if (noticeShown) toast.error("Still couldn't check for new versions. Try again in a few minutes.")
    } else if (result.kind === 'current') toast.success('ownpanel is up to date')
    else if (!next.update_available) toast.info(`${result.version} is available`)
    // Otherwise the "Update to …" button shows up.
  }

  const busy = polling

  return (
    <Section title={TITLE} description={DESCRIPTION}>
      <div className="settings-stack">
        <InstalledVersion info={info} busy={busy} now={now} onCheck={check} />
        {!info.supported ? (
          <p className="notice">
            This panel wasn't set up with the installer, so it can't update itself. Update it the same way you installed
            it.
          </p>
        ) : null}
        {busy ? <Progress info={info} unreachable={unreachable} /> : <LastResult info={info} />}
        {info.check_failed ? (
          <div className="notice update-check-failed">
            <span role="status">Couldn't check for new versions right now. Try again in a few minutes.</span>
            <Button disabled={busy} pendingAnnouncement="Checking for updates" onClick={check}>
              Check again
            </Button>
          </div>
        ) : null}
        <ul className="update-channels" aria-label="Release channels">
          {CHANNELS.map((channel) => (
            <ChannelRow key={channel} info={info} channel={channel} busy={busy} onInstall={install} />
          ))}
        </ul>
        <AutoUpdates info={info} onSaved={setInfo} />
      </div>
    </Section>
  )
}

export function UpdatesSection() {
  const updates = useQuery({ queryKey: updatesKey, queryFn: ({ signal }) => getUpdates(signal) })
  // Once loaded, failed loads in the background (like while the panel restarts) keep the last answer.
  if (updates.data) return <Loaded info={updates.data} />
  if (updates.status === 'pending') {
    return (
      <Section title={TITLE} description={DESCRIPTION}>
        <LoadingState label="Looking for new versions…" />
      </Section>
    )
  }
  return (
    <Section title={TITLE} description={DESCRIPTION}>
      <div className="notice update-check-failed">
        <span>{errorMessage(updates.error)}</span>
        <Button pendingAnnouncement="Loading" onClick={() => updates.refetch()}>
          Try again
        </Button>
      </div>
    </Section>
  )
}
